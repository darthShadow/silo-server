package directconn

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darthShadow/shunpike/engine"
	"github.com/darthShadow/shunpike/engine/peerhttp3"

	"github.com/Silo-Server/silo-server/internal/bandwidthprobe"
	"github.com/Silo-Server/silo-server/internal/httpstream"
	"github.com/Silo-Server/silo-server/internal/netaccess"
)

// EnvTransferLogCheckpoints is the process variable that also writes a line for
// each open Direct play every transferCheckpointInterval.
const EnvTransferLogCheckpoints = "SILO_DIRECT_TRANSFER_LOG_CHECKPOINTS"

const (
	transferCheckpointInterval = 10 * time.Minute
	// transferIdle ends a play's line: that long with no request open.
	transferIdle = 30 * time.Second
	// transferSpeedTestGrace ends a parallel speed test whose four downloads
	// did not all send bytes.
	transferSpeedTestGrace = 2 * time.Second
	transferSweepInterval  = time.Second
	// transferGroupLimit bounds the plays and speed tests held at once.
	transferGroupLimit = 256
	// transferProbeStreams is the number of downloads of a parallel speed test.
	transferProbeStreams = 4

	transferIdleReason       = "idle"
	transferCompleteReason   = "complete"
	transferEvictedReason    = "evicted"
	transferShutdownReason   = "shutdown"
	transferCheckpointReason = "checkpoint"
)

// transferConn is the part of an admitted connection the transfer log reads.
type transferConn interface {
	Context() context.Context
	Stats() engine.ConnStats
}

func admittedConn(ctx context.Context) (transferConn, bool) {
	c, ok := peerhttp3.ConnFromContext(ctx)
	if !ok {
		return nil, false
	}
	return c, true
}

// transferKey says which requests share one line. It is never logged.
type transferKey struct {
	userID int
	// id is the playback session of a play, or the group of a parallel speed
	// test. A single speed test has none.
	id        string
	speedTest bool
}

// transferKeyOf matches the Direct requests that move media: a play's file or
// HLS requests, which carry the playback session in their path, and the speed
// test.
func transferKeyOf(r *http.Request) (transferKey, bool) {
	direct := netaccess.PathFromContext(r.Context()).Direct
	if direct == nil || r.Method != http.MethodGet {
		return transferKey{}, false
	}
	key := transferKey{userID: direct.UserID}
	if r.URL.Path == "/api/v2/playback/bandwidth-probe" {
		// The probe echoes the group a client asks for or refuses the request, so
		// the request names its test from the start. A single test has none.
		key.id, key.speedTest = r.Header.Get(bandwidthprobe.GroupHeader), true
		return key, true
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/v2/stream/"); ok {
		// A path below the session, such as its subtitles, is not the play.
		key.id = id
		return key, id != "" && !strings.Contains(id, "/")
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v2/playback/transcode/"); ok {
		id, tail, _ := strings.Cut(rest, "/")
		key.id = id
		return key, id != "" && tail != ""
	}
	return transferKey{}, false
}

// transferCounters are one connection's send counters. They are signed because
// a loss count falls when a packet declared lost arrives after all.
type transferCounters struct{ bytesSent, packetsSent, bytesLost, packetsLost int64 }

func countersOf(s engine.ConnStats) transferCounters {
	//nolint:gosec // QUIC byte and packet counts of one connection stay far below 2^63.
	return transferCounters{int64(s.BytesSent), int64(s.PacketsSent), int64(s.BytesLost), int64(s.PacketsLost)}
}

// addDelta adds what the counters moved from first to last.
func (c *transferCounters) addDelta(first, last transferCounters) {
	c.bytesSent += last.bytesSent - first.bytesSent
	c.packetsSent += last.packetsSent - first.packetsSent
	c.bytesLost += last.bytesLost - first.bytesLost
	c.packetsLost += last.packetsLost - first.packetsLost
}

// transferSample is one reading of a connection. seq orders readings as they
// were taken, which is not the order they reach a group in.
type transferSample struct {
	stats engine.ConnStats
	seq   uint64
	at    time.Time
}

// transferTally is the earliest and latest counters of one connection of a
// group. They are the connection's, so they include everything else it carried.
type transferTally struct {
	id   engine.ConnID
	done <-chan struct{}
	// firstSeq is zero once a periodic line has counted up to first, so that no
	// older reading moves it back.
	first, last       transferCounters
	firstSeq, lastSeq uint64
}

