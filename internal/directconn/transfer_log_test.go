package directconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darthShadow/shunpike/engine"

	"github.com/Silo-Server/silo-server/internal/bandwidthprobe"
	"github.com/Silo-Server/silo-server/internal/netaccess"
)

const (
	transferTestUser  = 987654321
	transferTestProbe = "/api/v2/playback/bandwidth-probe"
	transferTestPlay  = "/api/v2/stream/session-film"
	transferTestGroup = "7e0d2c4a-1111-4222-8333-944455556666"
)

type transferConnKey struct{}

// fakeTransferConn is an admitted connection whose counters the test sets.
type fakeTransferConn struct {
	context func() context.Context
	close   context.CancelFunc
	mu      sync.Mutex
	stats   engine.ConnStats
}

func newFakeTransferConn(t *testing.T, id engine.ConnID) *fakeTransferConn {
	ctx, cancel := context.WithCancel(t.Context())
	return &fakeTransferConn{context: func() context.Context { return ctx }, close: cancel, stats: engine.ConnStats{ID: id, Opened: time.Now()}}
}

func (c *fakeTransferConn) Context() context.Context { return c.context() }

func (c *fakeTransferConn) Stats() engine.ConnStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *fakeTransferConn) set(bytesSent, packetsSent, packetsLost, bytesLost uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.BytesSent, c.stats.PacketsSent, c.stats.PacketsLost, c.stats.BytesLost = bytesSent, packetsSent, packetsLost, bytesLost
}

// transferOutput is the rig's log sink. It locks because the sweeper writes
// again after the test has read: synctest.Wait orders only the writes before it.
type transferOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *transferOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *transferOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// transferRig drives a transferLog with fake connections and reads its lines.
type transferRig struct {
	t   *testing.T
	log *transferLog
	out *transferOutput
}

func newTransferRig(t *testing.T, l *transferLog) *transferRig {
	out := &transferOutput{}
	l.logger = slog.New(slog.NewJSONHandler(out, nil))
	l.conn = func(ctx context.Context) (transferConn, bool) {
		c, ok := ctx.Value(transferConnKey{}).(*fakeTransferConn)
		return c, ok
	}
	return &transferRig{t: t, log: l, out: out}
}

// runTransferRig is a rig over a new log whose sweeper runs for the test.
func runTransferRig(t *testing.T, checkpoints bool) *transferRig {
	r := newTransferRig(t, newTransferLog(nil, "both", checkpoints))
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	workers.Go(func() { r.log.run(ctx) })
	t.Cleanup(func() {
		cancel()
		workers.Wait()
	})
	return r
}

func transferTestRequest(conn *fakeTransferConn, target string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "203.0.113.7:50000"
	req.Header.Set("User-Agent", "SiloTV/1.0")
	ctx := netaccess.WithPath(req.Context(), netaccess.Path{Direct: &netaccess.DirectPath{UserID: transferTestUser, PeerKey: "nodekey:0a0b0c", DeviceID: "device-42"}})
	return req.WithContext(context.WithValue(ctx, transferConnKey{}, conn))
}

func (r *transferRig) serve(conn *fakeTransferConn, target string, handler http.HandlerFunc) {
	r.log.wrap(handler).ServeHTTP(httptest.NewRecorder(), transferTestRequest(conn, target))
}

// get serves one whole request that sends n body bytes.
func (r *transferRig) get(conn *fakeTransferConn, target string, n int) {
	r.serve(conn, target, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, n)) })
}

// heldTransfer is a request that stays open until finish.
type heldTransfer struct {
	writes chan int
	done   chan struct{}
}

// hold starts a request. group, when set, is its speed-test group header, which
// the response echoes as the probe does.
func (r *transferRig) hold(conn *fakeTransferConn, target, group string) *heldTransfer {
	h := &heldTransfer{writes: make(chan int), done: make(chan struct{})}
	req := transferTestRequest(conn, target)
	if group != "" {
		req.Header.Set(bandwidthprobe.GroupHeader, group)
	}
	handler := r.log.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if target == transferTestProbe {
			bandwidthprobe.SetGroupHeader(w.Header(), group)
		}
		for n := range h.writes {
			_, _ = w.Write(make([]byte, n))
		}
	}))
	go func() {
		defer close(h.done)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}()
	synctest.Wait()
	return h
}

