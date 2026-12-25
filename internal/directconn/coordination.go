package directconn

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
)

// Register stores the registration in body for the device the principal names.
// The principal comes from Authorize. It returns an error wrapping
// protocol.ErrTooLarge for a body over 64 KiB, protocol.ErrInvalid for a
// malformed one, server.ErrUnauthorized when the entry no longer holds the
// principal's node key or the body names another key, and server.ErrUnavailable
// when the store cannot answer. A stored registration is loaded into the peer
// cache at once, so the engine can accept the device before the next refresh.
func (c *Coordination) Register(ctx context.Context, principal server.Principal, body io.Reader) error {
	reg, err := protocol.DecodeRegistration(body)
	if err != nil {
		return err //nolint:wrapcheck // The caller maps the protocol sentinels.
	}
	if err := c.srv.Register(ctx, principal, reg); err != nil {
		return err //nolint:wrapcheck // The caller maps the server sentinels.
	}
	c.directory.Reload(ctx, principal.NodeKey)
	return nil
}

// Netmap returns the device's view of the hosts. A version equal to the current
// one holds the call until the view changes, the hold ends or ctx ends. Once the
// server is stopping, every call answers at once.
func (c *Coordination) Netmap(ctx context.Context, principal server.Principal, version string) (protocol.Netmap, error) {
	if c.stopping.Load() {
		version = ""
	}
	return c.srv.Netmap(ctx, principal, version) //nolint:wrapcheck // The caller maps the server sentinels.
}

// hostEntry is the API host's entry for reg. It lives for the server's presence
// period, so the caller repeats the write.
func hostEntry(reg protocol.Registration) server.HostEntry {
	return server.HostEntry{Label: coordinationHostLabel, NodeKey: reg.NodeKey, DiscoKey: reg.DiscoKey, Endpoints: reg.Endpoints}
}

// hostOwner returns the owner the store records for the API host, or "".
func (c *Coordination) hostOwner(ctx context.Context) (server.HostOwner, error) {
	return c.srv.HostOwner(ctx, coordinationHostLabel) //nolint:wrapcheck // The caller classifies store errors.
}

// claimHost takes the API host for owner in place of prev, "" for no owner, and
// writes reg as its first entry. A claim whose owner already holds the host
// succeeds and writes nothing.
func (c *Coordination) claimHost(ctx context.Context, reg protocol.Registration, prev, owner server.HostOwner) error {
	return c.srv.ClaimHost(ctx, hostEntry(reg), prev, owner) //nolint:wrapcheck // The caller classifies store errors.
}

// putHost publishes the API host's identity and endpoints while owner holds the
// host.
func (c *Coordination) putHost(ctx context.Context, reg protocol.Registration, owner server.HostOwner) error {
	return c.srv.PutHost(ctx, hostEntry(reg), owner) //nolint:wrapcheck // The caller classifies store errors.
}

// removeHost removes the API host entry and every confirmation under it with
// whichever of owners holds the host, and returns nil when none of them does. On
// Redis the removal is fenced by the lease: while another process holds it, the
// removal is refused with errNotLeaseHolder and that process's entries stay.
func (c *Coordination) removeHost(ctx context.Context, owners []server.HostOwner) error {
	for _, owner := range owners {
		if err := c.srv.DeleteHost(ctx, coordinationHostLabel, owner); !errors.Is(err, server.ErrStaleHost) {
			return err //nolint:wrapcheck // The caller classifies store errors.
		}
	}
	return nil
}

// forgetEvicted follows a claim or host write under key that returned err. Such a
// write removes any device under the key from the store, so unless the store
// refused it, this process forgets that device, or a remembered miss, and closes
// its stream.
func (c *Coordination) forgetEvicted(key protocol.NodeKey, err error) {
	if errors.Is(err, errNotLeaseHolder) || errors.Is(err, server.ErrStaleHost) || errors.Is(err, server.ErrHostUnclaimed) {
		return
	}
	if !c.directory.InvalidateNonHost(key) {
		return
	}
	if r := c.region.peek(); r != nil {
		r.Disconnect(key)
	}
}

// setConfirmation records the API host's confirmation of a device while owner
// holds the host. An unchanged confirmation renews its lifetime without waking
// the device's held netmap.
func (c *Coordination) setConfirmation(ctx context.Context, owner server.HostOwner, confirmation protocol.Confirmation) error {
	return c.srv.SetConfirmation(ctx, coordinationHostLabel, owner, confirmation) //nolint:wrapcheck // The caller classifies store errors.
}

// clearConfirmation removes the API host's confirmation of a device while owner
// holds the host.
func (c *Coordination) clearConfirmation(ctx context.Context, owner server.HostOwner, device protocol.NodeKey) error {
	return c.srv.ClearConfirmation(ctx, coordinationHostLabel, owner, device) //nolint:wrapcheck // The caller classifies store errors.
}

// Directory is the peer cache of the replica that terminates direct connections.
func (c *Coordination) Directory() *server.Directory { return c.directory }

// run keeps the coordination server's host view and the peer cache fresh, and
// logs the region's drops and closes, until ctx ends.
func (c *Coordination) run(ctx context.Context) {
	var workers sync.WaitGroup
	workers.Go(func() { _ = c.srv.Run(ctx) }) // returns nil on cancellation
	workers.Go(func() { c.logRegionCounters(ctx) })
	_ = c.directory.Run(ctx) // returns nil on cancellation
	workers.Wait()
}
