package directconn

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/darthShadow/shunpike/engine"
	"github.com/redis/go-redis/v9"

	"github.com/Silo-Server/silo-server/internal/cache"
	"github.com/Silo-Server/silo-server/internal/tuning"
)

type lifecycleEngine struct {
	port     uint16
	changed  chan struct{}
	peers    []engine.Peer
	closes   atomic.Int32
	events   *[]string
	eventsMu *sync.Mutex
	id       int
	// stateMu guards reg, paths, peersErr, static, stun, live, endpoints and onPath,
	// which tests change while the engine runs.
	stateMu  sync.Mutex
	reg      protocol.Registration
	paths    map[protocol.NodeKey]engine.PathStatus
	peersErr error
	// static is the last list the announcer set; staticSets counts the calls.
	static     []netip.AddrPort
	staticSets int
	// stun, report and live are what STUNEndpoints, STUNReport and
	// LiveConfirmations report.
	stun   []netip.AddrPort
	report engine.STUNReport
	live   []engine.LiveConfirmation
	// endpoints is what Endpoints reports; it fails until setEndpoints is called,
	// as an engine that has no list to give.
	endpoints    []engine.Endpoint
	haveEndpoint bool
	// onPath runs once, at the start of the next Path call and outside stateMu.
	onPath func()
}

var errNoEndpoints = errors.New("no endpoint list")

func (e *lifecycleEngine) Endpoints() ([]engine.Endpoint, error) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if !e.haveEndpoint {
		return nil, errNoEndpoints
	}
	return slices.Clone(e.endpoints), nil
}

func (e *lifecycleEngine) SetAdvertisedEndpoints(endpoints []netip.AddrPort) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.static = slices.Clone(endpoints)
	e.staticSets++
	return nil
}

func (e *lifecycleEngine) STUNEndpoints() []netip.AddrPort {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return slices.Clone(e.stun)
}

func (e *lifecycleEngine) STUNReport() engine.STUNReport {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.report
}

func (e *lifecycleEngine) LiveConfirmations() []engine.LiveConfirmation {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return slices.Clone(e.live)
}

func (e *lifecycleEngine) IsPeer(k protocol.NodeKey) bool {
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	return slices.ContainsFunc(e.peers, func(p engine.Peer) bool { return p.NodeKey == k })
}

func (e *lifecycleEngine) PublicKey() protocol.NodeKey {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.reg.NodeKey
}

func (e *lifecycleEngine) DiscoKey() protocol.DiscoKey {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.reg.DiscoKey
}

func (e *lifecycleEngine) Registration() (protocol.Registration, error) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	reg := e.reg
	reg.Endpoints = slices.Clone(reg.Endpoints)
	reg.Confirmations = slices.Clone(reg.Confirmations)
	return reg, nil
}

func (e *lifecycleEngine) Path(k protocol.NodeKey) engine.PathStatus {
	e.stateMu.Lock()
	hook := e.onPath
	e.onPath = nil
	e.stateMu.Unlock()
	if hook != nil {
		hook()
	}
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if status, ok := e.paths[k]; ok {
		return status
	}
	return engine.PathStatus{Class: "none"}
}

// setRegistration replaces what the engine reports and fires Changed, as the
// real engine does when its endpoints or confirmations change.
func (e *lifecycleEngine) setRegistration(reg protocol.Registration, fire bool) {
	e.stateMu.Lock()
	e.reg = reg
	e.stateMu.Unlock()
	if fire {
		select {
		case e.changed <- struct{}{}:
		default:
		}
	}
}

func (e *lifecycleEngine) LocalPort() uint16                    { return e.port }
func (e *lifecycleEngine) RegistrationChanged() <-chan struct{} { return e.changed }
func (e *lifecycleEngine) SetPeers(peers []engine.Peer) error {
	e.stateMu.Lock()
	err := e.peersErr
	e.stateMu.Unlock()
	if err != nil {
		return err
	}
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	e.peers = append([]engine.Peer(nil), peers...)
	*e.events = append(*e.events, fmt.Sprintf("peers %d", e.id))
	return nil
}
func (e *lifecycleEngine) Close() error {
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	e.closes.Add(1)
	*e.events = append(*e.events, fmt.Sprintf("close %d", e.id))
	return nil
}

// lifecycleServer is the HTTP/3 server registered on a fake engine.
type lifecycleServer struct {
	engine   *lifecycleEngine
	events   *[]string
	eventsMu *sync.Mutex
}

func (s *lifecycleServer) Shutdown(context.Context) error {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	*s.events = append(*s.events, fmt.Sprintf("shutdown %d", s.engine.id))
	return nil
}