func (h *heldTransfer) send(n int) {
	h.writes <- n
	synctest.Wait()
}

func (h *heldTransfer) finish() {
	close(h.writes)
	<-h.done
}

// lines returns the lines written so far.
func (r *transferRig) lines() []map[string]any {
	r.t.Helper()
	synctest.Wait()
	var lines []map[string]any
	for raw := range strings.Lines(r.out.String()) {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			r.t.Fatal(err)
		}
		lines = append(lines, line)
	}
	return lines
}

// wantLines fails unless exactly n lines are written, and returns them.
func (r *transferRig) wantLines(n int) []map[string]any {
	r.t.Helper()
	lines := r.lines()
	if len(lines) != n {
		r.t.Fatalf("lines = %d, want %d: %s", len(lines), n, r.out)
	}
	return lines
}

// assertPrivate fails on a field a line must not have, or on any request detail
// in a value.
func (r *transferRig) assertPrivate(forbidden ...string) {
	r.t.Helper()
	allowed := []string{
		"time", "level", "msg", "component", "kind", "flush_reason", "checkpoint_seq", "checkpoints_emitted",
		"conn_id", "conns", "conn_age_ms", "duration_ms", "active_ms", "requests", "concurrent_peak",
		"body_bytes", "goodput_mbps", "conn_bytes_sent_delta", "conn_packets_sent_delta",
		"conn_packets_lost_delta", "conn_bytes_lost_delta", "loss_pct", "min_rtt_ms", "smoothed_rtt_ms",
		"rtt_var_ms", "cwnd_bytes", "mtu", "loss_policy", "send_rate_mbps", "send_rate_app_limited",
		"send_rate_stale",
	}
	for _, line := range r.lines() {
		for key := range line {
			if !slices.Contains(allowed, key) {
				r.t.Errorf("line has field %q", key)
			}
		}
	}
	raw := r.out.String()
	for _, s := range append(forbidden, strconv.Itoa(transferTestUser), "203.0.113.7", "SiloTV", "nodekey", "device-", "/api/") {
		if strings.Contains(raw, s) {
			r.t.Errorf("a line holds %q: %s", s, raw)
		}
	}
}

func wantFields(t *testing.T, line, want map[string]any) {
	t.Helper()
	for key, value := range want {
		if line[key] != value {
			t.Errorf("%s = %v, want %v in %v", key, line[key], value, line)
		}
	}
}

func transferLineWith(t *testing.T, lines []map[string]any, key string, value any) map[string]any {
	t.Helper()
	for _, line := range lines {
		if line[key] == value {
			return line
		}
	}
	t.Fatalf("no line with %s = %v in %v", key, value, lines)
	return nil
}

// advanceTransfer moves the fake clock and lets the sweeper run.
func advanceTransfer(d time.Duration) {
	time.Sleep(d) //nolint:forbidigo // Fake clock inside the synctest bubble, no wall time passes.
	synctest.Wait()
}

