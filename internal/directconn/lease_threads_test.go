package directconn

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darthShadow/shunpike/engine"
	"github.com/redis/go-redis/v9"

	"github.com/Silo-Server/silo-server/internal/cache"
	"github.com/Silo-Server/silo-server/internal/tuning"
)

// rigEngine is a lifecycleEngine that can reject peer lists: a peer with a zero
// Expires is invalid.
type rigEngine struct {
	*lifecycleEngine
}

func (e *rigEngine) SetPeers(peers []engine.Peer) error {
	for _, p := range peers {
		if p.Expires.IsZero() {
			return errors.New("peer has no expiry")
		}
	}
	return e.lifecycleEngine.SetPeers(peers)
}

// rigServer counts the drains of the HTTP/3 server.
type rigServer struct {
	rig *threadRig
}

func (s *rigServer) Shutdown(context.Context) error {
	s.rig.drains.Add(1)
	return nil
}

// threadRig runs a service on fake engines and a scripted Redis inside a
// synctest bubble. Every Redis command takes rtt on the fake clock.
type threadRig struct {
	t     *testing.T
	store *memorySettings
	svc   *Service
	logs  bytes.Buffer

	rtt       time.Duration
	construct time.Duration // how long newEngine takes
	renewErr  atomic.Bool
	renewGone atomic.Bool // renewals answer 0: another process took the key
	takenBy   atomic.Bool // acquisitions answer 0
	commands  atomic.Int32
	releases  atomic.Int32
	newErr    atomic.Pointer[error]
	// refuseRenew answers the next renewal 0, and cleanAcquire answers the next
	// acquisition clean.
	refuseRenew, cleanAcquire atomic.Bool

	calls, drains, closes atomic.Int32
	// holdClose, when set, keeps every engine Close waiting until it closes, so a
	// test can look at the engine while teardown is stuck.
	holdClose chan struct{}

	mu      sync.Mutex
	engines []*rigEngine
	// permit is the latest engine's packet permit.
	permit func() time.Time
	events []string
}

type rigOptions struct {
	redis       bool
	requireOnly bool // RequireRedis with no client
	rtt         time.Duration
	enabled     bool
}

func newThreadRig(t *testing.T, o rigOptions) *threadRig {
	t.Helper()
	r := &threadRig{t: t, rtt: o.rtt}
	r.store = &memorySettings{values: map[string]string{"direct_connections.enabled": "false"}}
	if o.enabled {
		r.store.set("direct_connections.enabled", "true")
	}
	cfg := testConfig(r.store)
	cfg.Logger = slog.New(slog.NewTextHandler(&r.logs, nil))
	cfg.SecretKey = bytes.Repeat([]byte{0x41}, 32)
	cfg.Tuning, _ = tuning.Parse(func(string) string { return "" })
	cfg.recheckInterval = -1
	cfg.RequireRedis = o.requireOnly
	cfg.newEngine = r.newEngine
	cfg.newServer = func(engineHandle) (engineServer, error) {
		return &rigServer{rig: r}, nil
	}
	if o.redis {
		client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
		t.Cleanup(func() { _ = client.Close() })
		client.AddHook(ctxCommandHook{process: r.command})
		cfg.RedisClient = client
		cfg.ReplicaPresence = cache.NewAPIReplicaPresence(client, "api")
	}
	r.svc = New(t.Context(), cfg)
	return r
}

func (r *threadRig) command(ctx context.Context, cmd redis.Cmder) error {
	c, ok := cmd.(*redis.Cmd)
	if !ok {
		return nil
	}
	r.commands.Add(1)
	if r.rtt > 0 {
		time.Sleep(r.rtt) //nolint:forbidigo // Fake clock inside the synctest bubble: it stands for the Redis round trip.
	}
	if err := ctx.Err(); err != nil {
		c.SetErr(err)
		return err
	}
	switch classifyLease(c) {
	case leaseRenew:
		if r.renewErr.Load() {
			return errors.New("renewal unavailable")
		}
		if r.renewGone.Load() || r.refuseRenew.Swap(false) {
			c.SetVal(int64(0))
			return nil
		}
	case leaseAcquire:
		if r.takenBy.Load() {
			c.SetVal(int64(0))
			return nil
		}
		if r.cleanAcquire.Swap(false) {
			c.SetVal(int64(acquireClean))
			return nil
		}
	case leaseRelease:
		r.releases.Add(1)
	}
	c.SetVal(int64(1))
	return nil
}