type lifecycleFixture struct {
	t        *testing.T
	name     string
	cancel   context.CancelFunc
	store    *memorySettings
	cfg      Config
	svc      *Service
	logs     bytes.Buffer
	engines  []*lifecycleEngine
	events   []string
	eventsMu sync.Mutex
	calls    int
	renewals int
	start    time.Time
	blocked  chan struct{}
	// leased is set when the fixture installs a Redis lease; its first grant
	// waits engineLeaseTTL before an engine starts. From failFrom after start,
	// renewals fail or block as the name says. leaseLost makes the key belong to
	// another process.
	leased    bool
	failFrom  time.Duration
	leaseLost atomic.Bool
	// onNew, when set, sees the config of each engine the service builds.
	onNew func(engine.Config)
}

func newLifecycleFixture(t *testing.T, name string) *lifecycleFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	f := &lifecycleFixture{t: t, name: name, cancel: cancel, start: time.Now(), blocked: make(chan struct{})}
	f.store = &memorySettings{values: map[string]string{"direct_connections.enabled": "true"}}
	if name == "disabled" {
		f.store.set("direct_connections.enabled", "false")
	}
	f.cfg = testConfig(f.store)
	f.cfg.SecretKey = bytes.Repeat([]byte{0x41}, 32)
	f.cfg.Tuning, _ = tuning.Parse(func(string) string { return "" })
	if name == "invalid port" {
		f.cfg.Tuning.DirectUDPPort = 0
	}
	f.cfg.Logger = slog.New(slog.NewTextHandler(&f.logs, nil))
	f.cfg.TLS = &tls.Config{}
	f.cfg.newEngine = f.newEngine
	f.cfg.newServer = f.newServer
	// These cases sleep past settingsRecheck; a recheck tick at the same fake
	// instant as a renewal or an assertion would race it.
	f.cfg.recheckInterval = -1
	if strings.HasPrefix(name, "renewal") || name == "lease loss" {
		f.failFrom = engineLeaseTTL + censusInterval
		f.installLease()
	}
	f.svc = New(ctx, f.cfg)
	return f
}

func (f *lifecycleFixture) newEngine(_ context.Context, c engine.Config) (engineHandle, error) {
	f.calls++
	if f.onNew != nil {
		f.onNew(c)
	}
	f.eventsMu.Lock()
	f.events = append(f.events, fmt.Sprintf("new %d", f.calls))
	f.eventsMu.Unlock()
	if int(c.Port) != f.cfg.Tuning.DirectUDPPort {
		f.t.Errorf("requested port = %d, want %d", c.Port, f.cfg.Tuning.DirectUDPPort)
	}
	if s := c.Serve; s == nil || s.Policy.MaxStreamReceiveWindow != 0 || s.Policy.InitialStreamReceiveWindow != 0 || s.Policy.ACKDecimation {
		f.t.Errorf("server policy widens measured arm: %+v", s)
	}
	if f.name == "start failure" {
		return nil, errors.New("start refused")
	}
	if f.name == "bind failure" {
		return nil, fmt.Errorf("bind: %w", engine.ErrPortUnavailable)
	}
	e := &lifecycleEngine{port: c.Port, changed: make(chan struct{}, 1), events: &f.events, eventsMu: &f.eventsMu, id: f.calls,
		reg: protocol.Registration{NodeKey: protocol.NodeKey{0xA1}, DiscoKey: protocol.DiscoKey{0xA2}, Endpoints: []netip.AddrPort{netip.MustParseAddrPort("198.51.100.1:8094")}}}
	if f.name == "peers failure" {
		e.peersErr = errors.New("peer set refused")
	}
	f.engines = append(f.engines, e)
	return e, nil
}

func (f *lifecycleFixture) newServer(e engineHandle) (engineServer, error) {
	fake, ok := e.(*lifecycleEngine)
	if !ok {
		f.t.Fatalf("engine type %T", e)
	}
	f.eventsMu.Lock()
	f.events = append(f.events, fmt.Sprintf("server %d", fake.id))
	f.eventsMu.Unlock()
	return &lifecycleServer{engine: fake, events: &f.events, eventsMu: &f.eventsMu}, nil
}

func (f *lifecycleFixture) installLease() {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
	client.AddHook(leaseCommandHook{process: f.leaseCommand})
	f.cfg.RedisClient = client
	f.cfg.ReplicaPresence = cache.NewAPIReplicaPresence(client, "api")
	f.leased = true
}

func (f *lifecycleFixture) leaseCommand(cmd redis.Cmder) error {
	c, ok := cmd.(*redis.Cmd)
	if !ok {
		return nil
	}
	switch classifyLease(c) {
	case leaseAcquire:
		if f.leaseLost.Load() {
			c.SetVal(int64(0))
			return nil
		}
	case leaseRenew:
		f.renewals++
		if f.leaseLost.Load() {
			c.SetVal(int64(0))
			return nil
		}
		if time.Since(f.start) >= f.failFrom {
			if f.name == "renewal blocked past deadline" {
				<-f.blocked
				return errors.New("renewal blocked")
			}
			// "renewal recovers at sixty" answers one renewal, exactly sixty seconds
			// after the last renewal that worked, which is the self-stop instant.
			if f.name != "renewal recovers at sixty" || time.Since(f.start) != f.failFrom+30*time.Second {
				return errors.New("renewal unavailable")
			}
		}
	}
	c.SetVal(int64(1))
	return nil
}

