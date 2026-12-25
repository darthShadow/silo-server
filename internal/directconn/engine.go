package directconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/darthShadow/shunpike/engine"
)

const (
	// hostRefreshInterval is how often the host entry and the confirmations are
	// written again, so none lapses while the engine is healthy.
	hostRefreshInterval = 30 * time.Second
	// storeTimeout bounds one coordination store write from the engine's events.
	storeTimeout = 5 * time.Second

	reasonEngineStartFailed = "engine_start_failed"
	reasonPortBindFailed    = "udp_port_bind_failed"
	reasonStoreUnavailable  = "state_store_unavailable"
)

type engineHandle interface {
	PublicKey() protocol.NodeKey
	DiscoKey() protocol.DiscoKey
	LocalPort() uint16
	RegistrationChanged() <-chan struct{}
	SetPeers([]engine.Peer) error
	IsPeer(protocol.NodeKey) bool
	Registration() (protocol.Registration, error)
	Path(protocol.NodeKey) engine.PathStatus
	SetAdvertisedEndpoints([]netip.AddrPort) error
	STUNEndpoints() []netip.AddrPort
	STUNReport() engine.STUNReport
	Endpoints() ([]engine.Endpoint, error)
	LiveConfirmations() []engine.LiveConfirmation
	Close() error
}

// engineServer is the HTTP/3 server registered on one engine.
type engineServer interface {
	Shutdown(context.Context) error
}

type engineState struct {
	// engineControl owns transitions. mu protects settings, current and
	// published features; peersMu serializes peer application with detachment.
	// Constructors, peer application and teardown run without mu.
	mu           sync.Mutex
	peersMu      sync.Mutex
	values       settings
	applied      settings
	gate         ReplicaGate
	ready        bool
	retry        bool
	failed       bool
	current      engineHandle
	server       engineServer
	peers        []engine.Peer
	feature      Feature
	pending      []Feature
	wake         chan struct{}
	drift        chan engineHandle
	eventsCancel context.CancelFunc
	eventsDone   chan struct{}
	shutdown     chan context.Context
	shutdownErr  error
	done         chan struct{}

	// handlerReady is set by HandlerReady; with Config.AwaitHandler no engine
	// starts before it. mu protects it.
	handlerReady bool

	// graceless makes a stop skip the drain, so the engine closes every
	// connection at once; the lifecycle sets it for a stop caused by the lease
	// and clears it after.
	graceless bool

	// coord, paths, storeDown and coordWorkers belong to the coordination
	// service attached with SetCoordination; mu protects the first three.
	coord        *Coordination
	paths        *pathTracker
	storeDown    bool
	coordWorkers sync.WaitGroup

	// outside is the current engine's outside-reachability record; mu protects
	// it, and every site that clears current clears it.
	outside *outsideRecord
	// announcer owns the current engine's announced endpoint list. The control
	// goroutine starts, hands to and joins it.
	announcer *announcer
	// hostMayStand is set when this process may have written a host entry that
	// is still in the store, because a write can apply while its reply is lost.
	// A delete the store accepts or the lease fence refuses clears it. mu
	// protects it.
	hostMayStand bool
}

// errStaleStart marks a candidate engine closed unpublished because the
// settings or the replica gate changed while it was built.
var errStaleStart = errors.New("direct engine start is stale")

// acceptPolicy is the QUIC behavior of every connection the direct port
// accepts: default receive credit, a 3 s keepalive and a 10 s idle limit.
func acceptPolicy(loss string) engine.Policy {
	return engine.Policy{Loss: engine.LossProfile(loss), ScaledStreamGapLimit: true, KeepAlive: 3 * time.Second, IdleTimeout: 10 * time.Second}
}

