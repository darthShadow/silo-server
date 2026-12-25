package directconn

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/darthShadow/shunpike/coordination/server/storetest"
	"github.com/redis/go-redis/v9"
)

// The store cases below run against miniredis, which only imitates a Redis
// server's script atomicity, TIME and KEEPTTL.
// The labels are the file's own "api" and those of shunpike's store suite.
var labLabels = []string{"api", "host", "other", "old", "new", "one", "two"}

var labNow = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// labFence is the presence ID the test stores write host entries and
// confirmations under; seedLease makes it the engine lease's value.
const labFence = "test-replica:fence"

// seedLease sets the engine lease to fence with no expiry, as the replica
// monitor of the process with that presence ID would.
func seedLease(t *testing.T, client *redis.Client, fence string) {
	t.Helper()
	if err := client.Set(t.Context(), engineLeaseKey, fence, 0).Err(); err != nil {
		t.Fatalf("seed engine lease: %v", err)
	}
}

func labDevice(account, id string, key byte) server.Device {
	return server.Device{
		Ref:          server.DeviceRef{Account: server.AccountID(account), Device: server.DeviceID(id)},
		NodeKey:      protocol.NodeKey{key},
		Policy:       []byte("direct"),
		LeaseExpires: labNow.Add(time.Minute),
	}
}

func labRegistration(d server.Device) protocol.Registration {
	return protocol.Registration{NodeKey: d.NodeKey, DiscoKey: protocol.DiscoKey{1}, Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:1234")}}
}

func miniredisStore(t *testing.T) (*redis.Client, *redisStore) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, newRedisStore(client, labLabels, labFence)
}

// redisClockStore runs each call of shunpike's store suite with Redis time at
// the call's now: it sets miniredis time to now and moves every TTL by the
// forward step, so the suite's clock and Redis time agree. A step back moves no
// TTL. One fixture uses one redisClockStore.
type redisClockStore struct {
	*redisStore
	mr   *miniredis.Miniredis
	mu   sync.Mutex
	last time.Time
}

func (s *redisClockStore) at(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.last.IsZero() && now.After(s.last) {
		s.mr.FastForward(now.Sub(s.last))
	}
	s.mr.SetTime(now)
	s.last = now
}

func (s *redisClockStore) PutDeviceReplacing(ctx context.Context, d server.Device, replacing []byte, maxPerAccount int, now time.Time) (protocol.NodeKey, error) {
	s.at(now)
	return s.redisStore.PutDeviceReplacing(ctx, d, replacing, maxPerAccount, now)
}

// DeleteDeviceIf sets Redis time and moves no TTL: the suite deletes at a lapsed
// entry's deadline and then reads other entries at an earlier now, and an expired
// key does not come back. The script's own lease comparison judges the entry.
func (s *redisClockStore) DeleteDeviceIf(ctx context.Context, ref server.DeviceRef, nodeKey protocol.NodeKey, policy []byte, now time.Time) (bool, error) {
	s.mr.SetTime(now)
	return s.redisStore.DeleteDeviceIf(ctx, ref, nodeKey, policy, now)
}

func (s *redisClockStore) Device(ctx context.Context, ref server.DeviceRef, now time.Time) (server.Device, error) {
	s.at(now)
	return s.redisStore.Device(ctx, ref, now)
}

func (s *redisClockStore) DeviceByNodeKey(ctx context.Context, k protocol.NodeKey, now time.Time) (server.Device, error) {
	s.at(now)
	return s.redisStore.DeviceByNodeKey(ctx, k, now)
}

func (s *redisClockStore) ListDevices(ctx context.Context, account server.AccountID, now time.Time) ([]server.Device, error) {
	s.at(now)
	return s.redisStore.ListDevices(ctx, account, now)
}

func (s *redisClockStore) PutRegistration(ctx context.Context, ref server.DeviceRef, reg protocol.Registration, presenceExpires, now time.Time) error {
	s.at(now)
	return s.redisStore.PutRegistration(ctx, ref, reg, presenceExpires, now)
}

func (s *redisClockStore) HostOwner(ctx context.Context, label string, now time.Time) (server.HostOwner, error) {
	s.at(now)
	return s.redisStore.HostOwner(ctx, label, now)
}