// advance moves the fake clock forward and waits for the service to settle.
func (f *lifecycleFixture) advance(d time.Duration) {
	f.t.Helper()
	time.Sleep(d) //nolint:forbidigo // Fake clock inside the synctest bubble: it crosses a lease boundary, no wall time passes.
	synctest.Wait()
}

func (f *lifecycleFixture) cleanup() {
	f.cancel()
	close(f.blocked)
	synctest.Wait()
	if f.cfg.RedisClient != nil {
		if err := f.cfg.RedisClient.Close(); err != nil {
			f.t.Error(err)
		}
	}
}

func (f *lifecycleFixture) apply() {
	f.t.Helper()
	if err := f.svc.SettingsChanged(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	synctest.Wait()
}

func (f *lifecycleFixture) initial() bool {
	f.t.Helper()
	wantCalls, reason := 0, "disabled"
	switch f.name {
	case "invalid port":
		reason = "udp_port_invalid"
	case "bind failure":
		wantCalls, reason = 1, "udp_port_bind_failed"
	case "disabled":
	default:
		if f.calls != 1 || len(f.engines) != 1 {
			f.t.Fatalf("starts=%d engines=%d, want 1", f.calls, len(f.engines))
		}
		if got := f.svc.engineFeature(); got.State != stateOn {
			f.t.Fatalf("started feature=%+v", got)
		}
		return true
	}
	got := f.svc.engineFeature()
	if f.calls != wantCalls || got.State != stateOff || got.Reason != reason {
		f.t.Fatalf("calls=%d feature=%+v, want %d off/%s", f.calls, got, wantCalls, reason)
	}
	return false
}

func (f *lifecycleFixture) exercise() {
	f.t.Helper()
	f.apply()
	if f.leased {
		// A fresh grant keeps the engine off until its hold ends.
		f.advance(engineLeaseTTL)
	}
	if !f.initial() {
		return
	}
	switch f.name {
	case "enabled":
		if !strings.Contains(f.logs.String(), "feature=engine") {
			f.t.Fatalf("missing engine state log: %s", &f.logs)
		}
	case "disable closes":
		f.store.set("direct_connections.enabled", "false")
		f.apply()
		f.assertCloses(1)
	case "lease loss":
		f.leaseLost.Store(true)
		f.advance(31 * time.Second)
		f.assertCloses(1)
	case "drift restart", "restart replays peers":
		f.checkDrift()
	case "renewal fails after zero", "renewal blocked past deadline":
		f.checkRenewal()
	}
	f.cancel()
	synctest.Wait()
	for _, e := range f.engines {
		if e.closes.Load() != 1 {
			f.t.Errorf("engine %d closes=%d after cancellation, want 1", e.id, e.closes.Load())
		}
	}
}

func (f *lifecycleFixture) assertCloses(want int32) {
	f.t.Helper()
	if got := f.engines[0].closes.Load(); got != want {
		f.t.Fatalf("closes=%d, want %d", got, want)
	}
}

func (f *lifecycleFixture) checkDrift() {
	f.t.Helper()
	peers := []engine.Peer{{NodeKey: protocol.NodeKey{1}, Expires: time.Now().Add(time.Hour)}, {NodeKey: protocol.NodeKey{2}, Expires: time.Now().Add(time.Hour)}}
	if f.name == "restart replays peers" {
		if err := f.svc.SetPeers(peers); err != nil {
			f.t.Fatal(err)
		}
	}
	f.engines[0].port++
	f.engines[0].changed <- struct{}{}
	synctest.Wait()
	// A restart is not a stop: the engine row goes from on straight to on, with no
	// off row with an empty reason in between. The off row with reason disabled
	// before the first start is not part of the restart.
	if f.name == "drift restart" && (strings.Count(f.logs.String(), "feature=engine kind=local state=on") != 1 || strings.Contains(f.logs.String(), `feature=engine kind=local state=off reason=""`)) {
		f.t.Fatalf("a restart must publish no off row for the engine: %s", &f.logs)
	}
	if f.calls != 2 || f.engines[0].closes.Load() != 1 {
		f.t.Fatalf("after drift calls=%d closes=%d, want 2/1", f.calls, f.engines[0].closes.Load())
	}
	if int(f.engines[1].port) != f.cfg.Tuning.DirectUDPPort {
		f.t.Errorf("restart bound %d", f.engines[1].port)
	}
	if f.name == "restart replays peers" {
		// The new engine holds the peers, and its server registered before they
		// were installed.
		registered, installed := slices.Index(f.events, "server 2"), slices.Index(f.events, "peers 2")
		if !reflect.DeepEqual(f.engines[1].peers, peers) || registered < 0 || installed < registered {
			f.t.Fatalf("restarted engine peers=%+v events=%v, want %+v installed after server 2", f.engines[1].peers, f.events, peers)
		}
	}
	shutdown, closed := -1, -1
	for i, event := range f.events {
		if event == "shutdown 1" {
			shutdown = i
		}
		if event == "close 1" {
			closed = i
		}
	}
	if shutdown < 0 || closed <= shutdown {
		f.t.Fatalf("shutdown must precede Close: %v", f.events)
	}
}

func (f *lifecycleFixture) checkRenewal() {
	f.t.Helper()
	// The last renewal that worked is at failFrom-30s, so the engine stops 60
	// seconds after it.
	deadline := f.failFrom + 30*time.Second
	for time.Since(f.start) < deadline-time.Second {
		step := min(10*time.Second, deadline-time.Second-time.Since(f.start))
		time.Sleep(step) //nolint:forbidigo // Advance virtual time while checking the self-stop boundary.
		synctest.Wait()
		if f.engines[0].closes.Load() != 0 {
			f.t.Fatalf("closed at %s before %s", time.Since(f.start), deadline)
		}
	}
	time.Sleep(2 * time.Second) //nolint:forbidigo // Cross last-renewal-plus-60-seconds without reaching the Redis TTL.
	synctest.Wait()
	if f.engines[0].closes.Load() != 1 || f.calls != 1 {
		f.t.Fatalf("at %s closes=%d starts=%d renewals=%d, want 1/1", time.Since(f.start), f.engines[0].closes.Load(), f.calls, f.renewals)
	}
}

func TestEngineLifecycle(t *testing.T) {
	for _, name := range []string{"disabled", "enabled", "invalid port", "bind failure", "disable closes", "lease loss", "drift restart", "restart replays peers", "renewal fails after zero", "renewal blocked past deadline"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newLifecycleFixture(t, name)
				defer f.cleanup()
				f.exercise()
			})
		})
	}
}

