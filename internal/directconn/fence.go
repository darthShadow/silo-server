package directconn

import (
	"sync/atomic"
	"time"
)

// grantFence is the lease window of one engine: the grant it starts under and
// that grant's local deadline. It closes once the grant ends or the deadline
// passes, and never opens again. The engine's packet permit
// (engine.Config.PacketPermitDeadline), which covers discovery and HTTP/3, and
// the coordination writes share one fence, so they close together. The check
// cannot cover a process paused between the check and
// the act it guards; the lease's TTL margin bounds that case.
type grantFence struct {
	monitor *replicaMonitor
	grant   uint64
	closed  atomic.Bool
}

// newGrantFence returns the fence of grant on m. A nil monitor, as without
// Redis, has no lease and returns a nil fence, which is always open.
func newGrantFence(m *replicaMonitor, grant uint64) *grantFence {
	if m == nil {
		return nil
	}
	return &grantFence{monitor: m, grant: grant}
}

// until returns the grant's local deadline while the fence is open, and the
// zero time once it has closed. An open grant costs one atomic read of the
// monitor's published window and the clock, with no lock: the engine calls this
// for every data packet. A window that reads as ended is confirmed under the
// monitor's lock before the fence latches: a renewal that the monitor has
// accepted and not yet published would otherwise close the fence of a grant that
// stays held, and the engine would drop every packet. The lock waits for that
// publication, so the confirmed window is the monitor's current one, and a latch
// is final only for a window that has really ended.
func (f *grantFence) until() time.Time {
	if f.closed.Load() {
		return time.Time{}
	}
	grant, until := f.monitor.window()
	if grant == f.grant && time.Now().Before(until) {
		return until
	}
	grant, until = f.monitor.settledWindow()
	if grant != f.grant || !time.Now().Before(until) {
		f.closed.Store(true)
		return time.Time{}
	}
	return until
}

// open reports whether the fence still admits packets and writes.
func (f *grantFence) open() bool {
	return f == nil || !f.until().IsZero()
}
