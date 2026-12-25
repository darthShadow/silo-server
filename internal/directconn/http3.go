package directconn

import (
	"context"
	"net/http"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/darthShadow/shunpike/engine"
	"github.com/darthShadow/shunpike/engine/peerhttp3"
)

// NewHTTP3Server registers a fresh peerhttp3 server on e, which serves at once.
// Requests carry the admitted peer's observed endpoint, its device and policy
// from the peer cache, and the direct path; a missing piece of direct evidence
// returns 421, after the wait in awaitPeerPath. The caller shuts down the server
// before closing e.
func (s *Service) NewHTTP3Server(e *engine.Engine, handler http.Handler) (*peerhttp3.Server, error) {
	coord, paths := s.coordination()
	lookup := func(context.Context, protocol.NodeKey) (server.PeerEntry, bool) { return server.PeerEntry{}, false }
	var observe func(protocol.NodeKey, engine.PathStatus) pathRecord
	var await func(context.Context, protocol.NodeKey, engine.PathStatus) engine.PathStatus
	if coord != nil {
		lookup, observe = coord.directory.Lookup, paths.observe
		await = func(ctx context.Context, peer protocol.NodeKey, status engine.PathStatus) engine.PathStatus {
			return s.awaitPeerPath(ctx, e, e.DiscoKey(), coord.directory.Lookup, peer, status)
		}
	}
	// Inside wrapDirect, so only an admitted Direct request is counted.
	return newHTTP3Server(e, lookup, observe, await, s.transfers.wrap(handler))
}

// newHTTP3Server serves handler behind wrapDirect. observe, when set, sees each
// request's path status so the path record stays current. await, when set, is
// asked for the path of a request whose peer has no direct path yet.
func newHTTP3Server(e *engine.Engine, lookup func(context.Context, protocol.NodeKey) (server.PeerEntry, bool), observe func(protocol.NodeKey, engine.PathStatus) pathRecord, await func(context.Context, protocol.NodeKey, engine.PathStatus) engine.PathStatus, handler http.Handler) (*peerhttp3.Server, error) {
	source := func(ctx context.Context) observedPeer {
		conn, ok := peerhttp3.ConnFromContext(ctx)
		if !ok {
			return observedPeer{}
		}
		return observePeer(ctx, e, conn.Peer(), observe, await)
	}
	return peerhttp3.NewServer(e, peerhttp3.H3(), wrapDirect(CapabilityHostID, source, lookup, handler))
}

// peerEngine is the part of an engine observePeer reads.
type peerEngine interface {
	Path(protocol.NodeKey) engine.PathStatus
	LocalPort() uint16
}

// observePeer is what the engine knows about the admitted peer of one request:
// its path, after await when the path is not direct yet and await is set, and
// the path's generation when observe is set.
func observePeer(ctx context.Context, e peerEngine, peer protocol.NodeKey, observe func(protocol.NodeKey, engine.PathStatus) pathRecord, await func(context.Context, protocol.NodeKey, engine.PathStatus) engine.PathStatus) observedPeer {
	out := observedPeer{Key: peer}
	status := e.Path(peer)
	if status.Class != engine.PathDirect && await != nil {
		out.SettleUntil = time.Now().Add(pathSettleBudget)
		status = await(ctx, peer, status)
	}
	out.Endpoint, out.LocalPort = status.Endpoint, e.LocalPort()
	if observe != nil {
		out.Generation = observe(peer, status).generation
	}
	return out
}