// A registration carries at most protocol.MaxConfirmations confirmations, the
// first by peer key. Past that the server reads each peer's path, so the peer a
// lower key pushes off the list keeps its confirmation.
func TestConfirmationsPastTheRegistrationLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHostFixture(t, "enabled")
		defer f.cleanup()
		devices := make([]server.Principal, protocol.MaxConfirmations+1)
		for i := range devices {
			devices[i] = f.enrollAndRegister(i+1, "tv", testNodeKey(byte(i+1)), "automatic")
		}
		e := f.engines[0]
		// goLive makes the paths of these peers direct and reports the
		// registration the engine gives for them.
		goLive := func(live []server.Principal) {
			reg, _ := e.Registration()
			reg.Confirmations = nil
			paths := make(map[protocol.NodeKey]engine.PathStatus, len(live))
			for _, p := range live {
				paths[p.NodeKey] = engine.PathStatus{Class: engine.PathDirect, Endpoint: testDeviceAddr}
				if len(reg.Confirmations) < protocol.MaxConfirmations {
					reg.Confirmations = append(reg.Confirmations, protocol.Confirmation{Peer: p.NodeKey, DiscoKey: testDeviceDisco, Endpoint: testDeviceAddr})
				}
			}
			e.stateMu.Lock()
			e.paths = paths
			e.stateMu.Unlock()
			e.setRegistration(reg, true)
			synctest.Wait()
		}
		// The lowest key goes live last.
		goLive(devices[1:])
		goLive(devices)
		for i, device := range devices {
			if apiHost(t, f.netmap(device, "")).Confirmation == nil {
				t.Fatalf("device %d of %d has no API confirmation", i+1, len(devices))
			}
		}
	})
}

// The nat_mapping row follows the engine's STUN report, and a report without a
// verdict leaves what the probe found.
func TestNATMappingRowFollowsSTUNReport(t *testing.T) {
	first := netip.MustParseAddrPort("203.0.113.7:8094")
	second := netip.MustParseAddrPort("203.0.113.7:40000")
	probeOn := Feature{Feature: featureNATMapping, State: stateOn, Detail: "probe"}
	probeVaries := Feature{Feature: featureNATMapping, State: stateDegraded, Reason: reasonMappingVaries, Detail: "probe"}
	for name, tc := range map[string]struct {
		report      engine.STUNReport
		probe, want Feature
	}{
		"yes": {
			report: engine.STUNReport{Endpoints: []netip.AddrPort{first, second}, MappingVariesByDest: engine.TriYes},
			probe:  probeOn,
			want:   Feature{Feature: featureNATMapping, State: stateDegraded, Reason: reasonMappingVaries, Detail: first.String() + "," + second.String()},
		},
		"no": {
			report: engine.STUNReport{Endpoints: []netip.AddrPort{first}, MappingVariesByDest: engine.TriNo},
			probe:  probeVaries,
			want:   Feature{Feature: featureNATMapping, State: stateOn, Detail: first.String()},
		},
		"unknown": {
			report: engine.STUNReport{Endpoints: []netip.AddrPort{first}, MappingVariesByDest: engine.TriUnknown},
			probe:  probeVaries,
			want:   probeVaries,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newLifecycleFixture(t, "enabled")
				defer f.cleanup()
				f.apply()
				e := f.engines[0]
				e.stateMu.Lock()
				e.report = tc.report
				e.stateMu.Unlock()
				e.changed <- struct{}{}
				synctest.Wait()
				rows := []Feature{tc.probe}
				f.svc.overlayNATMapping(rows)
				if !reflect.DeepEqual(rows[0], tc.want) {
					t.Fatalf("row = %+v, want %+v", rows[0], tc.want)
				}
			})
		})
	}
}