func (r *threadRig) newEngine(_ context.Context, c engine.Config) (engineHandle, error) {
	n := int(r.calls.Add(1))
	if r.construct > 0 {
		time.Sleep(r.construct) //nolint:forbidigo // Fake clock inside the synctest bubble: it stands for a slow engine construction.
	}
	if err := r.newErr.Load(); err != nil {
		return nil, *err
	}
	e := &rigEngine{
		lifecycleEngine: &lifecycleEngine{port: c.Port, changed: make(chan struct{}, 1), events: &r.events, eventsMu: &r.mu, id: n},
	}
	r.mu.Lock()
	r.engines = append(r.engines, e)
	r.permit = c.PacketPermitDeadline
	r.mu.Unlock()
	return countingClose{e, r}, nil
}

// countingClose counts every Close of the wrapped engine and applies holdClose.
type countingClose struct {
	*rigEngine
	rig *threadRig
}

func (c countingClose) Close() error {
	c.rig.closes.Add(1)
	if c.rig.holdClose != nil {
		<-c.rig.holdClose
	}
	return c.rigEngine.Close()
}

func (r *threadRig) packetPermit() func() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.permit
}

func (r *threadRig) sleep(d time.Duration) {
	r.t.Helper()
	time.Sleep(d) //nolint:forbidigo // Fake clock inside the synctest bubble: it crosses a lease boundary, no wall time passes.
	synctest.Wait()
}

func (r *threadRig) apply() {
	r.t.Helper()
	if err := r.svc.SettingsChanged(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait()
}

func (r *threadRig) engineIs(step, state, reason string) {
	r.t.Helper()
	if got := r.svc.engineFeature(); got.State != state || got.Reason != reason {
		r.t.Fatalf("%s: engine feature = %+v, want %s/%s", step, got, state, reason)
	}
}

// regrantClean makes the next monitor update end the grant and open a clean one,
// as when another process took the key and released it cleanly.
func (r *threadRig) regrantClean() {
	r.cleanAcquire.Store(true)
	r.refuseRenew.Store(true)
}

// replacementStaysLive checks that the second engine, and only the first one
// closed, is live with an open packet permit, and that no further restart
// follows.
func (r *threadRig) replacementStaysLive() {
	r.t.Helper()
	for _, wait := range []time.Duration{0, 5 * time.Minute} {
		r.sleep(wait)
		r.engineIs("replacement", stateOn, "")
		calls, closes, until := r.calls.Load(), r.closes.Load(), r.packetPermit()()
		if calls != 2 || closes != 1 || !time.Now().Before(until) {
			r.t.Fatalf("replacement after %s: engine starts=%d closes=%d, latest permit until %s, want 2 starts, 1 close and an open permit", wait, calls, closes, until)
		}
	}
}

// A clean re-grant ends the grant and opens the next one in one monitor update,
// so the gate never refuses the engine, while the old engine's packet permit has
// ended for good. Neither a running engine nor one still being built may stay on
// the old grant, and the replacement comes up with no operator action.
func TestCleanRegrantReplacesTheEngine(t *testing.T) {
	t.Run("running engine", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newThreadRig(t, rigOptions{redis: true, enabled: true})
			defer shutdownService(t, r.svc)
			r.apply()
			r.sleep(engineLeaseTTL + 5*time.Second)
			r.engineIs("running", stateOn, "")
			permit := r.packetPermit()
			r.regrantClean()
			r.sleep(censusInterval)
			closes, drains, until := r.closes.Load(), r.drains.Load(), permit()
			if closes != 1 || drains != 0 || !until.IsZero() {
				t.Fatalf("after the re-grant: closes=%d drains=%d, old permit until %s, want the old engine closed without a drain and its permit ended", closes, drains, until)
			}
			r.replacementStaysLive()
		})
	})
	t.Run("during construction", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newThreadRig(t, rigOptions{redis: true, enabled: true})
			r.construct = 45 * time.Second
			hold := make(chan struct{})
			r.holdClose = hold
			release := sync.OnceFunc(func() { close(hold) })
			defer shutdownService(t, r.svc)
			defer release()
			r.apply()
			// Construction starts when the hold ends; the next renewal falls
			// inside it.
			r.sleep(engineLeaseTTL + 5*time.Second)
			r.regrantClean()
			r.sleep(r.construct)
			// Close is held, so a candidate that had gone live would still read on.
			feature, closes, until := r.svc.engineFeature(), r.closes.Load(), r.packetPermit()()
			if feature.State == stateOn || closes != 1 || !until.IsZero() {
				t.Fatalf("engine built under an ended grant: feature=%+v closes=%d, permit until %s, want it closed without going live", feature, closes, until)
			}
			release()
			r.sleep(r.construct + time.Second)
			r.replacementStaysLive()
		})
	})
}