// transferGroup is what one line will say. transferLog.mu protects it.
type transferGroup struct {
	// open holds the requests that have sent bytes and not yet returned.
	open []*transferWriter
	// since starts the span the next line covers. active is the time with a
	// request open in it, up to activeSince while one still is.
	since, activeSince, lastEnd time.Time
	active                      time.Duration
	// carry is the part of a millisecond that earlier lines did not report.
	carry                                 time.Duration
	requests, peak, returned, checkpoints int
	bytes                                 int64

	conns []transferTally
	// closedConns and closed hold the connections already folded away.
	closedConns int
	closed      transferCounters

	// snap is the latest reading of any of the group's connections.
	snap transferSample

	// detached is why a group outside the table is written when its last
	// request returns, and empty for a group in the table.
	detached string
	kind     string
}

// add counts a request whose first byte just arrived. It has been open since
// w.start, so from there to now a request was open, and each request in waiting
// overlaps it for as long as both ran.
func (g *transferGroup) add(w *transferWriter, waiting []*transferWriter) {
	for _, v := range waiting {
		if v.start.Before(w.start) {
			v.peak = max(v.peak, w.peak+1)
		} else {
			v.covered = w.covered + v.start.Sub(w.start)
			v.peak++
		}
	}
	if w.start.Before(g.since) {
		g.since = w.start
	}
	g.active, g.activeSince = w.covered, w.start
	g.open = append(g.open, w)
	g.requests++
	g.peak = max(g.peak, w.peak+1)
	w.group = g
}

// activeAt is the time with a request open in the group's span, up to now.
func (g *transferGroup) activeAt(now time.Time) time.Duration {
	if len(g.open) > 0 {
		return g.active + now.Sub(g.activeSince)
	}
	return g.active
}

// observe records that w's connection stood at c when s was read.
func (g *transferGroup) observe(w *transferWriter, s transferSample, c transferCounters, waiting []*transferWriter) {
	if s.seq > g.snap.seq {
		g.snap = s
	}
	for i := range g.conns {
		if t := &g.conns[i]; t.id == s.stats.ID {
			if s.seq < t.firstSeq {
				t.first, t.firstSeq = c, s.seq
			}
			if s.seq > t.lastSeq {
				t.last, t.lastSeq = c, s.seq
			}
			return
		}
	}
	g.foldClosed(waiting)
	g.conns = append(g.conns, transferTally{id: s.stats.ID, done: w.conn.Context().Done(), first: c, last: c, firstSeq: s.seq, lastSeq: s.seq})
}

// foldClosed drops the closed connections that no open request uses, so a
// client that reconnects for a whole play does not grow the group. A request
// waiting for its first byte is open.
func (g *transferGroup) foldClosed(waiting []*transferWriter) {
	g.conns = slices.DeleteFunc(g.conns, func(t transferTally) bool {
		select {
		case <-t.done:
		default:
			return false
		}
		uses := func(w *transferWriter) bool { return w.sample.stats.ID == t.id }
		if slices.ContainsFunc(g.open, uses) || slices.ContainsFunc(waiting, uses) {
			return false
		}
		g.closedConns++
		g.closed.addDelta(t.first, t.last)
		return true
	})
}

// take moves the bytes w has written and no line has counted into the group.
func (g *transferGroup) take(w *transferWriter) {
	n := w.written.Load()
	g.bytes += n - w.counted
	w.counted = n
}

func millisAttr(key string, d time.Duration) slog.Attr {
	return slog.Float64(key, float64(d.Microseconds())/1000)
}