// The requests of one playback session share a line, two sessions never do, and
// active_ms counts overlapping requests once.
func TestTransferLogGroupsRequestsByPlaybackSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, false)
		conn := newFakeTransferConn(t, 1)

		// b opens while a runs and sends its first byte after a has returned.
		a := r.hold(conn, transferTestPlay, "")
		a.send(100)
		advanceTransfer(time.Second)
		b := r.hold(conn, transferTestPlay, "")
		advanceTransfer(time.Second)
		a.finish()
		advanceTransfer(time.Second)
		b.send(200)
		advanceTransfer(time.Second)
		b.finish()

		// Another play of the same user, a transcode play's playlist and segment,
		// and subtitles, which are not the play.
		r.get(conn, "/api/v2/stream/session-other?title=Synthetic+Film", 40)
		r.get(conn, "/api/v2/playback/transcode/session-hls/master.m3u8", 10)
		r.get(conn, "/api/v2/playback/transcode/session-hls/st/1/seg-00001.m4s", 20)
		r.get(conn, transferTestPlay+"/subtitles/0", 999)

		// A seek later in the film.
		advanceTransfer(6 * time.Second)
		c := r.hold(conn, transferTestPlay, "")
		c.send(50)
		advanceTransfer(time.Second)
		c.finish()
		r.wantLines(0)

		advanceTransfer(transferIdle + time.Second)
		lines := r.wantLines(3)
		wantFields(t, transferLineWith(t, lines, "body_bytes", 350.0), map[string]any{
			"kind": "playback", "flush_reason": "idle", "requests": 3.0, "active_ms": 5000.0, "duration_ms": 11000.0,
			"concurrent_peak": 2.0,
		})
		wantFields(t, transferLineWith(t, lines, "body_bytes", 40.0), map[string]any{"requests": 1.0})
		wantFields(t, transferLineWith(t, lines, "body_bytes", 30.0), map[string]any{"requests": 2.0})
		r.assertPrivate("session-", "Synthetic", "master.m3u8", "seg-00001")
	})
}

// A parallel speed test is one line, not four.
func TestTransferLogWritesOneLinePerSpeedTest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, false)
		conn := newFakeTransferConn(t, 1)
		conn.stats.SendRate.BitsPerSecond = 80_000_000

		var streams []*heldTransfer
		for range transferProbeStreams {
			h := r.hold(conn, transferTestProbe, transferTestGroup)
			h.send(1000)
			streams = append(streams, h)
		}
		for _, h := range streams[:3] {
			h.finish()
		}
		advanceTransfer(time.Minute)
		r.wantLines(0)
		streams[3].finish()
		wantFields(t, r.wantLines(1)[0], map[string]any{
			"kind": "speed_test", "flush_reason": "complete", "requests": 4.0, "concurrent_peak": 4.0, "body_bytes": 4000.0,
		})

		// A single-stream test is written as it ends.
		h := r.hold(conn, transferTestProbe, "")
		h.send(500)
		h.finish()
		wantFields(t, r.wantLines(2)[1], map[string]any{"kind": "speed_test", "flush_reason": "complete", "requests": 1.0, "body_bytes": 500.0})

		// Three downloads of four: written after the grace.
		for range 3 {
			h := r.hold(conn, transferTestProbe, "second-group")
			h.send(10)
			h.finish()
		}
		advanceTransfer(time.Second)
		r.wantLines(2)
		advanceTransfer(transferSpeedTestGrace)
		wantFields(t, r.wantLines(3)[2], map[string]any{"flush_reason": "complete", "requests": 3.0, "body_bytes": 30.0})
		r.assertPrivate(transferTestGroup, "second-group", "bandwidth-probe")
	})
}