// An older replica can enroll the server's own key. The host write removes that
// entry from the store, and this process forgets the device and closes its
// stream without waiting for a cache refresh. The first write of a new engine
// also replaces the cached host entry an earlier engine left.
func TestPublishHostEvictsDeviceUnderHostKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHostFixture(t, "enabled")
		defer f.cleanup()
		defer func() { _ = f.coord.Close() }()
		device := newRegionDevice(t, f.coord, "tv")
		device.register(t, f.coord)
		closed := device.connect(t, f.coord, device.principal)
		synctest.Wait()
		cached := func() bool {
			return slices.ContainsFunc(f.coord.directory.Devices(), func(e server.PeerEntry) bool { return e.NodeKey == device.nodeKey })
		}
		if !cached() {
			t.Fatal("the registered device is not in the peer cache")
		}
		// A claim made before the engine takes the device's key, and a released
		// gate, make the next write a renewal, where the eviction alone clears
		// the cache.
		released := newDialGate()
		released.release(func() {})
		renewing := &hostPublication{gate: released, owner: server.NewHostOwner()}
		e := f.engines[0]
		f.svc.publishHost(f.coord, e, renewing)
		// The engine publishes the key the device holds.
		e.stateMu.Lock()
		e.reg.NodeKey = device.nodeKey
		e.stateMu.Unlock()
		f.svc.publishHost(f.coord, e, renewing)
		synctest.Wait()
		if cached() {
			t.Fatal("the evicted device is still in the peer cache")
		}
		select {
		case <-closed:
		default:
			t.Fatal("the evicted device's signaling stream is still open")
		}

		// A new engine in this process keeps the node key and brings a new
		// discovery key.
		old, err := f.coord.directory.LookupWait(t.Context(), device.nodeKey)
		if err != nil || !old.IsHost {
			t.Fatalf("cached host = %+v, %v; want the host entry", old, err)
		}
		fresh := old.DiscoKey
		fresh[0]++
		e.stateMu.Lock()
		e.reg.DiscoKey = fresh
		e.stateMu.Unlock()
		f.svc.publishHost(f.coord, e, &hostPublication{gate: newDialGate(), owner: server.NewHostOwner()})
		got, err := f.coord.directory.LookupWait(t.Context(), device.nodeKey)
		if err != nil || got.DiscoKey != fresh {
			t.Fatalf("host after the new engine's first write = disco %v, %v; want %v", got.DiscoKey, err, fresh)
		}
	})
}

func TestKnobsNeverWidenAuthority(t *testing.T) {
	base, _ := tuning.Parse(func(string) string { return "" })
	knobs := []tuning.Config{base}
	for _, port := range []int{1, 65535} {
		c := base
		c.DirectUDPPort = port
		knobs = append(knobs, c)
	}
	for _, enabled := range []bool{false, true} {
		c := base
		c.DirectGSO = enabled
		knobs = append(knobs, c)
		c = base
		c.DirectACKDecimation = enabled
		knobs = append(knobs, c)
	}
	for _, loss := range []string{"automatic", "both", "no_lower", "loss_thresh", "off"} {
		c := base
		c.DirectBBRLoss = loss
		knobs = append(knobs, c)
	}
	for i, c := range knobs {
		t.Run(fmt.Sprintf("knob_%d", i), func(t *testing.T) {
			values := settings{enabled: true, portMapping: true, stunServers: "stun.example:3478"}
			cfg := Config{SecretKey: bytes.Repeat([]byte{1}, 32), Tuning: c, Logger: slog.New(slog.DiscardHandler), TLS: &tls.Config{}}
			got, _, err := buildEngineConfig(cfg, values)
			if err != nil {
				t.Fatal(err)
			}
			if got.Serve == nil {
				t.Fatal("engine config has no accept side")
			}
			p := got.Serve.Policy
			automaticDevice := protocol.NodeKey{3}
			if got.RelayedDataAllowed != nil && got.RelayedDataAllowed(automaticDevice) {
				t.Fatal("engine knob permits relayed data for automatic device")
			}
			if string(p.Loss) != c.DirectBBRLoss || p.MaxStreamReceiveWindow != 0 || p.InitialStreamReceiveWindow != 0 || p.ACKDecimation || !p.ScaledStreamGapLimit { //nolint:staticcheck // The profile is how the knob's value reaches Shunpike.
				t.Fatalf("server policy=%+v for knobs=%+v", p, c)
			}
			if got.Port != uint16(c.DirectUDPPort) || got.GSO != c.DirectGSO || !got.PortMapping || !reflect.DeepEqual(got.STUNServers, []string{"stun.example:3478"}) || got.Signaling != nil {
				t.Fatalf("engine config port=%d GSO=%v port mapping=%t STUN=%v signaling set=%t; want port %d, GSO %v, port mapping, STUN [stun.example:3478], no signaling",
					got.Port, got.GSO, got.PortMapping, got.STUNServers, got.Signaling != nil, c.DirectUDPPort, c.DirectGSO)
			}
		})
	}
}