// A construction that outlasts the lease must not publish: the candidate is
// closed unpublished, and its packet permit has ended.
func TestStartRechecksPermissionAfterConstruction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newThreadRig(t, rigOptions{redis: true, enabled: true})
		r.construct = 70 * time.Second
		defer shutdownService(t, r.svc)
		r.apply()
		// The hold ends and construction begins; from now on no renewal works.
		r.sleep(engineLeaseTTL)
		r.renewErr.Store(true)
		// Construction ends 70 seconds in, after the lease's 60-second self-stop.
		r.sleep(80 * time.Second)
		if state, closes := r.svc.engineFeature().State, r.closes.Load(); state == stateOn || closes < 1 {
			t.Fatalf("engine built past its lease: state=%s closes=%d, want it off and the candidate closed", state, closes)
		}
		if until := r.packetPermit()(); !until.IsZero() {
			t.Fatalf("the candidate's packet permit runs to %s, want it ended", until)
		}
		if got := r.svc.engineFeature(); got.Reason == reasonEngineStartFailed || got.Reason == reasonPortBindFailed {
			t.Fatalf("a stale candidate is not a start failure: feature=%+v", got)
		}
	})
}

// The census and lease run only while direct connections are on, and every
// enable waits the full hold before the engine starts.
func TestMonitorRunsOnDemandAndEveryEnableWaitsTheHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newThreadRig(t, rigOptions{redis: true})
		defer shutdownService(t, r.svc)
		r.apply()
		r.sleep(5 * time.Minute)
		if n := r.commands.Load(); n != 0 {
			t.Fatalf("a disabled feature ran %d Redis commands, want 0", n)
		}
		for round := 1; round <= 2; round++ {
			r.store.set("direct_connections.enabled", "true")
			r.apply()
			if r.calls.Load() != int32(round-1) || r.commands.Load() == 0 {
				t.Fatalf("round %d just after enabling: engine starts=%d, redis commands=%d, want %d starts and a running monitor", round, r.calls.Load(), r.commands.Load(), round-1)
			}
			r.sleep(engineLeaseTTL - time.Second)
			if r.calls.Load() != int32(round-1) {
				t.Fatalf("round %d: engine started %s into the hold", round, engineLeaseTTL-time.Second)
			}
			r.sleep(time.Second)
			if got := r.calls.Load(); got != int32(round) {
				t.Fatalf("round %d: engine starts after the hold = %d, want %d", round, got, round)
			}
			r.engineIs("after the hold", stateOn, "")
			r.store.set("direct_connections.enabled", "false")
			r.apply()
			if r.closes.Load() != int32(round) || r.releases.Load() != int32(round) {
				t.Fatalf("round %d after disabling: closes=%d releases=%d, want the engine closed and the lease released", round, r.closes.Load(), r.releases.Load())
			}
			before := r.commands.Load()
			r.sleep(5 * time.Minute)
			if n := r.commands.Load() - before; n != 0 {
				t.Fatalf("round %d: %d Redis commands after disabling, want 0", round, n)
			}
		}
	})
}

// Past its deadline the engine's packet permit has ended while teardown is still
// closing the engine, and a stop the lease forces runs no drain. A lease lost
// before the deadline ends the permit at once.
func TestPacketPermitEndsAtLeaseDeadlineBeforeClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newThreadRig(t, rigOptions{redis: true, enabled: true})
		hold := make(chan struct{})
		r.holdClose = hold
		defer shutdownService(t, r.svc)
		defer close(hold)
		r.apply()
		r.sleep(engineLeaseTTL)
		r.engineIs("running", stateOn, "")
		permit := r.packetPermit()
		if until := permit(); !time.Now().Before(until) {
			t.Fatalf("packet permit inside the lease ends at %s", until)
		}
		// Every renewal now fails; the last worked at the 90-second tick.
		r.renewErr.Store(true)
		r.sleep(engineLeaseSelfStop + time.Second)
		if closes, drains := r.closes.Load(), r.drains.Load(); closes != 1 || drains != 0 {
			t.Fatalf("stop forced by the lease: closes=%d drains=%d, want 1 close and no drain", closes, drains)
		}
		// Teardown is stuck in Close: only the permit stands between the engine and the wire.
		if until := permit(); !until.IsZero() {
			t.Fatalf("packet permit past the lease runs to %s, want it ended", until)
		}
	})
	t.Run("lease lost before its deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const rtt = 500 * time.Millisecond
			r := newThreadRig(t, rigOptions{redis: true, enabled: true, rtt: rtt})
			hold := make(chan struct{})
			r.holdClose = hold
			defer shutdownService(t, r.svc)
			defer close(hold)
			start := time.Now()
			r.apply()
			r.sleep(engineLeaseTTL + 5*time.Second)
			r.engineIs("running", stateOn, "")
			permit := r.packetPermit()
			deadline := permit()
			// Another process takes the key before the next renewal.
			r.renewGone.Store(true)
			r.takenBy.Store(true)
			// At the 120-second tick the census has answered and the renewal is in
			// flight.
			r.sleep(time.Until(start.Add(4*censusInterval + rtt + rtt/2)))
			if until := permit(); !until.IsZero() && !until.Equal(deadline) {
				t.Fatalf("packet permit during the losing renewal ends at %s, want %s or ended", until, deadline)
			}
			// The renewal and the refused acquisition answer, and the stop reaches
			// Close, well inside the deadline.
			r.sleep(10 * time.Second)
			if closes, drains := r.closes.Load(), r.drains.Load(); closes != 1 || drains != 0 {
				t.Fatalf("stop forced by the lost lease: closes=%d drains=%d, want 1 close and no drain", closes, drains)
			}
			if !time.Now().Before(deadline) {
				t.Fatalf("the permit's deadline %s has passed, so it proves nothing about the loss", deadline)
			}
			if until := permit(); !until.IsZero() {
				t.Fatalf("packet permit after the lease was lost runs to %s, want it ended", until)
			}
		})
	})
}