// Only a response that sends media takes a place, so refused requests cannot
// push a play out, and the table never grows past its limit.
func TestTransferLogBoundsHeldPlays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, false)
		conn := newFakeTransferConn(t, 1)
		play := func(i int) string { return "/api/v2/stream/session-" + strconv.Itoa(i) }
		// A request that waits for its first byte takes no place and keeps none.
		r.get(conn, play(0), 2)
		conn.set(100, 0, 0, 0)
		waiting := r.hold(conn, play(0), "")
		conn.set(500, 0, 0, 0)
		r.get(conn, play(0), 3)
		advanceTransfer(time.Millisecond)
		for i := 1; i < transferGroupLimit; i++ {
			r.get(conn, play(i), 1)
		}

		r.serve(conn, play(1000), http.NotFound)
		r.serve(conn, play(1001), func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, "/elsewhere", http.StatusTemporaryRedirect)
		})
		r.serve(conn, play(1002), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		pending := r.hold(conn, play(1005), "")
		r.wantLines(0)
		r.get(conn, play(1003), 7)
		wantFields(t, r.wantLines(1)[0], map[string]any{"flush_reason": "evicted", "body_bytes": 5.0})

		// With every held play busy, a new one is written as it ends.
		var held []*heldTransfer
		for i := 1; i < transferGroupLimit; i++ {
			h := r.hold(conn, play(i), "")
			h.send(1)
			held = append(held, h)
		}
		h := r.hold(conn, play(1003), "")
		h.send(1)
		held = append(held, h)
		r.get(conn, play(1004), 9)
		wantFields(t, r.wantLines(2)[1], map[string]any{"flush_reason": "evicted", "body_bytes": 9.0})
		pending.finish()
		for _, h := range held {
			h.finish()
		}

		// The waiting request of the evicted play sends in the end: it counts
		// from the eviction, from where the evicted line's counters stopped.
		conn.set(900, 0, 0, 0)
		waiting.send(11)
		waiting.finish()
		advanceTransfer(transferIdle + time.Second)
		wantFields(t, transferLineWith(t, r.lines(), "body_bytes", 11.0), map[string]any{
			"requests": 1.0, "duration_ms": 0.0, "conn_bytes_sent_delta": 400.0,
		})
	})
}

// A request counts from its start, whatever order the first bytes of
// overlapping requests come in. a starts first and b a second later.
func TestTransferLogCountsARequestFromItsStart(t *testing.T) {
	for name, tc := range map[string]struct {
		play   func(a, b *heldTransfer)
		millis float64
	}{
		"the later one returns first": {func(a, b *heldTransfer) {
			b.send(20)
			advanceTransfer(time.Second)
			b.finish()
			advanceTransfer(time.Second)
			a.send(10)
			advanceTransfer(time.Second)
			a.finish()
		}, 4000},
		"the later one is still open": {func(a, b *heldTransfer) {
			b.send(20)
			advanceTransfer(2 * time.Second)
			a.send(10)
			advanceTransfer(time.Second)
			a.finish()
			b.finish()
		}, 4000},
		"the earlier one returns first": {func(a, b *heldTransfer) {
			advanceTransfer(time.Second)
			a.send(10)
			advanceTransfer(time.Second)
			a.finish()
			advanceTransfer(time.Second)
			b.send(20)
			advanceTransfer(time.Second)
			b.finish()
		}, 5000},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := runTransferRig(t, false)
				conn := newFakeTransferConn(t, 1)
				conn.set(100, 10, 5, 6000)
				a := r.hold(conn, transferTestPlay, "")
				advanceTransfer(time.Second)
				conn.set(200, 20, 10, 12000)
				b := r.hold(conn, transferTestPlay, "")
				conn.set(1000, 100, 20, 24000)
				tc.play(a, b)

				advanceTransfer(transferIdle + time.Second)
				wantFields(t, r.wantLines(1)[0], map[string]any{
					"requests": 2.0, "concurrent_peak": 2.0, "active_ms": tc.millis, "duration_ms": tc.millis,
					"conn_bytes_sent_delta": 900.0, "conn_packets_lost_delta": 15.0,
				})
			})
		})
	}
}

// A play with a request waiting for its first byte is not idle, and a request
// that then sends nothing leaves no trace.
func TestTransferLogHoldsAPlayWithAWaitingRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		send             int
		requests, millis float64
	}{
		"it sends":         {7, 2, 30000},
		"it sends nothing": {0, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := runTransferRig(t, false)
				conn := newFakeTransferConn(t, 1)
				// The wait starts before the play has a line to join.
				waiting := r.hold(conn, transferTestPlay, "")
				r.get(conn, transferTestPlay, 5)
				advanceTransfer(transferIdle)
				r.wantLines(0)
				if tc.send > 0 {
					waiting.send(tc.send)
				}
				waiting.finish()
				advanceTransfer(transferIdle + time.Second)
				wantFields(t, r.wantLines(1)[0], map[string]any{
					"requests": tc.requests, "body_bytes": 5 + float64(tc.send), "duration_ms": tc.millis,
				})
			})
		})
	}
}

