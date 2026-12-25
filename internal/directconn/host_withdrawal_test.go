package directconn

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
)

// heldHostStore counts host deletes and, once hold is set, keeps a host write
// under way until release closes. written receives that write's result.
type heldHostStore struct {
	CoordinationStore

	hold, writing atomic.Bool
	release       chan struct{}
	written       chan error
	deletes       atomic.Int32
}

func (s *heldHostStore) PutHost(ctx context.Context, h server.HostEntry, owner server.HostOwner, now time.Time) error {
	if !s.hold.Load() {
		return s.CoordinationStore.PutHost(ctx, h, owner, now) //nolint:wrapcheck // A test double passes the store's result through.
	}
	s.writing.Store(true)
	<-s.release
	err := s.CoordinationStore.PutHost(ctx, h, owner, now)
	s.written <- err
	return err //nolint:wrapcheck // A test double passes the store's result through.
}

func (s *heldHostStore) DeleteHost(ctx context.Context, label string, owner server.HostOwner) error {
	s.deletes.Add(1)
	return s.CoordinationStore.DeleteHost(ctx, label, owner) //nolint:wrapcheck // A test double passes the store's result through.
}

// A stop that begins while a host write is under way lets the write finish before
// it deletes the entry or closes the engine. A delete that overtook the write
// could leave a stopped engine listed until its presence lapses.
func TestStopWaitsForAHostWriteUnderWay(t *testing.T) {
	for _, tc := range []struct {
		name     string
		shutdown bool
	}{{name: "disable"}, {name: "shutdown", shutdown: true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newLifecycleFixture(t, "enabled")
				defer f.cleanup()
				store := &heldHostStore{CoordinationStore: newMemoryStore(), release: make(chan struct{}), written: make(chan error, 1)}
				coord, err := NewCoordination(CoordinationConfig{Store: store, AuthSecret: testAuthSecret, Clock: time.Now})
				if err != nil {
					t.Fatal(err)
				}
				f.svc.SetCoordination(coord)
				// Released before cleanup, so a failed case leaves nothing blocked.
				release := sync.OnceFunc(func() { close(store.release) })
				defer release()
				f.apply()
				store.hold.Store(true)
				f.advance(hostRefreshInterval)
				if !store.writing.Load() {
					t.Fatal("no host write is under way after a refresh interval")
				}

				// Shutdown returns only once the engine is gone; a disable returns at once.
				stopped := make(chan error, 1)
				if tc.shutdown {
					go func() { stopped <- f.svc.Shutdown(t.Context()) }()
					synctest.Wait()
				} else {
					f.store.set("direct_connections.enabled", "false")
					f.apply()
				}
				if deletes, closes, returned := store.deletes.Load(), f.engines[0].closes.Load(), len(stopped); deletes != 0 || closes != 0 || returned != 0 {
					t.Fatalf("with the host write under way: host deletes=%d engine closes=%d shutdown returns=%d, want 0 of each", deletes, closes, returned)
				}

				release()
				synctest.Wait()
				if err := <-store.written; err != nil {
					t.Fatalf("the host write under way failed: %v", err)
				}
				if tc.shutdown {
					if err := <-stopped; err != nil {
						t.Fatalf("Shutdown: %v", err)
					}
				}
				hosts, err := store.Hosts(t.Context(), time.Now())
				if closes := f.engines[0].closes.Load(); err != nil || len(hosts) != 0 || closes != 1 {
					t.Fatalf("after the write: hosts=%+v err=%v engine closes=%d, want no host and 1 close", hosts, err, closes)
				}
			})
		})
	}
}

// A restart does not remove the host entry, so after a restart whose claim failed
// the entry that stands belongs to the engine before. Teardown deletes with every
// owner of this process that may hold it.
func TestHostTeardownAfterFailedClaim(t *testing.T) {
	disable := func(_ *testing.T, f *hostFixture) {
		f.lifecycleFixture.store.set("direct_connections.enabled", "false")
		f.apply()
	}
	shutdown := func(t *testing.T, f *hostFixture) { shutdownService(t, f.svc) }
	for name, tc := range map[string]struct {
		// restart is what the fixture does to the next engine's start.
		restart  string
		teardown func(*testing.T, *hostFixture)
	}{
		"disable":                       {restart: "enabled", teardown: disable},
		"shutdown":                      {restart: "enabled", teardown: shutdown},
		"shutdown after a failed start": {restart: "start failure", teardown: shutdown},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, store := newFaultHostFixture(t, nil)
				defer f.cleanup()
				store.set(func() { store.claimsDown = true })
				f.name = tc.restart
				f.engines[0].port++
				f.engines[0].changed <- struct{}{}
				synctest.Wait()
				if f.calls != 2 {
					t.Fatalf("engine starts = %d, want the restart", f.calls)
				}
				wantClaims := 2
				if tc.restart == "start failure" {
					wantClaims = 1
				}
				claims, _ := store.written()
				if len(claims) != wantClaims {
					t.Fatalf("claim owners = %q, want %d", claims, wantClaims)
				}
				if keys := store.hostKeys(t); !slices.Equal(keys, []protocol.NodeKey{{0xA1}}) {
					t.Fatalf("host keys = %x before teardown, want the first engine's", keys)
				}
				tc.teardown(t, f)
				if keys := store.hostKeys(t); len(keys) != 0 {
					t.Fatalf("host keys = %x after teardown, want none", keys)
				}
			})
		})
	}
}