func (s *redisClockStore) ClaimHost(ctx context.Context, h server.HostEntry, prev, owner server.HostOwner, now time.Time) error {
	s.at(now)
	return s.redisStore.ClaimHost(ctx, h, prev, owner, now)
}

func (s *redisClockStore) PutHost(ctx context.Context, h server.HostEntry, owner server.HostOwner, now time.Time) error {
	s.at(now)
	return s.redisStore.PutHost(ctx, h, owner, now)
}

func (s *redisClockStore) Hosts(ctx context.Context, now time.Time) ([]server.HostEntry, error) {
	s.at(now)
	return s.redisStore.Hosts(ctx, now)
}

func (s *redisClockStore) PutConfirmation(ctx context.Context, hostLabel string, owner server.HostOwner, ref server.DeviceRef, c *protocol.Confirmation, expires, now time.Time) error {
	s.at(now)
	return s.redisStore.PutConfirmation(ctx, hostLabel, owner, ref, c, expires, now)
}

func (s *redisClockStore) Confirmations(ctx context.Context, ref server.DeviceRef, now time.Time) (map[string]protocol.Confirmation, error) {
	s.at(now)
	return s.redisStore.Confirmations(ctx, ref, now)
}

func TestRedisStoreConformance(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	storetest.Run(t, func(t *testing.T) server.Store {
		mr.FlushAll()
		seedLease(t, client, labFence)
		return &redisClockStore{redisStore: newRedisStore(client, labLabels, labFence), mr: mr}
	})
	runConditionalStoreConformance(t, func(t *testing.T) CoordinationStore {
		mr.FlushAll()
		// Unset miniredis time follows the wall clock; the cases run at labNow.
		mr.SetTime(labNow)
		seedLease(t, client, labFence)
		return newRedisStore(client, labLabels, labFence)
	}, redisConditionalHooks)
}