// leaseHookMonitor is a monitor over a scripted Redis whose every lease
// operation answers 1 unless fail or delay says otherwise.
func leaseHookMonitor(t *testing.T, fail func(leaseOp) bool, delay func(leaseOp) time.Duration) *replicaMonitor {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
	t.Cleanup(func() { _ = client.Close() })
	client.AddHook(ctxCommandHook{process: func(_ context.Context, cmd redis.Cmder) error {
		c := cmd.(*redis.Cmd)
		op := classifyLease(c)
		if d := delay(op); d > 0 {
			time.Sleep(d) //nolint:forbidigo // Fake clock inside the synctest bubble: it stands for the Redis round trip.
		}
		if fail(op) {
			return errors.New("lease operation failed")
		}
		c.SetVal(int64(1))
		return nil
	}})
	return newReplicaMonitor(&censusStub{count: 1}, &redisEngineLease{client: client, id: "process"}, slog.New(slog.DiscardHandler))
}

// A renewal that completes after the grant's local deadline cannot extend
// the grant: the engine's packet path was cut at the deadline, so the success
// opens a new grant with its own hold, and the old engine's fence stays shut
// whether or not a packet had already latched it.
func TestLateRenewalOpensANewGrant(t *testing.T) {
	for _, tc := range []struct {
		name string
		// idle is how long the grant sits before the renewal is sent, and delay is
		// how long Redis takes to answer it.
		idle, delay time.Duration
		// latch checks the fence after the deadline and before the renewal, which
		// shuts the old engine's fence for good.
		latch bool
	}{
		{"sent after the deadline", engineLeaseSelfStop + time.Second, 0, false},
		{"answered after the deadline", engineLeaseSelfStop - time.Second, 1500 * time.Millisecond, false},
		{"after the fence latched", engineLeaseSelfStop + time.Second, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var slow atomic.Bool
				m := leaseHookMonitor(t,
					func(leaseOp) bool { return false },
					func(op leaseOp) time.Duration {
						if op == leaseRenew && slow.Load() {
							return tc.delay
						}
						return 0
					})
				m.update(t.Context())
				for range 3 {
					time.Sleep(censusInterval) //nolint:forbidigo // Fake clock inside the synctest bubble: it crosses the renewal cadence.
					m.update(t.Context())
				}
				if got := m.snapshot(); !got.EngineMayRun {
					t.Fatalf("the first grant did not mature: %+v", got)
				}
				oldGrant, _ := m.window()
				fence := newGrantFence(m, oldGrant)
				time.Sleep(tc.idle) //nolint:forbidigo // Fake clock inside the synctest bubble: it ages the grant to its deadline.
				if tc.latch && fence.open() {
					t.Fatal("the fence is open past the grant's deadline")
				}
				slow.Store(true)
				m.update(t.Context())
				if fence.open() {
					t.Fatal("the fence of an expired grant opened after a late renewal")
				}
				if grant, _ := m.window(); grant == oldGrant {
					t.Fatalf("the late renewal kept grant %d, want a new grant", grant)
				}
				if got := m.snapshot(); got.EngineMayRun || got.Reason != "replica_lease_pending" {
					t.Fatalf("gate after the late renewal = %+v, want the new grant's hold", got)
				}
			})
		})
	}
}