// line is the group's line for the span since the last one. It names no user,
// session, group, path or address.
func (g *transferGroup) line(reason, lossPolicy string, now time.Time) []slog.Attr {
	for _, w := range g.open {
		g.take(w)
	}
	end, active := g.lastEnd, g.activeAt(now)
	if len(g.open) > 0 || reason == transferCheckpointReason {
		end = now
	}
	activeMillis := (active + g.carry).Milliseconds()
	sent := g.closed
	for _, t := range g.conns {
		sent.addDelta(t.first, t.last)
	}
	attrs := []slog.Attr{
		slog.String("component", "directconn"),
		slog.String("kind", g.kind),
		slog.String("flush_reason", reason),
	}
	switch {
	case reason == transferCheckpointReason:
		attrs = append(attrs, slog.Int("checkpoint_seq", g.checkpoints+1))
	case g.checkpoints > 0:
		attrs = append(attrs, slog.Int("checkpoints_emitted", g.checkpoints))
	}
	attrs = append(attrs,
		slog.Uint64("conn_id", uint64(g.snap.stats.ID)),
		slog.Int("conns", g.closedConns+len(g.conns)),
		slog.Int64("conn_age_ms", g.snap.at.Sub(g.snap.stats.Opened).Milliseconds()),
		slog.Int64("duration_ms", max(0, end.Sub(g.since)).Milliseconds()),
		slog.Int64("active_ms", activeMillis),
		slog.Int("requests", g.requests),
		slog.Int("concurrent_peak", g.peak),
		slog.Int64("body_bytes", g.bytes),
	)
	if activeMillis > 0 {
		attrs = append(attrs, slog.Float64("goodput_mbps", float64(g.bytes)*8/active.Seconds()/1e6))
	}
	attrs = append(attrs,
		slog.Int64("conn_bytes_sent_delta", sent.bytesSent),
		slog.Int64("conn_packets_sent_delta", sent.packetsSent),
		slog.Int64("conn_packets_lost_delta", sent.packetsLost),
		slog.Int64("conn_bytes_lost_delta", sent.bytesLost),
	)
	if sent.packetsSent > 0 {
		attrs = append(attrs, slog.Float64("loss_pct", 100*float64(sent.packetsLost)/float64(sent.packetsSent)))
	}
	attrs = append(attrs,
		millisAttr("min_rtt_ms", g.snap.stats.MinRTT),
		millisAttr("smoothed_rtt_ms", g.snap.stats.SmoothedRTT),
		millisAttr("rtt_var_ms", g.snap.stats.RTTVariation),
		slog.Uint64("cwnd_bytes", g.snap.stats.CongestionWindow),
		slog.Int("mtu", int(g.snap.stats.MTU)),
		slog.String("loss_policy", lossPolicy),
	)
	if rate := g.snap.stats.SendRate; rate.BitsPerSecond > 0 {
		attrs = append(attrs,
			slog.Float64("send_rate_mbps", float64(rate.BitsPerSecond)/1e6),
			slog.Bool("send_rate_app_limited", rate.AppLimited),
			slog.Bool("send_rate_stale", rate.Stale),
		)
	}
	return attrs
}

// restart begins the next span of a group whose periodic line was just built. A
// request still waiting for its first byte counts from now.
func (g *transferGroup) restart(now time.Time, waiting []*transferWriter) {
	g.carry = (g.activeAt(now) + g.carry) % time.Millisecond
	g.checkpoints++
	g.since, g.activeSince = now, now
	g.active, g.bytes, g.requests, g.peak = 0, 0, 0, len(g.open)
	for i := range g.conns {
		t := &g.conns[i]
		t.first, t.firstSeq = t.last, 0
	}
	for _, w := range waiting {
		w.start, w.covered, w.peak = now, 0, len(g.open)
	}
	g.foldClosed(waiting)
	g.closedConns, g.closed = 0, transferCounters{}
}

// transferLog writes one line per Direct play or speed test. A request costs
// one atomic addition per write, and the lock three times.
type transferLog struct {
	logger     *slog.Logger
	lossPolicy string
	// checkpointEvery is zero while periodic lines are off.
	checkpointEvery time.Duration
	conn            func(context.Context) (transferConn, bool)

	// sampleMu makes reading a connection and numbering the reading one step.
	sampleMu sync.Mutex
	samples  uint64

	mu sync.Mutex
	// groups holds the plays and speed tests that have sent bytes.
	groups map[transferKey]*transferGroup
	// waiting holds the open requests that have sent none yet, by the line they
	// would join. They take no place in groups.
	waiting map[transferKey][]*transferWriter
}

func newTransferLog(logger *slog.Logger, lossPolicy string, checkpoints bool) *transferLog {
	l := &transferLog{
		logger: logger, lossPolicy: lossPolicy, conn: admittedConn,
		groups: make(map[transferKey]*transferGroup), waiting: make(map[transferKey][]*transferWriter),
	}
	if checkpoints {
		l.checkpointEvery = transferCheckpointInterval
	}
	return l
}

// wrap counts what next sends for the requests transferKeyOf matches.
func (l *transferLog) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, match := transferKeyOf(r)
		var conn transferConn
		if match {
			conn, match = l.conn(r.Context())
		}
		if !match {
			next.ServeHTTP(w, r)
			return
		}
		counted := &transferWriter{ResponseWriter: w, log: l, key: key, conn: conn, sample: l.sample(conn)}
		counted.from = countersOf(counted.sample.stats)
		l.enter(counted)
		defer l.end(counted)
		next.ServeHTTP(counted, r)
	})
}