// TestRedisFencedWritesNeedTheLease: host claims, host and confirmation writes,
// and the host withdrawal go through only while the engine lease holds the
// store's fence, whoever owns the label.
func TestRedisFencedWritesNeedTheLease(t *testing.T) {
	ref := server.DeviceRef{Account: "1", Device: "tv"}
	host := func(disco byte) server.HostEntry {
		return server.HostEntry{Label: "api", NodeKey: protocol.NodeKey{8}, DiscoKey: protocol.DiscoKey{disco},
			Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.8:41641")}, PresenceExpires: labNow.Add(time.Minute)}
	}
	conf := func(disco byte) *protocol.Confirmation {
		return &protocol.Confirmation{Peer: protocol.NodeKey{1}, DiscoKey: protocol.DiscoKey{disco}, Endpoint: netip.MustParseAddrPort("192.0.2.1:1234")}
	}
	const owner = server.HostOwner("owner")
	// fixture claims the label and writes a confirmation under the lease, then
	// leaves the lease as lease ("" deletes it).
	fixture := func(t *testing.T, lease string) (*redis.Client, *redisStore) {
		t.Helper()
		client, store := miniredisStore(t)
		seedLease(t, client, labFence)
		if err := store.ClaimHost(t.Context(), host(1), "", owner, labNow); err != nil {
			t.Fatal(err)
		}
		if err := store.PutConfirmation(t.Context(), "api", owner, ref, conf(1), labNow.Add(time.Minute), labNow); err != nil {
			t.Fatal(err)
		}
		if lease == "" {
			if err := client.Del(t.Context(), engineLeaseKey).Err(); err != nil {
				t.Fatal(err)
			}
		} else {
			seedLease(t, client, lease)
		}
		return client, store
	}
	raw := func(t *testing.T, client *redis.Client) map[string]string {
		t.Helper()
		got := make(map[string]string)
		for _, key := range []string{hostOwnerKey("api"), hostKey("api"), confKey("api", ref)} {
			v, err := client.Get(t.Context(), key).Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				t.Fatal(err)
			}
			got[key] = v
		}
		return got
	}
	writes := map[string]func(ctx context.Context, store *redisStore) error{
		"ClaimHost": func(ctx context.Context, store *redisStore) error {
			return store.ClaimHost(ctx, host(2), owner, "successor", labNow)
		},
		"PutHost": func(ctx context.Context, store *redisStore) error { return store.PutHost(ctx, host(2), owner, labNow) },
		"PutConfirmation set": func(ctx context.Context, store *redisStore) error {
			return store.PutConfirmation(ctx, "api", owner, ref, conf(2), labNow.Add(time.Minute), labNow)
		},
		"PutConfirmation clear": func(ctx context.Context, store *redisStore) error {
			return store.PutConfirmation(ctx, "api", owner, ref, nil, time.Time{}, labNow)
		},
		"DeleteHost": func(ctx context.Context, store *redisStore) error { return store.DeleteHost(ctx, "api", owner) },
	}
	for _, lease := range []struct{ name, value string }{{"lease unset", ""}, {"lease held by another process", "other-replica:id"}} {
		for name, write := range writes {
			t.Run(lease.name+"/"+name, func(t *testing.T) {
				client, store := fixture(t, lease.value)
				before := raw(t, client)
				if err := write(t.Context(), store); !errors.Is(err, errNotLeaseHolder) {
					t.Fatalf("%s error = %v, want errNotLeaseHolder", name, err)
				}
				if after := raw(t, client); !maps.Equal(after, before) {
					t.Fatalf("%s refused but changed the keys: %q, want %q", name, after, before)
				}
			})
		}
	}
	for name, write := range writes {
		t.Run("lease held by this process/"+name, func(t *testing.T) {
			client, store := fixture(t, labFence)
			before := raw(t, client)
			if err := write(t.Context(), store); err != nil {
				t.Fatalf("%s under the lease: %v", name, err)
			}
			if after := raw(t, client); maps.Equal(after, before) {
				t.Fatalf("%s under the lease left the keys as they were: %q", name, after)
			}
		})
	}
	t.Run("a predecessor's host withdrawal leaves the successor's entries", func(t *testing.T) {
		client, successor := miniredisStore(t)
		predecessor := newRedisStore(client, labLabels, "predecessor:id")
		seedLease(t, client, labFence)
		if err := successor.ClaimHost(t.Context(), host(2), "", owner, labNow); err != nil {
			t.Fatal(err)
		}
		if err := successor.PutConfirmation(t.Context(), "api", owner, ref, conf(2), labNow.Add(time.Minute), labNow); err != nil {
			t.Fatal(err)
		}
		if err := predecessor.DeleteHost(t.Context(), "api", owner); !errors.Is(err, errNotLeaseHolder) {
			t.Fatalf("predecessor DeleteHost = %v, want errNotLeaseHolder", err)
		}
		hosts, err := successor.Hosts(t.Context(), labNow)
		if err != nil || len(hosts) != 1 || hosts[0].DiscoKey != host(2).DiscoKey {
			t.Fatalf("hosts after the predecessor's withdrawal = %+v, %v; want the successor's", hosts, err)
		}
		confs, err := successor.Confirmations(t.Context(), ref, labNow)
		if err != nil || confs["api"] != *conf(2) {
			t.Fatalf("confirmations after the predecessor's withdrawal = %+v, %v; want the successor's", confs, err)
		}
	})
}

// beforeCommandHook runs on every command before the command is sent.
type beforeCommandHook func(redis.Cmder)