// A request waiting at a periodic line counts in the next one, from that moment,
// and its connection's counters carry on from that line.
func TestTransferLogCountsAWaitingRequestFromAPeriodicLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, true)
		conn := newFakeTransferConn(t, 1)
		conn.set(100, 0, 0, 0)
		waiting := r.hold(conn, transferTestPlay, "")
		conn.set(200, 0, 0, 0)
		first := r.hold(conn, transferTestPlay, "")
		first.send(10)
		conn.set(1000, 0, 0, 0)
		advanceTransfer(transferCheckpointInterval + time.Second)
		wantFields(t, r.wantLines(1)[0], map[string]any{
			"flush_reason": "checkpoint", "requests": 1.0, "concurrent_peak": 1.0, "body_bytes": 10.0,
			"active_ms": 600000.0, "conn_bytes_sent_delta": 800.0,
		})
		conn.set(3000, 0, 0, 0)
		first.finish()
		advanceTransfer(time.Second)

		// A later request sends and returns before the waiting one sends.
		later := r.hold(conn, transferTestPlay, "")
		later.send(20)
		advanceTransfer(time.Second)
		later.finish()
		advanceTransfer(time.Second)
		waiting.send(30)
		advanceTransfer(time.Second)
		waiting.finish()

		advanceTransfer(transferIdle + time.Second)
		wantFields(t, r.wantLines(2)[1], map[string]any{
			"flush_reason": "idle", "requests": 2.0, "concurrent_peak": 2.0, "body_bytes": 50.0,
			"active_ms": 5000.0, "duration_ms": 5000.0, "conn_bytes_sent_delta": 2000.0,
		})
	})
}

// Counters are summed per connection and signed: the lost counts fall when a
// packet declared lost arrives after all.
func TestTransferLogSumsCountersPerConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, false)
		first := newFakeTransferConn(t, 1)
		first.set(1000, 100, 10, 12000)
		h := r.hold(first, transferTestPlay, "")
		h.send(10)
		first.set(3000, 300, 7, 8400)
		h.finish()
		first.close()

		// The client reconnects.
		second := newFakeTransferConn(t, 2)
		second.set(500_000, 5000, 100, 120_000)
		h = r.hold(second, transferTestPlay, "")
		h.send(10)
		second.set(501_000, 5010, 101, 121_200)
		h.finish()

		advanceTransfer(transferIdle + time.Second)
		wantFields(t, r.wantLines(1)[0], map[string]any{
			"conns": 2.0, "conn_id": 2.0, "conn_bytes_sent_delta": 3000.0, "conn_packets_sent_delta": 210.0,
			"conn_packets_lost_delta": -2.0, "conn_bytes_lost_delta": -2400.0,
		})
	})
}

// Periodic lines are off unless asked for. When on, a single long request is
// written while it runs, and the lines of a play add up to its totals.
func TestTransferLogCheckpoints(t *testing.T) {
	for name, on := range map[string]bool{"off": false, "on": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := runTransferRig(t, on)
				conn := newFakeTransferConn(t, 1)
				probe := r.hold(conn, transferTestProbe, transferTestGroup)
				probe.send(1)
				play := r.hold(conn, transferTestPlay, "")
				conn.set(1000, 10, 0, 0)
				play.send(100)
				advanceTransfer(transferCheckpointInterval + time.Second)
				conn.set(3000, 30, 0, 0)
				play.send(200)
				advanceTransfer(transferCheckpointInterval)
				conn.set(6000, 60, 0, 0)
				play.send(300)
				advanceTransfer(5 * time.Minute)

				if on {
					lines := r.wantLines(2)
					wantFields(t, lines[0], map[string]any{
						"kind": "playback", "flush_reason": "checkpoint", "checkpoint_seq": 1.0, "requests": 1.0,
						"body_bytes": 100.0, "active_ms": 600000.0, "conn_bytes_sent_delta": 1000.0,
					})
					wantFields(t, lines[1], map[string]any{
						"kind": "playback", "flush_reason": "checkpoint", "checkpoint_seq": 2.0, "requests": 0.0,
						"body_bytes": 200.0, "active_ms": 600000.0, "conn_bytes_sent_delta": 2000.0,
					})
				} else {
					r.wantLines(0)
				}

				play.finish()
				advanceTransfer(transferIdle + time.Second)
				if on {
					wantFields(t, r.wantLines(3)[2], map[string]any{
						"flush_reason": "idle", "checkpoints_emitted": 2.0, "checkpoint_seq": nil,
						"body_bytes": 300.0, "active_ms": 301000.0, "conn_bytes_sent_delta": 3000.0,
					})
				} else {
					wantFields(t, r.wantLines(1)[0], map[string]any{
						"flush_reason": "idle", "checkpoints_emitted": nil, "checkpoint_seq": nil, "requests": 1.0,
						"body_bytes": 600.0, "active_ms": 1501000.0, "conn_bytes_sent_delta": 6000.0,
					})
				}
				probe.finish()
			})
		})
	}
}

