package directconn

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The packet path judges a packet from the window the monitor published and
// takes no monitor lock, so a monitor that holds its lock through an update
// cannot stall packets.
func TestFenceCheckDoesNotWaitForTheMonitorLock(t *testing.T) {
	m := leaseHookMonitor(t, func(leaseOp) bool { return false }, func(leaseOp) time.Duration { return 0 })
	m.update(t.Context())
	grant, _ := m.window()
	fence := newGrantFence(m, grant)
	m.mu.Lock()
	defer m.mu.Unlock()
	checked := make(chan bool, 1)
	go func() { checked <- fence.open() }()
	select {
	case open := <-checked:
		if !open {
			t.Fatal("the fence of the open grant is closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fence check waited for the monitor lock")
	}
}

// Renewals publish a new deadline while packets are being judged; every packet
// of the open grant is admitted. Run under -race, it catches a window read that
// is not synchronized with its publication.
func TestFenceStaysOpenWhileTheMonitorRenews(t *testing.T) {
	m := leaseHookMonitor(t, func(leaseOp) bool { return false }, func(leaseOp) time.Duration { return 0 })
	m.update(t.Context())
	grant, _ := m.window()
	fence := newGrantFence(m, grant)
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 5000 {
				if !fence.open() {
					t.Error("the fence of the open grant closed during a renewal")
					return
				}
			}
		})
	}
	for range 100 {
		m.update(t.Context())
	}
	readers.Wait()
}

// A renewal the monitor has accepted but not yet published must not close the
// fence of a grant that stays held. The monitor's fields hold the extended
// deadline while the published window still reads as ended, the state a fence
// check meets between the monitor's deadline judgment and its publication.
func TestFenceStaysOpenWhenARenewalIsNotYetPublished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := leaseHookMonitor(t, func(leaseOp) bool { return false }, func(leaseOp) time.Duration { return 0 })
		m.update(t.Context())
		grant, until := m.window()
		fence := newGrantFence(m, grant)
		time.Sleep(time.Until(until)) //nolint:forbidigo // Fake clock inside the synctest bubble: it reaches the published deadline.
		renewed := time.Now().Add(engineLeaseSelfStop)
		m.mu.Lock()
		m.deadline = renewed
		m.mu.Unlock()
		if !fence.open() {
			t.Fatal("the fence closed on a published window that a renewal had already extended")
		}
		if got := fence.until(); !got.Equal(renewed) {
			t.Fatalf("fence deadline = %v, want the renewed deadline %v", got, renewed)
		}
	})
}

// A window that has really ended closes the fence for good: a later extension of
// the monitor's deadline does not reopen it.
func TestFenceStaysClosedAfterItsWindowEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := leaseHookMonitor(t, func(leaseOp) bool { return false }, func(leaseOp) time.Duration { return 0 })
		m.update(t.Context())
		grant, until := m.window()
		fence := newGrantFence(m, grant)
		time.Sleep(time.Until(until)) //nolint:forbidigo // Fake clock inside the synctest bubble: it reaches the deadline.
		if fence.open() {
			t.Fatal("the fence is open at its deadline")
		}
		m.mu.Lock()
		m.deadline = time.Now().Add(engineLeaseSelfStop)
		m.mu.Unlock()
		if fence.open() {
			t.Fatal("the fence reopened after its window ended")
		}
	})
}