// sample reads c and numbers the reading.
func (l *transferLog) sample(c transferConn) transferSample {
	l.sampleMu.Lock()
	defer l.sampleMu.Unlock()
	l.samples++
	return transferSample{stats: c.Stats(), seq: l.samples, at: time.Now()}
}

// enter holds a request from its start until it sends a byte or returns. A
// single speed test shares its line with no other request.
func (l *transferLog) enter(w *transferWriter) {
	if w.key.id == "" {
		w.start = time.Now()
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	w.start = time.Now()
	if held := l.groups[w.key]; held != nil {
		w.covered, w.peak = held.activeAt(w.start), len(held.open)
	}
	l.waiting[w.key] = append(l.waiting[w.key], w)
}

// leaveLocked drops w from the waiting requests, if it is one.
func (l *transferLog) leaveLocked(w *transferWriter) {
	queue := l.waiting[w.key]
	if i := slices.Index(queue, w); i >= 0 {
		if queue = slices.Delete(queue, i, i+1); len(queue) == 0 {
			delete(l.waiting, w.key)
		} else {
			l.waiting[w.key] = queue
		}
	}
}

// attach adds a request to its group at the first byte of a 2xx response, so a
// refused request holds no place in the table and writes no line.
func (l *transferLog) attach(w *transferWriter) {
	var evicted []slog.Attr
	l.mu.Lock()
	l.leaveLocked(w)
	g := l.groups[w.key]
	if g == nil {
		g = &transferGroup{kind: "playback", since: w.start}
		if w.key.speedTest {
			g.kind = "speed_test"
		}
		switch {
		case w.key.id == "":
			g.detached = transferCompleteReason
		case len(l.groups) < transferGroupLimit:
			l.groups[w.key] = g
		default:
			if evicted = l.evictLocked(); evicted != nil {
				l.groups[w.key] = g
			} else {
				// Every held group has a request sending.
				g.detached = transferEvictedReason
			}
		}
	}
	// A group outside the table is this request's alone.
	var waiting []*transferWriter
	if g.detached == "" {
		waiting = l.waiting[w.key]
	}
	g.add(w, waiting)
	g.observe(w, w.sample, w.from, waiting)
	l.mu.Unlock()
	l.write(evicted)
}

// evictLocked writes out the group idle for longest, and returns nil when none
// is idle. A waiting request may never send, so it keeps no group in the table.
func (l *transferLog) evictLocked() []slog.Attr {
	var key transferKey
	var oldest *transferGroup
	for k, g := range l.groups {
		if len(g.open) == 0 && (oldest == nil || g.lastEnd.Before(oldest.lastEnd)) {
			key, oldest = k, g
		}
	}
	if oldest == nil {
		return nil
	}
	return l.retireLocked(key, oldest, transferEvictedReason, time.Now())
}

// retireLocked takes a group out of the table and returns its line. A request
// still waiting for the key counts in the next one, from now and from where this
// line's counters stopped.
func (l *transferLog) retireLocked(key transferKey, g *transferGroup, reason string, now time.Time) []slog.Attr {
	delete(l.groups, key)
	for _, w := range l.waiting[key] {
		w.start, w.covered, w.peak = now, 0, 0
		if i := slices.IndexFunc(g.conns, func(t transferTally) bool { return t.id == w.sample.stats.ID }); i >= 0 {
			w.from = g.conns[i].last
		}
	}
	return g.line(reason, l.lossPolicy, now)
}

// end closes out one request, and writes the line it completes.
func (l *transferLog) end(w *transferWriter) {
	if !w.attached {
		l.mu.Lock()
		l.leaveLocked(w)
		l.mu.Unlock()
		return
	}
	s := l.sample(w.conn)
	var line []slog.Attr
	l.mu.Lock()
	g := w.group
	// A flush that already wrote this group has emptied it.
	if i := slices.Index(g.open, w); i >= 0 {
		now := time.Now()
		g.observe(w, s, countersOf(s.stats), l.waiting[w.key])
		g.take(w)
		g.open = slices.Delete(g.open, i, i+1)
		g.returned++
		g.lastEnd = now
		if len(g.open) == 0 {
			g.active += now.Sub(g.activeSince)
			switch {
			case g.detached != "":
				line = g.line(g.detached, l.lossPolicy, now)
			case w.key.speedTest && g.returned >= transferProbeStreams:
				line = l.retireLocked(w.key, g, transferCompleteReason, now)
			}
		}
	}
	l.mu.Unlock()
	l.write(line)
}

// run writes the lines that come due until ctx ends.
func (l *transferLog) run(ctx context.Context) {
	ticker := time.NewTicker(transferSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.sweep()
			if l.checkpointEvery > 0 {
				l.checkpoint()
			}
		}
	}
}