// An unset loss knob is automatic, every other value keeps its name, and a set
// variable is warned about once without marking the status row as adjusted.
func TestDirectBBRLossDefaultAndDeprecation(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, tc := range []struct {
		value, effective string
		warnings         int
	}{
		{value: "", effective: "automatic"},
		{value: "  ", effective: "automatic"},
		{value: "automatic", effective: "automatic", warnings: 1},
		{value: "both", effective: "both", warnings: 1},
		{value: "no_lower", effective: "no_lower", warnings: 1},
		{value: "loss_thresh", effective: "loss_thresh", warnings: 1},
		{value: "off", effective: "off", warnings: 1},
	} {
		getenv := func(name string) string {
			if name == tuning.EnvDirectBBRLoss {
				return tc.value
			}
			return ""
		}
		logged.Reset()
		cfg, adjustments := tuning.Parse(getenv)
		tuning.LogDeprecations(t.Context(), getenv)
		if got := strings.Count(logged.String(), "env="+tuning.EnvDirectBBRLoss); got != tc.warnings {
			t.Errorf("value %q: %d warnings, want %d:\n%s", tc.value, got, tc.warnings, logged.String())
		}
		policy := acceptPolicy(cfg.DirectBBRLoss)
		if err := policy.Validate(); err != nil {
			t.Errorf("value %q: accept policy: %v", tc.value, err)
		}
		rows := statusKnobs(cfg, adjustments)
		i := slices.IndexFunc(rows, func(row Knob) bool { return row.Env == tuning.EnvDirectBBRLoss })
		if i < 0 {
			t.Fatalf("value %q: no status row for the loss knob", tc.value)
		}
		row := rows[i]
		if row.Default != "automatic" || row.Effective != tc.effective || row.Requested != "" || row.Reason != "" {
			t.Errorf("value %q: status row %+v, want default automatic, effective %s and no adjustment", tc.value, row, tc.effective)
		}
	}
}

func TestAPINodeKey(t *testing.T) {
	// Independent RFC 5869 expansion for 32 ASCII 'A' bytes and the specified info.
	raw, err := hex.DecodeString("b23c0256eefcf411039ce202b34efadfadd9f7b29e0aa23b96fe313d7a70b071")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	key, err := apiNodeKey(bytes.Repeat([]byte{'A'}, 32))
	if err != nil {
		t.Fatal(err)
	}
	public := key.Public()
	if !bytes.Equal(public[:], expected.PublicKey().Bytes()) {
		t.Fatalf("public key differs from HKDF vector")
	}
}

// recordingLeaseRelease appends "release" to events when the lease release
// script runs, before any other hook answers it.
type recordingLeaseRelease struct {
	events   *[]string
	eventsMu *sync.Mutex
}