func buildEngineConfig(cfg Config, values settings) (engine.Config, bool, error) {
	key, err := apiNodeKey(cfg.SecretKey)
	if err != nil {
		return engine.Config{}, values.enabled, err
	}
	if cfg.Tuning.DirectUDPPort < 1 || cfg.Tuning.DirectUDPPort > 65535 {
		return engine.Config{}, values.enabled, errors.New("invalid direct UDP port")
	}
	policy := acceptPolicy(cfg.Tuning.DirectBBRLoss)
	c := engine.Config{PrivateKey: key, Port: uint16(cfg.Tuning.DirectUDPPort), GSO: cfg.Tuning.DirectGSO,
		PortMapping: values.portMapping, STUNServers: values.servers(), Logger: cfg.Logger.With(slog.String("component", "directconn"))}
	if cfg.TLS != nil {
		c.Serve = &engine.ServeConfig{TLS: cfg.TLS, Policy: policy}
	}
	// Nil RelayedDataAllowed denies send and receive for every device policy.
	return c, values.enabled, policy.Validate()
}

func (s *Service) initEngine() {
	s.lifecycle = &engineState{wake: make(chan struct{}, 1), drift: make(chan engineHandle, 1), done: make(chan struct{}), shutdown: make(chan context.Context),
		feature: Feature{Feature: "engine", Kind: "local", State: stateOff, Reason: reasonDisabled}}
	if s.cfg.newEngine == nil {
		s.cfg.newEngine = func(ctx context.Context, c engine.Config) (engineHandle, error) { return engine.New(ctx, c) }
	}
	if s.cfg.newServer == nil && s.cfg.ServerFactory != nil {
		s.cfg.newServer = func(e engineHandle) (engineServer, error) {
			instance, ok := e.(*engine.Engine)
			if !ok {
				return nil, nil
			}
			srv, err := s.cfg.ServerFactory(instance)
			if srv == nil {
				return nil, err
			}
			return srv, err
		}
	}
	go s.engineControl()
}

// Shutdown stops answering holds, drains HTTP/3 until drainReserve before ctx's
// deadline (when it has one) and then closes any open streams, closes the region,
// removes the API host entry, closes the engine synchronously, then stops and
// joins the lease monitor, which releases the lease under its own bound even when
// ctx has expired, then cancels the service context. It waits for all lifecycle
// goroutines even after ctx expires; engine close has no timeout wrapper.
// Repeated calls return the same shutdown error.
func (s *Service) Shutdown(ctx context.Context) error {
	l := s.lifecycle
	// Held netmaps go first: the control loop may be busy, and a device must not
	// wait out its hold while the HTTP servers drain.
	s.beginStop()
	select {
	case l.shutdown <- ctx:
	case <-l.done:
	}
	<-l.done
	return l.shutdownErr
}

// HandlerReady releases engine starts held by Config.AwaitHandler. The lifecycle
// then starts the engine if settings and the replica gate allow it, so the
// HTTP/3 server factory never waits for a handler on the lifecycle goroutine.
func (s *Service) HandlerReady() {
	l := s.lifecycle
	l.mu.Lock()
	l.handlerReady = true
	l.mu.Unlock()
	s.wakeEngine()
}

func (s *Service) wakeEngine() {
	if s.lifecycle == nil {
		return
	}
	select {
	case s.lifecycle.wake <- struct{}{}:
	default:
	}
}

// setEngineSettings hands a successful settings read to the lifecycle. The
// first read, changed values and a settings-change event retry a failed start;
// the minute recheck and Status rereads of unchanged values do not, so a failed
// start waits for a settings or gate change.
func (s *Service) setEngineSettings(values settings, event bool) {
	l := s.lifecycle
	l.mu.Lock()
	retry := event || !l.ready || values != l.values
	l.values, l.ready = values, true
	if l.current == nil && l.feature.State == stateOff {
		if reason := s.engineStopReason(values, s.ReplicaGate()); reason != "" {
			l.feature.Reason = reason
		}
	}
	if retry {
		l.retry = true
	}
	l.mu.Unlock()
	s.wakeEngine()
}

func (s *Service) engineFeature() Feature {
	s.lifecycle.mu.Lock()
	defer s.lifecycle.mu.Unlock()
	return s.lifecycle.feature
}