// featureWriter records which response features reach the server's writer.
type featureWriter struct {
	*httptest.ResponseRecorder
	flushErr             error
	readFroms, deadlines int
}

func (w *featureWriter) ReadFrom(src io.Reader) (int64, error) {
	w.readFroms++
	return io.Copy(w.ResponseRecorder, src)
}

func (w *featureWriter) FlushError() error { return w.flushErr }

func (w *featureWriter) SetWriteDeadline(time.Time) error {
	w.deadlines++
	return nil
}

// Streaming relies on the server's ReadFrom, write deadlines and flush errors.
func TestTransferWriterKeepsResponseFeatures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := runTransferRig(t, false)
		under := &featureWriter{ResponseRecorder: httptest.NewRecorder(), flushErr: errors.New("stream reset")}
		r.log.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			rc := http.NewResponseController(w)
			if err := rc.SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
				t.Error("SetWriteDeadline:", err)
			}
			from, ok := w.(io.ReaderFrom)
			if !ok {
				t.Error("the wrapper has no ReadFrom")
				return
			}
			if _, err := from.ReadFrom(strings.NewReader("abcdef")); err != nil {
				t.Error("ReadFrom:", err)
			}
			if err := rc.Flush(); !errors.Is(err, under.flushErr) {
				t.Errorf("Flush = %v, want %v", err, under.flushErr)
			}
		})).ServeHTTP(under, transferTestRequest(newFakeTransferConn(t, 1), transferTestPlay))
		if under.readFroms != 1 || under.deadlines != 1 {
			t.Errorf("ReadFrom calls = %d, deadlines = %d, want 1 and 1", under.readFroms, under.deadlines)
		}
		advanceTransfer(transferIdle + time.Second)
		wantFields(t, r.wantLines(1)[0], map[string]any{"body_bytes": 6.0})
	})
}

// A settings restart, a lost lease and the server's shutdown each write the
// lines owed. synctest fails the test if the sweeper outlives the service.
func TestTransferLogWritesOwedLinesAtStop(t *testing.T) {
	for _, name := range []string{"drift restart", "lease loss", "enabled"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newLifecycleFixture(t, name)
				defer f.cleanup()
				f.apply()
				if f.leased {
					f.advance(engineLeaseTTL)
				}
				f.initial()
				r := newTransferRig(t, f.svc.transfers)
				conn := newFakeTransferConn(t, 1)
				r.get(conn, "/api/v2/stream/session-done", 3)
				open := r.hold(conn, transferTestPlay, "")
				open.send(7)

				switch name {
				case "drift restart":
					f.engines[0].port++
					f.engines[0].changed <- struct{}{}
				case "lease loss":
					f.leaseLost.Store(true)
					f.advance(31 * time.Second)
				default:
					if err := f.svc.Shutdown(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				wantFields(t, transferLineWith(t, r.wantLines(2), "body_bytes", 7.0), map[string]any{"flush_reason": "shutdown"})
				open.finish()
				r.wantLines(2)
			})
		})
	}
}