func (recordingLeaseRelease) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h recordingLeaseRelease) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if c, ok := cmd.(*redis.Cmd); ok && fmt.Sprint(c.Args()[1]) == releaseEngineLease.Hash() {
			h.eventsMu.Lock()
			*h.events = append(*h.events, "release")
			h.eventsMu.Unlock()
		}
		return next(ctx, cmd)
	}
}
func (recordingLeaseRelease) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// Shutdown closes the engine before it releases the lease, so a successor that
// acquires the lease never overlaps an engine of the same identity.
func TestShutdownClosesEngineBeforeReleasingLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &lifecycleFixture{t: t, name: "renewal recovers at sixty", start: time.Now(), failFrom: engineLeaseTTL + censusInterval, leased: true}
		f.store = &memorySettings{values: map[string]string{"direct_connections.enabled": "true"}}
		f.cfg = testConfig(f.store)
		f.cfg.SecretKey = bytes.Repeat([]byte{0x41}, 32)
		f.cfg.Tuning, _ = tuning.Parse(func(string) string { return "" })
		f.cfg.TLS = &tls.Config{}
		f.cfg.newEngine = f.newEngine
		f.cfg.newServer = f.newServer
		client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
		t.Cleanup(func() { _ = client.Close() })
		// The first hook added is the outermost, so the recorder sees the release
		// before the lease hook answers it.
		client.AddHook(recordingLeaseRelease{events: &f.events, eventsMu: &f.eventsMu})
		client.AddHook(leaseCommandHook{process: f.leaseCommand})
		f.cfg.RedisClient = client
		f.cfg.ReplicaPresence = cache.NewAPIReplicaPresence(client, "api")
		f.svc = New(t.Context(), f.cfg)
		f.apply()
		f.advance(engineLeaseTTL)
		if f.calls != 1 {
			t.Fatalf("starts=%d, want 1", f.calls)
		}
		shutdownService(t, f.svc)
		f.eventsMu.Lock()
		defer f.eventsMu.Unlock()
		closed, released := slices.Index(f.events, "close 1"), slices.Index(f.events, "release")
		if closed < 0 || released < 0 || closed > released {
			t.Fatalf("shutdown events %v: want close 1 before release", f.events)
		}
	})
}

// afterHostRefresh passes one refresh tick. It ends off the tick's own instant,
// so an assertion that follows does not race it.
const afterHostRefresh = hostRefreshInterval + time.Second

// hostFaultStore is a memory coordination store whose host calls a test can
// fail. records holds the host entry, its owner and its confirmations apart from
// the devices, so a test can lose them alone.
type hostFaultStore struct {
	CoordinationStore

	mu      sync.Mutex
	records CoordinationStore
	// claimReplyLost applies the next claim and reports an outage. claimsDown,
	// writesDown and claimStale fail claims or host writes without applying them,
	// and confirmStale refuses a confirmation for its owner.
	claimReplyLost, claimsDown, claimStale, writesDown, confirmStale bool
	// claims holds the owner of every claim, and writes counts claims, host
	// writes and confirmation writes.
	claims []server.HostOwner
	writes int
}

func (s *hostFaultStore) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *hostFaultStore) written() (claims []server.HostOwner, writes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.claims), s.writes
}

func (s *hostFaultStore) HostOwner(ctx context.Context, label string, now time.Time) (server.HostOwner, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records.HostOwner(ctx, label, now) //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) ClaimHost(ctx context.Context, h server.HostEntry, prev, owner server.HostOwner, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims = append(s.claims, owner)
	s.writes++
	switch {
	case s.claimsDown:
		return server.ErrUnavailable
	case s.claimStale:
		return server.ErrStaleHost
	}
	err := s.records.ClaimHost(ctx, h, prev, owner, now)
	if s.claimReplyLost {
		s.claimReplyLost = false
		return server.ErrUnavailable
	}
	return err //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) PutHost(ctx context.Context, h server.HostEntry, owner server.HostOwner, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	if s.writesDown {
		return server.ErrUnavailable
	}
	return s.records.PutHost(ctx, h, owner, now) //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) DeleteHost(ctx context.Context, label string, owner server.HostOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records.DeleteHost(ctx, label, owner) //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) Hosts(ctx context.Context, now time.Time) ([]server.HostEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records.Hosts(ctx, now) //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) PutConfirmation(ctx context.Context, hostLabel string, owner server.HostOwner, ref server.DeviceRef, c *protocol.Confirmation, expires, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	if s.confirmStale {
		return server.ErrStaleHost
	}
	return s.records.PutConfirmation(ctx, hostLabel, owner, ref, c, expires, now) //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *hostFaultStore) Confirmations(ctx context.Context, ref server.DeviceRef, now time.Time) (map[string]protocol.Confirmation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records.Confirmations(ctx, ref, now) //nolint:wrapcheck // A test double passes the store's result through.
}

// hostKeys returns the node keys of the live host entries.
func (s *hostFaultStore) hostKeys(t *testing.T) []protocol.NodeKey {
	t.Helper()
	hosts, err := s.Hosts(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]protocol.NodeKey, len(hosts))
	for i, h := range hosts {
		keys[i] = h.NodeKey
	}
	return keys
}

