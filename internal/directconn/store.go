package directconn

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/redis/go-redis/v9"
)

// coordinationHostLabel is the label of the API host in the coordination store.
const coordinationHostLabel = "api"

// CoordinationStore is the coordination store plus SwapDevicePolicy, a
// compare-before-write on one device entry: like DeleteDeviceIf, it acts only
// while the live entry still holds exactly the node key and policy the caller
// names, so a request never changes an entry that another request has replaced,
// renewed or audited since. The enrollment audit uses it; see
// Coordination.Enroll.
type CoordinationStore interface {
	server.Store
	// SwapDevicePolicy replaces the policy of ref's live entry with policy when
	// the entry holds nodeKey and expected. It reports whether it wrote; the
	// lease, the indices and the registration stay as they are.
	SwapDevicePolicy(ctx context.Context, ref server.DeviceRef, nodeKey protocol.NodeKey, expected, policy []byte, now time.Time) (bool, error)
}

// NewCoordinationStore returns the coordination store: the Redis adapter when
// client is non-nil, else the module memory store. A memory store is private to
// one process, which is correct only without Redis.
//
// fence is this process's presence ID, the value the engine lease holds while
// this process runs the engine. The Redis adapter writes host entries and
// confirmations only while the lease holds fence; the memory store has no lease
// and ignores it.
func NewCoordinationStore(client *redis.Client, fence string) CoordinationStore {
	if client == nil {
		return newMemoryStore()
	}
	return newRedisStore(client, []string{coordinationHostLabel}, fence)
}

// memoryStore adds SwapDevicePolicy to the module memory store. Its lock covers
// every write that changes an entry's node key or policy, or removes it, so the
// read and write of a SwapDevicePolicy see no such write between them. Other
// operations go to the module store, which is safe for concurrent use.
type memoryStore struct {
	server.Store
	mu sync.Mutex
}

var _ CoordinationStore = (*memoryStore)(nil)

func newMemoryStore() *memoryStore {
	return &memoryStore{Store: server.NewMemoryStore()}
}

func (m *memoryStore) PutDeviceReplacing(ctx context.Context, d server.Device, replacing []byte, maxPerAccount int, now time.Time) (protocol.NodeKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Store.PutDeviceReplacing(ctx, d, replacing, maxPerAccount, now)
}

func (m *memoryStore) DeleteDeviceIf(ctx context.Context, ref server.DeviceRef, nodeKey protocol.NodeKey, policy []byte, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Store.DeleteDeviceIf(ctx, ref, nodeKey, policy, now)
}

// ClaimHost and PutHost take the lock because each can remove the entry that
// holds the host's key.
func (m *memoryStore) ClaimHost(ctx context.Context, h server.HostEntry, prev, owner server.HostOwner, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Store.ClaimHost(ctx, h, prev, owner, now)
}

func (m *memoryStore) PutHost(ctx context.Context, h server.HostEntry, owner server.HostOwner, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Store.PutHost(ctx, h, owner, now)
}

func (m *memoryStore) SwapDevicePolicy(ctx context.Context, ref server.DeviceRef, nodeKey protocol.NodeKey, expected, policy []byte, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.Device(ctx, ref, now)
	if errors.Is(err, server.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if d.NodeKey != nodeKey || !bytes.Equal(d.Policy, expected) {
		return false, nil
	}
	// Writing the entry back with the same node key keeps its registration, and
	// an entry that already exists is never refused by the account cap.
	d.Policy = policy
	if _, err := m.Store.PutDeviceReplacing(ctx, d, nil, maxDirectDevicesPerAccount, now); err != nil {
		return false, err
	}
	return true, nil
}