// sweep writes the groups that have had no request open for long enough. A
// request waiting for its first byte is open.
func (l *transferLog) sweep() {
	var lines [][]slog.Attr
	l.mu.Lock()
	now := time.Now()
	for key, g := range l.groups {
		idle, reason := transferIdle, transferIdleReason
		if key.speedTest {
			idle, reason = transferSpeedTestGrace, transferCompleteReason
		}
		if len(g.open) == 0 && len(l.waiting[key]) == 0 && now.Sub(g.lastEnd) >= idle {
			lines = append(lines, l.retireLocked(key, g, reason, now))
		}
	}
	l.mu.Unlock()
	l.write(lines...)
}

// checkpoint writes what each open play sent since its last line, once that
// line is checkpointEvery old. Speed tests have no checkpoints.
func (l *transferLog) checkpoint() {
	due := make(map[transferKey]*transferGroup)
	var live []*transferWriter
	l.mu.Lock()
	now := time.Now()
	for key, g := range l.groups {
		if !key.speedTest && now.Sub(g.since) >= l.checkpointEvery && (len(g.open) > 0 || g.requests > 0 || g.bytes > 0) {
			due[key] = g
			live = append(live, g.open...)
		}
	}
	l.mu.Unlock()
	// Stats takes the engine's lock, so it runs outside this one.
	samples := make([]transferSample, len(live))
	for i, w := range live {
		samples[i] = l.sample(w.conn)
	}
	var lines [][]slog.Attr
	l.mu.Lock()
	now = time.Now()
	for i, w := range live {
		if slices.Contains(w.group.open, w) {
			w.group.observe(w, samples[i], countersOf(samples[i].stats), l.waiting[w.key])
		}
	}
	for key, g := range due {
		if l.groups[key] != g {
			continue
		}
		lines = append(lines, g.line(transferCheckpointReason, l.lossPolicy, now))
		g.restart(now, l.waiting[key])
	}
	l.mu.Unlock()
	l.write(lines...)
}

// flushAll writes every held group. The engine's close has ended its requests
// by the time it runs.
func (l *transferLog) flushAll() {
	var lines [][]slog.Attr
	l.mu.Lock()
	now := time.Now()
	for key, g := range l.groups {
		lines = append(lines, l.retireLocked(key, g, transferShutdownReason, now))
		g.open = nil
	}
	l.mu.Unlock()
	l.write(lines...)
}

// write logs each line. The context carries nothing of the request, so no
// handler can add an identifier from it.
func (l *transferLog) write(lines ...[]slog.Attr) {
	for _, attrs := range lines {
		if attrs != nil {
			l.logger.LogAttrs(context.Background(), slog.LevelInfo, "direct connections: transfer summary", attrs...)
		}
	}
}

// transferWriter counts the body bytes of a successful response. It keeps the
// wrapped writer's flushing, deadlines and ReadFrom.
type transferWriter struct {
	http.ResponseWriter
	log  *transferLog
	key  transferKey
	conn transferConn
	// sample is the reading of conn taken as the request arrived.
	sample   transferSample
	status   int
	attached bool
	written  atomic.Int64

	// The rest is protected by log.mu.

	// start and from are the time and counters the request counts from: those
	// of its arrival, or of the last line written for its key while it waited.
	start time.Time
	from  transferCounters
	// covered and peak describe the counted requests until this one joins them:
	// the time one was open before start, and the most open at once since.
	covered time.Duration
	peak    int
	group   *transferGroup
	counted int64
}

func (w *transferWriter) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *transferWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.count(int64(n))
	return n, err
}

// ReadFrom keeps the wrapped writer's bulk copy, counted in slices.
func (w *transferWriter) ReadFrom(src io.Reader) (int64, error) {
	return httpstream.ForwardReadFrom(w.ResponseWriter, w, src, httpstream.ReadFromChunkDefault, func(n int64, _ error) { w.count(n) })
}

func (w *transferWriter) count(n int64) {
	// Status 0 is a body with no explicit header, which is sent as 200.
	if n <= 0 || w.status >= http.StatusMultipleChoices {
		return
	}
	w.written.Add(n)
	if !w.attached {
		w.attached = true
		w.log.attach(w)
	}
}

// Unwrap lets http.ResponseController reach the stream's deadlines.
func (w *transferWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *transferWriter) Flush() { _ = w.FlushError() }

// FlushError is the method http.ResponseController.Flush calls first.
func (w *transferWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}