// SetPeers replaces leased peers, copying the input, and replays them into the
// next engine once its HTTP/3 server is registered. A live engine validates the
// list first; a list it rejects is returned as an error and is not kept, so a
// restart never replays it. With no live engine the list is staged unvalidated
// for the next start.
func (s *Service) SetPeers(peers []engine.Peer) error {
	l := s.lifecycle
	l.peersMu.Lock()
	defer l.peersMu.Unlock()
	staged := slices.Clone(peers)
	for i := range staged {
		staged[i].Endpoints = slices.Clone(staged[i].Endpoints)
		if c := staged[i].Confirmation; c != nil {
			copyOf := *c
			staged[i].Confirmation = &copyOf
		}
	}
	l.mu.Lock()
	e := l.current
	l.mu.Unlock()
	if e != nil {
		if err := e.SetPeers(staged); err != nil {
			return err
		}
	}
	l.peers = staged
	return nil
}

// engineControl observes the lease deadline independently of Redis operations.
// The census keeps its single notification reader; feature publication wakes us.
func (s *Service) engineControl() {
	l := s.lifecycle
	defer close(l.done)
	var drift engineHandle
	for {
		s.reconcileEngine(drift)
		drift = nil
		active := l.current != nil
		s.publishEngineFeatures()
		var deadline <-chan time.Time
		var timer *time.Timer
		if active && s.replica != nil {
			s.replica.mu.Lock()
			expires := s.replica.deadline
			s.replica.mu.Unlock()
			// A renewal completed at the deadline still belongs to that instant.
			// Self-stop applies once its age exceeds 60 seconds.
			timer = time.NewTimer(max(0, time.Until(expires.Add(time.Nanosecond))))
			deadline = timer.C
		}
		select {
		case ctx := <-l.shutdown:
			if timer != nil {
				timer.Stop()
			}
			s.stopEngine(reasonDisabled, ctx)
			s.publishEngineFeatures()
			return
		case <-s.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
			s.stopEngine(reasonDisabled, ctx)
			cancel()
			s.publishEngineFeatures()
			return
		case <-l.wake:
		case drift = <-l.drift:
		case <-deadline:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (s *Service) reconcileEngine(drift engineHandle) {
	l := s.lifecycle
	l.mu.Lock()
	values, ready := l.values, l.ready
	// Keep the retry flag while a start is held: HandlerReady runs the start.
	held := s.cfg.AwaitHandler && !l.handlerReady
	var retry bool
	if !held {
		retry = l.retry
		l.retry = false
	}
	l.mu.Unlock()
	if !ready {
		return
	}
	// The census and lease run only while direct connections are on. Starting
	// them before the handler exists lets a fresh grant's hold overlap startup.
	if s.replica != nil && values.enabled {
		s.replica.start(context.WithoutCancel(s.ctx))
	}
	if held {
		// No engine runs before its handler is ready, so a disable in that window
		// has nothing to close before it stops the monitor and releases the lease.
		if s.replica != nil && !values.enabled {
			s.haltReplica()
		}
		return
	}
	gate := s.ReplicaGate()
	if retry || gate != l.gate {
		l.failed = false
		l.mu.Lock()
		l.gate = gate
		l.mu.Unlock()
	}
	if reason := s.engineStopReason(values, gate); reason != "" {
		// A stop the lease forces closes connections at once: the lease no longer
		// covers them.
		l.graceless = values.enabled && reason == gate.Reason
		s.stopEngine(reason, nil)
		l.graceless = false
		if reason == reasonDisabled {
			// The engine is closed and the lease is still held: the host entry
			// this process published goes before the release.
			s.withdrawHost()
		}
		if s.replica != nil && !values.enabled {
			// The engine is closed first, so the lease outlives it.
			s.haltReplica()
		}
		l.mu.Lock()
		l.feature.State, l.feature.Reason = stateOff, reason
		l.mu.Unlock()
		return
	}
	if l.current != nil && (drift == l.current || l.applied.withoutAnnounced() != values.withoutAnnounced()) {
		s.stopEngine("", nil)
		// Re-read settings and the lease after teardown before starting again.
		s.wakeEngine()
		return
	}
	if l.current != nil {
		// A list-only change reaches the running engine here, with no restart.
		if l.announcer != nil {
			l.announcer.update(values.announced)
		}
		l.mu.Lock()
		l.feature.Reason = s.liveReason(gate)
		l.mu.Unlock()
		return
	}
	if l.failed {
		return
	}
	if err := s.startEngine(values); err != nil {
		if errors.Is(err, errStaleStart) {
			// Not a failure: the newer input is already waiting.
			s.wakeEngine()
			return
		}
		l.failed = true
		reason := reasonEngineStartFailed
		if errors.Is(err, engine.ErrPortUnavailable) {
			reason = reasonPortBindFailed
		}
		l.mu.Lock()
		l.feature.State, l.feature.Reason = stateOff, reason
		l.pending = append(l.pending, l.feature)
		l.mu.Unlock()
		s.cfg.Logger.WarnContext(s.ctx, "direct connections: engine start failed", "component", "directconn", "error", err)
	}
}

// haltReplica stops the census and lease and releases the lease. A release
// failure is logged: the lease expires on its own.
func (s *Service) haltReplica() {
	if err := s.replica.halt(context.Background()); err != nil {
		s.cfg.Logger.WarnContext(s.ctx, "direct connections: engine lease release failed", "component", "directconn", "error", err)
	}
}

func (s *Service) engineStopReason(values settings, gate ReplicaGate) string {
	switch {
	case !values.enabled:
		return reasonDisabled
	case s.cfg.Tuning.DirectUDPPort < 1 || s.cfg.Tuning.DirectUDPPort > 65535:
		return "udp_port_invalid"
	case !gate.EngineMayRun:
		return gate.Reason
	default:
		return ""
	}
}

// startEngine builds an engine for values and publishes it. It rechecks the
// settings and the replica gate after construction, which can outlast the
// lease: a candidate that no longer has permission is closed unpublished and
// errStaleStart is returned.
func (s *Service) startEngine(values settings) error {
	l := s.lifecycle
	c, _, err := buildEngineConfig(s.cfg, values)
	if err != nil {
		return err
	}
	// One fence per engine, bound to the grant it starts under: the engine's
	// packet permit, which covers discovery and HTTP/3, and the coordination
	// writes close together. A grant that changes during construction is in its
	// hold, so the stale check below closes the candidate.
	var fence *grantFence
	if s.replica != nil {
		grant, _ := s.replica.window()
		fence = newGrantFence(s.replica, grant)
		c.PacketPermitDeadline = fence.until
	}
	// The engine dials its own region at construction. The gate holds that dial
	// until the host entry exists, so the region never misses the API host.
	coord, paths := s.coordination()
	outside := &outsideRecord{fence: fence}
	host := &hostPublication{fence: fence, outside: outside}
	if coord != nil {
		host.gate = newDialGate()
		c.Signaling = &engine.Signaling{RegionID: 0, Dial: coord.dialLocal(host.gate, s.ctx)}
	}
	e, err := s.cfg.newEngine(s.ctx, c)
	if err != nil {
		if errors.Is(err, engine.ErrPortUnavailable) {
			return fmt.Errorf("direct UDP port unavailable: %w", err)
		}
		return err
	}
	// The HTTP/3 server registers before any peer is installed, so no device
	// connects before it can answer.
	var srv engineServer
	if s.cfg.newServer != nil {
		if srv, err = s.cfg.newServer(e); err != nil {
			s.closeCandidate(e)
			return fmt.Errorf("register direct HTTP/3: %w", err)
		}
	}
	l.peersMu.Lock()
	if coord != nil {
		// The records and confirmations of an earlier engine describe its paths,
		// not this one's: a device is ready again when this engine confirms it.
		paths.reset()
		// The cache may have changed since the last notification was handled.
		entries := coord.directory.Devices()
		paths.setDevices(entries)
		l.peers = enginePeers(entries, e.PublicKey())
	}
	err = e.SetPeers(l.peers)
	l.mu.Lock()
	stale := false
	if err == nil {
		stale = l.values != values || s.engineStopReason(l.values, s.ReplicaGate()) != ""
	}
	if !stale {
		l.current = e
		l.outside = outside
		l.server = srv
	}
	l.mu.Unlock()
	l.peersMu.Unlock()
	if stale {
		s.closeCandidate(e)
		return errStaleStart
	}
	if err != nil {
		s.stopEngine(reasonEngineStartFailed, nil)
		return fmt.Errorf("apply direct engine peers: %w", err)
	}
	if coord != nil {
		// The host entry exists before the first event or timer tick. A store
		// outage here leaves the engine up and the gate shut; the next tick clears
		// the previous holder's entries if that is still due, writes the entry and
		// opens the gate.
		s.publishHost(coord, e, host)
	}
	eventsCtx, cancel := context.WithCancel(s.ctx)
	l.eventsCancel, l.eventsDone = cancel, make(chan struct{})
	go s.engineEvents(eventsCtx, e, host, l.eventsDone)
	// The announcer starts with this start's own list: a list saved during
	// construction made the start stale, so a surviving start carries the latest.
	l.announcer = newAnnouncer(e, net.DefaultResolver, time.Now, s.cfg.Logger)
	l.announcer.start(s.ctx, values.announced)
	l.applied = values
	l.mu.Lock()
	l.feature.State, l.feature.Reason = stateOn, s.liveReason(l.gate)
	l.pending = append(l.pending, l.feature)
	l.mu.Unlock()
	return nil
}

// closeCandidate closes an engine that was never published.
func (s *Service) closeCandidate(e engineHandle) {
	if err := e.Close(); err != nil {
		s.cfg.Logger.WarnContext(s.ctx, "direct connections: engine close failed", "component", "directconn", "error", err)
	}
}

// engineEvents is the sole reader of Changed for this engine. On each event it
// checks for port drift first, then writes the host entry and publishes the
// confirmation changes. A 30 s tick writes the host entry again and renews every
// live confirmation, because an unchanged pong fires no event. A drift restart
// ends this goroutine; the next engine's start begins another. Stop joins it
// before closing the engine, including when the next engine replaces it.
func (s *Service) engineEvents(ctx context.Context, e engineHandle, host *hostPublication, done chan struct{}) {
	defer close(done)
	coord, _ := s.coordination()
	ticker := time.NewTicker(hostRefreshInterval)
	defer ticker.Stop()
	published := map[protocol.NodeKey]protocol.Confirmation{}
	for {
		renew := false
		select {
		case <-ctx.Done():
			return
		case <-e.RegistrationChanged():
			if int(e.LocalPort()) != s.cfg.Tuning.DirectUDPPort {
				select {
				case s.lifecycle.drift <- e:
				case <-ctx.Done():
				}
				return
			}
		case <-ticker.C:
			renew = true
		}
		// The record is taken before the coordination check, so the row detail and
		// the status's address list show the STUN endpoints and the endpoint list
		// without coordination. Only with coordination are there leased peers to
		// classify.
		if host.outside != nil {
			host.outside.sample(e, coord != nil)
			host.outside.setEndpoints(e)
		}
		if coord == nil {
			continue
		}
		if reg, ok := s.publishHost(coord, e, host); ok {
			published = s.syncConfirmations(ctx, coord, host.fence, s.directConfirmations(e, reg.Confirmations), published, renew)
		}
	}
}

// hostPublication is one engine's host entry state. startEngine and then the
// engine's event worker use it in turn, never at once.
type hostPublication struct {
	// gate holds the engine's first region dial until the host entry exists.
	gate *dialGate
	// cleared is set once the previous holder's host entry and confirmations
	// are gone.
	cleared bool
	// fence is the engine's grant fence; nil without a lease.
	fence *grantFence
	// outside is the engine's outside-reachability record; nil in a fixture
	// that exercises only the host entry.
	outside *outsideRecord
}

// publishHost writes the engine's host entry. Before the first write it removes
// the API host entry and every confirmation under it, so no device reads a
// previous lease holder's confirmations beside this engine's host; on Redis the
// removal is fenced by the lease. Until that removal succeeds nothing is
// published and the dial gate stays shut. It returns the engine's registration
// and whether confirmations may be published: the engine was still open to give
// a registration and the removal is done. A store failure is classified but
// does not hide the registration. A host write removes any device under the
// host's key from the store, so this process then forgets that device, or a
// remembered miss, and closes its stream; it does the same after a failure that
// may hide an applied write. The first host write that the store accepts drops
// the cached entry for the host's key, which an earlier engine of this process
// may have left with another discovery key, and then opens the dial gate. Once
// the engine's grant fence has closed it writes nothing and returns false.
func (s *Service) publishHost(c *Coordination, e engineHandle, host *hostPublication) (protocol.Registration, bool) {
	reg, err := e.Registration()
	if err != nil {
		return protocol.Registration{}, false
	}
	if !host.cleared {
		if !host.fence.open() || s.deleteHost(c, "host cleanup") != nil {
			return reg, false
		}
		host.cleared = true
	}
	if !host.fence.open() {
		return reg, false
	}
	// The write can apply with its reply lost, so the entry may stand from here.
	s.setHostMayStand(true)
	ctx, cancel := context.WithTimeout(s.ctx, storeTimeout)
	defer cancel()
	err = c.putHost(ctx, reg)
	s.storeResult(ctx, "host entry", err)
	if !errors.Is(err, errNotLeaseHolder) && c.directory.InvalidateNonHost(reg.NodeKey) {
		if r := c.region.peek(); r != nil {
			r.Disconnect(reg.NodeKey)
		}
	}
	if err == nil {
		host.gate.release(func() { c.directory.Invalidate(reg.NodeKey) })
	}
	return reg, true
}

// directConfirmations returns a confirmation for every installed peer whose
// direct path is live. registered is the engine registration's list, which
// carries at most protocol.MaxConfirmations of them, the first by peer key,
// because that is the wire limit of a device's own registration, and the server
// writes straight to the store. A shorter list is complete. At the limit it may
// have dropped some, so this reads each installed peer's path instead.
func (s *Service) directConfirmations(e engineHandle, registered []protocol.Confirmation) []protocol.Confirmation {
	if len(registered) < protocol.MaxConfirmations {
		return registered
	}
	l := s.lifecycle
	l.peersMu.Lock()
	// The list is replaced, never changed in place.
	peers := l.peers
	l.peersMu.Unlock()
	all := make([]protocol.Confirmation, 0, len(peers))
	for _, p := range peers {
		if st := e.Path(p.NodeKey); st.Class == engine.PathDirect {
			all = append(all, protocol.Confirmation{Peer: p.NodeKey, DiscoKey: p.DiscoKey, Endpoint: st.Endpoint})
		}
	}
	return all
}

// syncConfirmations publishes the engine's confirmations: a changed or new one
// is set, an unchanged one is set again only when renew is true, and one the
// engine dropped is cleared on an event, not on a renewal. It returns the set
// that is now published. A set that failed keeps the previously published value
// of its peer, if any, and a clear that failed stays in the set, so the next
// call retries. Once fence has closed it writes nothing, and a clear it skips
// stays in the set.
func (s *Service) syncConfirmations(ctx context.Context, c *Coordination, fence *grantFence, current []protocol.Confirmation, published map[protocol.NodeKey]protocol.Confirmation, renew bool) map[protocol.NodeKey]protocol.Confirmation {
	_, paths := s.coordination()
	next := make(map[protocol.NodeKey]protocol.Confirmation, len(current))
	present := make(map[protocol.NodeKey]bool, len(current))
	for _, confirmation := range current {
		present[confirmation.Peer] = true
		if old, ok := published[confirmation.Peer]; ok && old == confirmation && !renew {
			next[confirmation.Peer] = confirmation
			continue
		}
		if !fence.open() {
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
		err := c.setConfirmation(writeCtx, confirmation)
		cancel()
		if err == nil {
			next[confirmation.Peer] = confirmation
			paths.setConfirmed(confirmation.Peer, true)
			// Observe the path now, so a peer's Since is when its path became
			// direct and not when something first read it.
			s.devicePath(confirmation.Peer)
			s.storeResult(ctx, "confirmation", nil)
		} else if !errors.Is(err, server.ErrNotFound) {
			// The store may still hold the previous confirmation. Keeping it in next
			// lets the following call retry the write, or clear it once the engine
			// drops the peer. A missing device holds none: its confirmations went
			// with it.
			if old, ok := published[confirmation.Peer]; ok {
				next[confirmation.Peer] = old
			}
			s.storeResult(ctx, "confirmation", err)
		}
	}
	for peer, old := range published {
		if present[peer] {
			continue
		}
		if renew {
			// The engine fires Changed when it drops a confirmation, and that event
			// clears it. A renewal only extends what is live, so a dropped one
			// lapses at the end of its stored lifetime.
			next[peer] = old
			continue
		}
		if !fence.open() {
			next[peer] = old
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
		err := c.clearConfirmation(writeCtx, peer)
		cancel()
		if err == nil || errors.Is(err, server.ErrNotFound) {
			paths.setConfirmed(peer, false)
			continue
		}
		next[peer] = old
		s.storeResult(ctx, "confirmation", err)
	}
	return next
}

// storeResult records whether the coordination store answered. An outage sets
// the engine's reason to state_store_unavailable until a write succeeds; the
// first failure of an outage is logged. Any other failure is logged and changes
// nothing, a fenced write refused because another process holds the lease
// included: the next census fails the renewal and stops the engine.
func (s *Service) storeResult(ctx context.Context, what string, err error) {
	l := s.lifecycle
	down := errors.Is(err, server.ErrUnavailable)
	if err != nil && !down {
		s.cfg.Logger.WarnContext(ctx, "direct connections: coordination write failed", "component", "directconn", "write", what, "error", err)
		return
	}
	l.mu.Lock()
	changed := l.storeDown != down
	l.storeDown = down
	if changed && l.current != nil {
		l.feature.Reason = s.liveReason(l.gate)
		l.pending = append(l.pending, l.feature)
	}
	l.mu.Unlock()
	if changed {
		if down {
			s.cfg.Logger.WarnContext(ctx, "direct connections: coordination store unavailable", "component", "directconn", "write", what)
		}
		s.wakeEngine()
	}
}

// liveReason is the reason a running engine reports. The caller holds l.mu.
func (s *Service) liveReason(gate ReplicaGate) string {
	if s.lifecycle.storeDown {
		return reasonStoreUnavailable
	}
	return gate.Reason
}

// stopEngine detaches the current engine and tears it down; with a shutdown
// context it also runs the shutdown steps, with or without an engine. A
// non-empty reason publishes the engine row off with that reason; an empty
// reason is a restart and leaves the row as it is until the next start or stop
// sets it.
func (s *Service) stopEngine(reason string, shutdownCtx context.Context) {
	l := s.lifecycle
	l.peersMu.Lock()
	l.mu.Lock()
	e := l.current
	// Peer updates now target the next start rather than the closing engine.
	l.current = nil
	l.outside = nil
	l.mu.Unlock()
	l.peersMu.Unlock()
	s.teardownEngine(e, reason, shutdownCtx)
}

// teardownEngine ends a detached engine: it joins the event worker, then
// closeEngine drains, closes and, on shutdown, releases the lease. On a stop the
// lease forces, the lease may already have passed to another process: the packet
// fence has cut the engine off by then, and closeEngine skips the drain.
// A nil engine with no shutdown context has nothing to end.
func (s *Service) teardownEngine(e engineHandle, reason string, shutdownCtx context.Context) {
	if e == nil && shutdownCtx == nil {
		return
	}
	s.joinEngineEvents()
	s.closeEngine(e, reason, shutdownCtx)
}

// joinEngineEvents cancels and joins the event worker and the announcer of the
// engine just detached, so no host or confirmation write and no endpoint list
// reaches the engine once it returns.
func (s *Service) joinEngineEvents() {
	l := s.lifecycle
	if l.eventsCancel != nil {
		l.eventsCancel()
		<-l.eventsDone
		l.eventsCancel = nil
	}
	// The announcer is the only caller of the engine's setter: once it is
	// joined, no list reaches an engine that teardown is about to close.
	if l.announcer != nil {
		l.announcer.stop()
		l.announcer = nil
	}
}

// closeEngine drains the HTTP/3 server and closes e, which is nil at a shutdown
// with no engine. On shutdown it closes the region and removes the API host
// entry between the drain and the close, then stops the replica monitor, which
// releases the lease, and joins the workers. The engine closes before the lease
// is released, so no successor holds the lease while this engine is open, and
// the host entry is removed while this process still holds it.
func (s *Service) closeEngine(e engineHandle, reason string, shutdownCtx context.Context) {
	l := s.lifecycle
	if l.server != nil {
		// A stop the lease forces skips the drain: closing the engine below
		// closes every connection at once.
		if !l.graceless {
			s.drainServer(shutdownCtx)
		}
		l.server = nil
	}
	if shutdownCtx != nil {
		s.beginStop()
		if coord, _ := s.coordination(); coord != nil {
			l.shutdownErr = errors.Join(l.shutdownErr, coord.closeForShutdown(e != nil))
		}
	}
	if e != nil {
		if err := e.Close(); err != nil {
			if shutdownCtx != nil {
				l.shutdownErr = errors.Join(l.shutdownErr, err)
			}
			s.cfg.Logger.WarnContext(s.ctx, "direct connections: engine close failed", "component", "directconn", "error", err)
		}
	}
	if shutdownCtx != nil {
		if s.replica != nil {
			// halt ends a census or renewal in flight, so the stop does not wait for it.
			l.shutdownErr = errors.Join(l.shutdownErr, s.replica.halt(shutdownCtx))
		}
		// The service context ends last: the engine and its workers ran under it
		// until the engine closed.
		s.cancelService()
		s.checkWorkers.Wait()
		l.coordWorkers.Wait()
		if s.replicaEventsDone != nil {
			<-s.replicaEventsDone
		}
	}
	if reason == "" {
		// A restart: the engine row goes from its old state to the new one, with
		// no off row in between.
		return
	}
	l.mu.Lock()
	l.feature.State, l.feature.Reason = stateOff, reason
	l.pending = append(l.pending, l.feature)
	l.mu.Unlock()
}

// drainServer shuts the HTTP/3 server down. A nil shutdownCtx uses a
// checkTimeout bound and leaves failures to the log. When shutdownCtx has a
// deadline, open streams may run until drainReserve before it; the server then
// closes them, so the steps after the drain keep that time.
func (s *Service) drainServer(shutdownCtx context.Context) {
	l := s.lifecycle
	ctx := shutdownCtx
	cancel := func() {}
	if ctx == nil {
		ctx, cancel = context.WithTimeout(context.Background(), checkTimeout)
	} else if deadline, ok := ctx.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-drainReserve))
	}
	defer cancel()
	switch err := l.server.Shutdown(ctx); {
	case err == nil:
	case shutdownCtx != nil && shutdownCtx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		// The server closed the streams that were still open when the drain
		// time ended. That is the designed cut, not a failure.
		s.cfg.Logger.WarnContext(shutdownCtx, "direct connections: open HTTP/3 streams closed at the drain deadline", "component", "directconn")
	default:
		if shutdownCtx != nil {
			l.shutdownErr = errors.Join(l.shutdownErr, err)
		}
		s.cfg.Logger.WarnContext(ctx, "direct connections: HTTP/3 shutdown failed", "component", "directconn", "error", err)
	}
}

// cancelService cancels the service context under mu. Registration in
// readAndStart checks s.ctx under the same lock, so no check worker registers
// after this returns.
func (s *Service) cancelService() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel()
}

// Publish outside the lifecycle lock, matching Status's service-to-lifecycle
// lock order. Keep transitions until the first probe snapshot exists.
func (s *Service) publishEngineFeatures() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return
	}
	l := s.lifecycle
	l.mu.Lock()
	features := append(l.pending, l.feature)
	l.pending = nil
	l.mu.Unlock()
	// The direct row follows the engine row, so it is republished with it.
	for _, f := range s.last.status.Features {
		if f.Feature == featureDirect {
			direct := []Feature{f}
			s.projectDirect(direct, s.last.status.Enabled)
			features = append(features, direct[0])
		}
	}
	s.logFeatureStates(s.ctx, s.last.status.Enabled, features, false)
}