// newFaultHostFixture is newHostFixture over a hostFaultStore. before runs ahead
// of the engine's start.
func newFaultHostFixture(t *testing.T, before func(*hostFixture, *hostFaultStore)) (*hostFixture, *hostFaultStore) {
	t.Helper()
	f := &hostFixture{lifecycleFixture: newLifecycleFixture(t, "enabled")}
	store := &hostFaultStore{CoordinationStore: newMemoryStore(), records: newMemoryStore()}
	coord, err := NewCoordination(CoordinationConfig{Store: store, AuthSecret: testAuthSecret, Clock: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	f.coord, f.store = coord, store
	f.svc.SetCoordination(coord)
	if before != nil {
		before(f, store)
	}
	f.apply()
	return f, store
}

// A claim that applied with its reply lost succeeds on its repeat without writing
// the entry, so the dial gate waits for a host write. Every attempt claims with
// the engine's one owner.
func TestHostClaimWithLostReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dial func(context.Context, string) (net.Conn, error)
		f, store := newFaultHostFixture(t, func(f *hostFixture, store *hostFaultStore) {
			store.claimReplyLost, store.writesDown = true, true
			f.onNew = func(c engine.Config) { dial = c.Signaling.Dial }
		})
		defer f.cleanup()
		defer func() { _ = f.coord.Close() }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var open atomic.Bool
		go func() {
			if conn, err := dial(ctx, ""); err == nil {
				open.Store(true)
				_ = conn.Close()
			}
		}()
		f.advance(afterHostRefresh) // the repeated claim succeeds, the host write fails
		if claims, _ := store.written(); len(claims) != 2 || claims[0] != claims[1] {
			t.Fatalf("claim owners = %q, want two claims by one owner", claims)
		}
		if open.Load() {
			t.Fatal("the dial gate opened before a host write succeeded")
		}
		store.set(func() { store.writesDown = false })
		f.advance(afterHostRefresh)
		if !open.Load() {
			t.Fatal("the dial gate is shut after an accepted host write")
		}
	})
}

// A store that lost the host's records is claimed again by the engine that runs,
// and lists it with no restart.
func TestHostClaimAfterStoreLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, store := newFaultHostFixture(t, nil)
		defer f.cleanup()
		defer func() { _ = f.coord.Close() }()
		store.set(func() { store.records = newMemoryStore() })
		f.advance(afterHostRefresh)
		if keys := store.hostKeys(t); !slices.Equal(keys, []protocol.NodeKey{{0xA1}}) {
			t.Fatalf("host keys = %x after the store lost its records, want the engine's", keys)
		}
		if claims, _ := store.written(); len(claims) != 2 || claims[0] != claims[1] {
			t.Fatalf("claim owners = %q, want the engine's owner twice", claims)
		}
	})
}

// Once the store refuses a write because another owner holds the host, the engine
// writes nothing more, and its withdrawal leaves the successor's entry.
func TestReplacedHostWritesNothing(t *testing.T) {
	successorKey := protocol.NodeKey{0xB1}
	successor := func(t *testing.T, f *hostFixture) {
		t.Helper()
		prev, err := f.coord.hostOwner(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		reg := protocol.Registration{NodeKey: successorKey, DiscoKey: protocol.DiscoKey{0xB2}, Endpoints: []netip.AddrPort{testDeviceAddr}}
		if err := f.coord.claimHost(t.Context(), reg, prev, server.NewHostOwner()); err != nil {
			t.Fatal(err)
		}
	}
	confirm := func(f *hostFixture, peer protocol.NodeKey) {
		reg, _ := f.engines[0].Registration()
		reg.Confirmations = []protocol.Confirmation{{Peer: peer, DiscoKey: testDeviceDisco, Endpoint: testDeviceAddr}}
		f.engines[0].setRegistration(reg, true)
		synctest.Wait()
	}
	for name, refuse := range map[string]func(*testing.T, *hostFixture, *hostFaultStore, protocol.NodeKey){
		"host write": func(t *testing.T, f *hostFixture, _ *hostFaultStore, _ protocol.NodeKey) {
			successor(t, f)
			f.advance(afterHostRefresh)
		},
		"confirmation": func(_ *testing.T, f *hostFixture, store *hostFaultStore, peer protocol.NodeKey) {
			store.set(func() { store.confirmStale = true })
			confirm(f, peer)
		},
		"claim after store loss": func(_ *testing.T, f *hostFixture, store *hostFaultStore, _ protocol.NodeKey) {
			store.set(func() { store.records, store.claimStale = newMemoryStore(), true })
			f.advance(afterHostRefresh)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, store := newFaultHostFixture(t, nil)
				defer f.cleanup()
				defer func() { _ = f.coord.Close() }()
				peer := f.enrollAndRegister(7, "tv", testNodeKey(1), "automatic").NodeKey
				refuse(t, f, store, peer)
				_, before := store.written()
				confirm(f, peer)
				f.advance(afterHostRefresh)
				if _, after := store.written(); after != before {
					t.Fatalf("the replaced engine wrote %d more times", after-before)
				}
				if name != "host write" {
					return
				}
				// The withdrawal of the replaced engine leaves the successor's entry.
				f.lifecycleFixture.store.set("direct_connections.enabled", "false")
				f.apply()
				if keys := store.hostKeys(t); !slices.Equal(keys, []protocol.NodeKey{successorKey}) {
					t.Fatalf("host keys = %x after the replaced engine withdrew, want the successor's", keys)
				}
			})
		})
	}
}
