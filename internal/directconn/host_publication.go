package directconn

import (
	"context"
	"errors"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/darthShadow/shunpike/engine"
)

// claimState is how far one engine's claim of the API host has come.
type claimState uint8

const (
	// hostUnclaimed: the store has accepted no claim of this engine.
	hostUnclaimed claimState = iota
	// hostClaimed: the engine writes the host entry and the confirmations.
	hostClaimed
	// hostReplaced: the store refused a write because another owner holds the
	// host, and the engine writes nothing more.
	hostReplaced
)

// hostPublication is one engine's host entry state. startEngine and then the
// engine's event worker use it in turn, never at once.
type hostPublication struct {
	// gate holds the engine's first region dial until the host entry exists.
	gate *dialGate
	// owner is this engine's claim of the host, the same on every attempt.
	owner server.HostOwner
	state claimState
	// claimFailed is set once a claim returned an error. That claim may have
	// been applied, and a repeat then succeeds without writing, so only a host
	// write shows that the entry exists.
	claimFailed bool
	// fence is the engine's grant fence; nil without a lease.
	fence *grantFence
	// outside is the engine's outside-reachability record; nil in a fixture
	// that exercises only the host entry.
	outside *outsideRecord
}

// publishHost claims the API host for the engine and then writes its entry. The
// lease holder is the rightful writer, so the claim takes the host from whichever
// owner the store records, which hides that owner's entry and confirmations. A
// claim accepted on the first attempt writes the entry and opens the dial gate;
// after a failed claim, a host write must succeed before the gate opens. It
// returns the engine's registration and whether confirmations may be published:
// the engine was still open to give a registration and holds the claim. A store
// failure is classified but does not hide the registration. Once the engine's
// grant fence has closed or another owner holds a claimed host, it writes nothing
// and returns false.
func (s *Service) publishHost(c *Coordination, e engineHandle, host *hostPublication) (protocol.Registration, bool) {
	reg, err := e.Registration()
	if err != nil {
		return protocol.Registration{}, false
	}
	if host.state == hostReplaced || !host.fence.open() {
		return reg, false
	}
	if host.state == hostUnclaimed {
		s.claimUnclaimedHost(c, reg, host)
		if host.state != hostClaimed || !host.claimFailed {
			return reg, host.state == hostClaimed
		}
	}
	s.writeHost(c, reg, host)
	return reg, host.state == hostClaimed
}

// claimUnclaimedHost claims the host from the owner the store records now. Both
// calls share one storeTimeout.
func (s *Service) claimUnclaimedHost(c *Coordination, reg protocol.Registration, host *hostPublication) {
	ctx, cancel := context.WithTimeout(s.ctx, storeTimeout)
	defer cancel()
	prev, err := c.hostOwner(ctx)
	if err != nil {
		s.storeResult(ctx, "host claim", err)
		return
	}
	s.claimHost(ctx, c, reg, prev, host)
}

// claimHost claims the host for the engine in place of prev. A refusal for
// another owner leaves an unclaimed engine to read the owner again on its next
// pass, and replaces an engine that had claimed the host before.
func (s *Service) claimHost(ctx context.Context, c *Coordination, reg protocol.Registration, prev server.HostOwner, host *hostPublication) {
	if !host.fence.open() {
		return
	}
	// The claim can apply with its reply lost, so its entry may stand from here.
	s.claimSent(host.owner)
	err := c.claimHost(ctx, reg, prev, host.owner)
	c.forgetEvicted(reg.NodeKey, err)
	if err != nil {
		host.claimFailed = true
		if host.state == hostClaimed && errors.Is(err, server.ErrStaleHost) {
			s.replaceHost(ctx, host, err)
			return
		}
		s.storeResult(ctx, "host claim", err)
		return
	}
	s.claimAccepted(host.owner)
	host.state = hostClaimed
	s.storeResult(ctx, "host claim", nil)
	if !host.claimFailed {
		openDialGate(c, host, reg.NodeKey)
	}
}

// writeHost writes the entry of a claimed host. A store that has lost its record
// of the host is claimed once more, in place of no owner.
func (s *Service) writeHost(c *Coordination, reg protocol.Registration, host *hostPublication) {
	if !host.fence.open() {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, storeTimeout)
	defer cancel()
	err := c.putHost(ctx, reg, host.owner)
	c.forgetEvicted(reg.NodeKey, err)
	if errors.Is(err, server.ErrStaleHost) {
		s.replaceHost(ctx, host, err)
		return
	}
	s.storeResult(ctx, "host entry", err)
	switch {
	case err == nil:
		openDialGate(c, host, reg.NodeKey)
	case errors.Is(err, server.ErrHostUnclaimed):
		claimCtx, claimCancel := context.WithTimeout(s.ctx, storeTimeout)
		defer claimCancel()
		s.claimHost(claimCtx, c, reg, "", host)
	}
}

// openDialGate opens the engine's dial gate, on the first call only, after
// dropping the cached entry for the host's key, which an earlier engine of this
// process may have left with another discovery key.
func openDialGate(c *Coordination, host *hostPublication, key protocol.NodeKey) {
	host.gate.release(func() { c.directory.Invalidate(key) })
}

// replaceHost ends the engine's store writes: the store refused one because
// another owner holds the host. It closes no connection, and the engine runs
// until it is stopped. No confirmation is renewed after this, so each local one
// expires confirmationLifetime after its last publication, and fresh playback
// decisions then stop selecting this engine's direct API path.
func (s *Service) replaceHost(ctx context.Context, host *hostPublication, err error) {
	host.state = hostReplaced
	// The store answered, so an outage recorded before this write is over.
	s.storeResult(ctx, "host entry", nil)
	s.cfg.Logger.WarnContext(ctx, "direct connections: the store records another owner of the API host; this engine writes no more to the coordination store", "component", "directconn", "error", err)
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
// call retries. Once the engine's grant fence has closed it writes nothing, and a
// clear it skips stays in the set. A write refused because another owner holds
// the host replaces the engine, ends the call and returns published.
func (s *Service) syncConfirmations(ctx context.Context, c *Coordination, host *hostPublication, current []protocol.Confirmation, published map[protocol.NodeKey]protocol.Confirmation, renew bool) map[protocol.NodeKey]protocol.Confirmation {
	_, paths := s.coordination()
	next := make(map[protocol.NodeKey]protocol.Confirmation, len(current))
	present := make(map[protocol.NodeKey]bool, len(current))
	for _, confirmation := range current {
		present[confirmation.Peer] = true
		if old, ok := published[confirmation.Peer]; ok && old == confirmation && !renew {
			next[confirmation.Peer] = confirmation
			continue
		}
		if !host.fence.open() {
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
		err := c.setConfirmation(writeCtx, host.owner, confirmation)
		cancel()
		if errors.Is(err, server.ErrStaleHost) {
			s.replaceHost(ctx, host, err)
			return published
		}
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
		if !host.fence.open() {
			next[peer] = old
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
		err := c.clearConfirmation(writeCtx, host.owner, peer)
		cancel()
		if errors.Is(err, server.ErrStaleHost) {
			s.replaceHost(ctx, host, err)
			return published
		}
		if err == nil || errors.Is(err, server.ErrNotFound) {
			paths.setConfirmed(peer, false)
			continue
		}
		next[peer] = old
		s.storeResult(ctx, "confirmation", err)
	}
	return next
}