func (beforeCommandHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h beforeCommandHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h(cmd)
		return next(ctx, cmd)
	}
}
func (beforeCommandHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// hostRig is a store under the lease on its own miniredis, with Redis time set
// to labNow, and a second store on another client that acts between two of the
// first one's commands.
type hostRig struct {
	mr            *miniredis.Miniredis
	client        *redis.Client
	store, others *redisStore
}

func newHostRig(t *testing.T) hostRig {
	t.Helper()
	mr := miniredis.RunT(t)
	mr.SetTime(labNow)
	connect := func() *redis.Client {
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	client := connect()
	seedLease(t, client, labFence)
	return hostRig{mr: mr, client: client, store: newRedisStore(client, labLabels, labFence), others: newRedisStore(connect(), labLabels, labFence)}
}

// before runs do once, ahead of the nth command that match accepts on the
// rig's first client. ran reports whether it did.
func (r hostRig) before(nth int, match func(redis.Cmder) bool, do func()) (ran func() bool) {
	seen := 0
	r.client.AddHook(beforeCommandHook(func(cmd redis.Cmder) {
		if match(cmd) {
			if seen++; seen == nth {
				do()
			}
		}
	}))
	return func() bool { return seen >= nth }
}

// readsIndex matches a read of host label "api"'s confirmation index.
func readsIndex(cmd redis.Cmder) bool {
	return cmd.Name() == "zrange" && cmd.Args()[1] == confIndexKey("api")
}

func labHost(at time.Time, key byte) server.HostEntry {
	return server.HostEntry{Label: "api", NodeKey: protocol.NodeKey{key}, DiscoKey: protocol.DiscoKey{key},
		Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.8:41641")}, PresenceExpires: at.Add(30 * time.Second)}
}

// TestRedisHostOwnerIsJudgedOnRedisTime: the owner record's deadline is set and
// judged on Redis time, so a caller whose clock is far off neither takes a live
// label nor keeps a lapsed one.
func TestRedisHostOwnerIsJudgedOnRedisTime(t *testing.T) {
	for _, skew := range []time.Duration{2 * time.Hour, -2 * time.Hour} {
		t.Run("caller off by "+skew.String(), func(t *testing.T) {
			rig, ctx := newHostRig(t), t.Context()
			owner, other := server.NewHostOwner(), server.NewHostOwner()
			at := labNow.Add(skew)
			if err := rig.store.ClaimHost(ctx, labHost(at, 8), "", owner, at); err != nil {
				t.Fatalf("claim: %v", err)
			}
			if got, err := rig.store.HostOwner(ctx, "api", at); err != nil || got != owner {
				t.Fatalf("HostOwner = %q, %v; want the claim's owner", got, err)
			}
			if err := rig.store.PutHost(ctx, labHost(at, 8), other, at); !errors.Is(err, server.ErrStaleHost) {
				t.Fatalf("another owner's PutHost = %v, want ErrStaleHost", err)
			}
			if err := rig.store.ClaimHost(ctx, labHost(at, 8), "", other, at); !errors.Is(err, server.ErrStaleHost) {
				t.Fatalf("a claim from no owner = %v, want ErrStaleHost", err)
			}
			// Redis time reaches the deadline while the key still stands, so only the
			// scripts' own judgment can call the record absent.
			lapsed := labNow.Add(30*time.Second + server.HostOwnerRetention)
			rig.mr.SetTime(lapsed)
			at = lapsed.Add(skew)
			if got, err := rig.store.HostOwner(ctx, "api", at); err != nil || got != "" {
				t.Fatalf("HostOwner of a lapsed record = %q, %v; want none", got, err)
			}
			if err := rig.store.PutHost(ctx, labHost(at, 8), owner, at); !errors.Is(err, server.ErrHostUnclaimed) {
				t.Fatalf("PutHost on a lapsed record = %v, want ErrHostUnclaimed", err)
			}
		})
	}
}

// TestRedisClaimRunsAgainWhenTheKeyChangesHands: a device enrolls the host's key
// after the claim has read its holders. The claim reads again and lists the
// host; it does not take its own unwritten claim for a written one.
func TestRedisClaimRunsAgainWhenTheKeyChangesHands(t *testing.T) {
	rig, ctx := newHostRig(t), t.Context()
	d := labDevice("1", "tv", 8)
	ran := rig.before(1, func(cmd redis.Cmder) bool { return cmd.Name() == "mget" }, func() {
		if _, err := rig.others.PutDeviceReplacing(ctx, d, nil, 32, labNow); err != nil {
			t.Fatalf("enroll the key: %v", err)
		}
	})
	if err := rig.store.ClaimHost(ctx, labHost(labNow, 8), "", server.NewHostOwner(), labNow); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !ran() {
		t.Fatal("the key never changed hands")
	}
	if hosts, err := rig.store.Hosts(ctx, labNow); err != nil || len(hosts) != 1 {
		t.Fatalf("Hosts = %+v, %v; want the claimed host", hosts, err)
	}
	if _, err := rig.store.Device(ctx, d.Ref, labNow); !errors.Is(err, server.ErrNotFound) {
		t.Fatalf("the device under the host's key: %v, want ErrNotFound", err)
	}
}

// TestRedisDeleteHostCleanup: DeleteHost empties the label's confirmation index
// whatever its members are, readers see none of them meanwhile, and the cleanup
// stops when another host claims the label.
func TestRedisDeleteHostCleanup(t *testing.T) {
	ref := server.DeviceRef{Account: "1", Device: "tv"}
	conf := func(disco byte) *protocol.Confirmation {
		return &protocol.Confirmation{Peer: protocol.NodeKey{1}, DiscoKey: protocol.DiscoKey{disco}, Endpoint: netip.MustParseAddrPort("192.0.2.1:1234")}
	}
	confirm := func(t *testing.T, store *redisStore, owner server.HostOwner, ref server.DeviceRef, disco byte) {
		t.Helper()
		if err := store.PutConfirmation(t.Context(), "api", owner, ref, conf(disco), labNow.Add(time.Minute), labNow); err != nil {
			t.Fatalf("PutConfirmation: %v", err)
		}
	}
	// claimed is a rig whose label has an owner and one confirmation.
	claimed := func(t *testing.T) (hostRig, server.HostOwner) {
		t.Helper()
		rig, owner := newHostRig(t), server.NewHostOwner()
		if err := rig.store.ClaimHost(t.Context(), labHost(labNow, 8), "", owner, labNow); err != nil {
			t.Fatalf("claim: %v", err)
		}
		confirm(t, rig.store, owner, ref, 1)
		return rig, owner
	}
	emptied := func(t *testing.T, rig hostRig, owner server.HostOwner) {
		t.Helper()
		if err := rig.store.DeleteHost(t.Context(), "api", owner); err != nil {
			t.Fatalf("DeleteHost: %v", err)
		}
		if n, err := rig.client.Exists(t.Context(), confIndexKey("api"), confKey("api", ref)).Result(); err != nil || n != 0 {
			t.Fatalf("after DeleteHost %d of the index and the confirmation remain, %v", n, err)
		}
	}
	t.Run("a confirmation that is gone", func(t *testing.T) {
		rig, owner := claimed(t)
		if err := rig.client.Del(t.Context(), confKey("api", ref)).Err(); err != nil {
			t.Fatal(err)
		}
		emptied(t, rig, owner)
	})
	t.Run("an earlier owner's confirmation", func(t *testing.T) {
		rig, owner := claimed(t)
		next := server.NewHostOwner()
		if err := rig.store.ClaimHost(t.Context(), labHost(labNow, 9), owner, next, labNow); err != nil {
			t.Fatalf("claim over the owner: %v", err)
		}
		emptied(t, rig, next)
	})
	t.Run("readers while the index is emptied", func(t *testing.T) {
		rig, owner := claimed(t)
		ran := rig.before(1, readsIndex, func() {
			if cs, err := rig.others.Confirmations(t.Context(), ref, labNow); err != nil || len(cs) != 0 {
				t.Fatalf("Confirmations during the cleanup = %+v, %v; want none", cs, err)
			}
			if hosts, err := rig.others.Hosts(t.Context(), labNow); err != nil || len(hosts) != 0 {
				t.Fatalf("Hosts during the cleanup = %+v, %v; want none", hosts, err)
			}
		})
		emptied(t, rig, owner)
		if !ran() {
			t.Fatal("no read ran during the cleanup")
		}
	})
	t.Run("a new host claims between two batches", func(t *testing.T) {
		rig, owner := claimed(t)
		ctx := t.Context()
		// One confirmation more than a batch holds, so a second batch follows.
		for i := range confIndexBatch {
			confirm(t, rig.store, owner, server.DeviceRef{Account: "2", Device: server.DeviceID(strconv.Itoa(i))}, 1)
		}
		next, added := server.NewHostOwner(), server.DeviceRef{Account: "3", Device: "tv"}
		ran := rig.before(2, readsIndex, func() {
			released, err := rig.others.HostOwner(ctx, "api", labNow)
			if err != nil {
				t.Fatalf("HostOwner: %v", err)
			}
			if err := rig.others.ClaimHost(ctx, labHost(labNow, 9), released, next, labNow); err != nil {
				t.Fatalf("claim during the cleanup: %v", err)
			}
			confirm(t, rig.others, next, added, 2)
		})
		if err := rig.store.DeleteHost(ctx, "api", owner); err != nil {
			t.Fatalf("DeleteHost: %v", err)
		}
		if !ran() {
			t.Fatal("the cleanup took one batch")
		}
		if cs, err := rig.store.Confirmations(ctx, added, labNow); err != nil || cs["api"] != *conf(2) {
			t.Fatalf("the new host's confirmation = %+v, %v; want it kept", cs, err)
		}
		if err := rig.client.ZScore(ctx, confIndexKey("api"), confKey("api", added)).Err(); err != nil {
			t.Fatalf("the new host's index entry: %v", err)
		}
	})
}
