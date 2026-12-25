package directconn

import (
	"context"
	"errors"
	"slices"

	"github.com/darthShadow/shunpike/coordination/server"
)

// claimSent records owner before its claim of the API host is sent.
func (s *Service) claimSent(owner server.HostOwner) {
	l := s.lifecycle
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.hostOwners, owner) {
		l.hostOwners = append(l.hostOwners, owner)
	}
}

// claimAccepted records that owner holds the API host, so no earlier claim of
// this process does.
func (s *Service) claimAccepted(owner server.HostOwner) {
	l := s.lifecycle
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hostOwners = []server.HostOwner{owner}
}

// hostClaims returns the owners of this process that may hold the API host.
func (s *Service) hostClaims() []server.HostOwner {
	l := s.lifecycle
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.hostOwners)
}

func (s *Service) forgetHostClaims() {
	l := s.lifecycle
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hostOwners = nil
}

// withdrawHost removes the host entry this process may have published and wakes
// the held netmaps, so devices stop being offered a host whose engine is off. It
// runs when direct connections are disabled, after the engine has closed and
// before the lease is released. A failure is classified and logged and blocks
// neither the release nor the lease's tombstone.
func (s *Service) withdrawHost() {
	owners := s.hostClaims()
	if len(owners) == 0 {
		return
	}
	coord, _ := s.coordination()
	if coord == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, storeTimeout)
	defer cancel()
	err := coord.removeHost(ctx, owners)
	if err == nil || errors.Is(err, errNotLeaseHolder) {
		// Gone, or left to the lease's new holder: this process has none to withdraw.
		s.forgetHostClaims()
	}
	s.storeResult(ctx, "host withdrawal", err)
	coord.srv.WakeAll()
}
