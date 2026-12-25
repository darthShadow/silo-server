package directconn

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/darthShadow/shunpike/coordination/protocol"
	"github.com/darthShadow/shunpike/coordination/server"
	"github.com/redis/go-redis/v9"
)

// ownerRecordLua defines ownerRecord, which returns the owner that the owner
// record at key names and the record's deadline, or an empty owner and 0 when
// there is no record or Redis time has reached its deadline. It follows
// redisNowLua.
const ownerRecordLua = `
local function ownerRecord(key)
  local raw = redis.call('GET', key)
  if raw then
    local record = cjson.decode(raw)
    if record.retain_end_ms > now then return record.owner, record.retain_end_ms end
  end
  return '', 0
end
`

// releaseOwnerLua defines releaseOwner, which names released, a value no host
// holds, in the owner record at key and keeps the record's deadline and expiry.
const releaseOwnerLua = `
local function releaseOwner(key, released, retain_end)
  redis.call('SET', key, cjson.encode({owner = released, retain_end_ms = retain_end}), 'KEEPTTL')
end
`

// hostOwnerScript returns the label's live owner, "" when it has none.
// KEYS: owner record.
var hostOwnerScript = redis.NewScript(redisNowLua + ownerRecordLua + `
return (ownerRecord(KEYS[1]))
`)

// putHostScript claims a label for an owner, or writes its owner's host entry,
// while the engine lease holds the fence.
//
// A claim by the owner the label already has writes nothing and succeeds, and
// one whose previous owner is not the live one ("" for none) is stale. A later
// write needs the live owner: without one the label is unclaimed. Either sets
// the owner record's deadline lifetime_ms after Redis time, and a later write
// never shortens it. An entry that has expired (ttl_ms of 0 or less) removes
// the label's host entry. A live one is stored and removes whatever else holds
// its node key: the enrollment that owns the key, with its indices, registration
// and confirmations, and every other label's host entry. A label whose live
// owner wrote that entry also loses its confirmations and its owner.
//
// The script writes nothing and returns RETRY when the key's enrollment is not
// the one the caller read, or a released label's index lists a confirmation key
// that KEYS does not.
// KEYS: lease, the label's owner record and host key, and for a live entry: nk;
// an owner record, host key and confidx key per other label; when the key has an
// enrollment, its acct, then its dev, reg and one confirmation key per label;
// then the confirmation keys that the released labels' indexes list.
// ARGV: fence, "claim" or "put", owner, previous owner, value, ttl_ms,
// lifetime_ms, node_key, enrollment ("" for none), did, the number of other
// labels, the number of the enrollment's keys after acct, then one released
// owner per other label.
var putHostScript = redis.NewScript(redisNowLua + ownerRecordLua + releaseOwnerLua + `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 'FENCED' end
local claim = ARGV[2] == 'claim'
local current, stored_end = ownerRecord(KEYS[2])
if claim then
  if current == ARGV[3] then return 'OK' end
  if current ~= ARGV[4] then return 'STALE' end
else
  if current == '' then return 'UNCLAIMED' end
  if current ~= ARGV[3] then return 'STALE' end
end
local live = tonumber(ARGV[6]) > 0
local drop, released = {}, {}
local acct, first, members
if live then
  if (redis.call('GET', KEYS[4]) or '') ~= ARGV[9] then return 'RETRY' end
  local others = tonumber(ARGV[11])
  acct = 5 + 3 * others
  first = acct
  if ARGV[9] ~= '' then first = acct + 1 end
  members = first + tonumber(ARGV[12])
  local declared = {}
  for i = members, #KEYS do declared[KEYS[i]] = true end
  for n = 0, others - 1 do
    local i = 5 + 3 * n
    local raw = redis.call('GET', KEYS[i + 1])
    local host = raw and cjson.decode(raw)
    if host and host.node_key == 'nodekey:' .. ARGV[8] then
      local other, other_end = ownerRecord(KEYS[i])
      if other ~= '' and host.owner == other then
        for _, member in ipairs(redis.call('ZRANGE', KEYS[i + 2], 0, -1)) do
          if not declared[member] then return 'RETRY' end
          drop[#drop + 1] = member
        end
        drop[#drop + 1] = KEYS[i + 2]
        released[#released + 1] = {KEYS[i], ARGV[13 + n], other_end}
      end
      drop[#drop + 1] = KEYS[i + 1]
    end
  end
end
local retain_end = now + tonumber(ARGV[7])
if not claim and stored_end > retain_end then retain_end = stored_end end
redis.call('SET', KEYS[2], cjson.encode({owner = ARGV[3], retain_end_ms = retain_end}), 'PX', retain_end - now)
if not live then
  redis.call('DEL', KEYS[3])
  return 'OK'
end
for _, key in ipairs(drop) do
  redis.call('DEL', key)
end
for _, label in ipairs(released) do
  releaseOwner(label[1], label[2], label[3])
end
if ARGV[9] ~= '' then
  redis.call('ZREMRANGEBYSCORE', KEYS[acct], '-inf', now)
  redis.call('ZREM', KEYS[acct], ARGV[10])
  redis.call('DEL', KEYS[4])
  for i = first, members - 1 do
    redis.call('DEL', KEYS[i])
  end
end
redis.call('SET', KEYS[3], ARGV[5], 'PX', ARGV[6])
return 'OK'
`)

// deleteHostScript releases the owner's label and removes its host entry while
// the engine lease holds the fence. It takes no time from the caller, so it
// judges the record Redis still holds and leaves its deadline as it was.
// KEYS: lease, owner record, host. ARGV: fence, owner, released owner.
var deleteHostScript = redis.NewScript(releaseOwnerLua + `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 'FENCED' end
local raw = redis.call('GET', KEYS[2])
local record = raw and cjson.decode(raw)
if not record or record.owner ~= ARGV[2] then return 'STALE' end
releaseOwner(KEYS[2], ARGV[3], record.retain_end_ms)
redis.call('DEL', KEYS[3])
return 'OK'
`)

// putConfirmationScript writes or clears one confirmation and its entry in the
// host's index while the engine lease holds the fence and the label's live owner
// is the caller's. A write extends the owner record's deadline to at least
// lifetime_ms after Redis time.
// KEYS: lease, owner record, confirmation, index. ARGV: fence, owner, value,
// ttl_ms, lifetime_ms; a ttl of 0 or less clears the confirmation.
// The index is a sorted set of the host's confirmation keys scored by their
// expiry, which DeleteHost reads to find them. Every write drops the members
// whose expiry has passed, and the index expires with its longest member, so an
// idle host leaves none. Scores, pruning and the index's lifetime are on Redis
// time, the clock the confirmation key itself expires on, so a caller whose
// clock steps cannot drop a live confirmation from the index.
var putConfirmationScript = redis.NewScript(redisNowLua + ownerRecordLua + `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 'FENCED' end
local current, stored_end = ownerRecord(KEYS[2])
if current == '' then return 'UNCLAIMED' end
if current ~= ARGV[2] then return 'STALE' end
redis.call('ZREMRANGEBYSCORE', KEYS[4], '-inf', now)
if tonumber(ARGV[4]) <= 0 then
  redis.call('DEL', KEYS[3])
  redis.call('ZREM', KEYS[4], KEYS[3])
else
  local retain_end = now + tonumber(ARGV[5])
  if retain_end > stored_end then
    redis.call('SET', KEYS[2], cjson.encode({owner = current, retain_end_ms = retain_end}), 'PX', retain_end - now)
  end
  redis.call('SET', KEYS[3], ARGV[3], 'PX', ARGV[4])
  redis.call('ZADD', KEYS[4], now + tonumber(ARGV[4]), KEYS[3])
end
local last = redis.call('ZRANGE', KEYS[4], -1, -1, 'WITHSCORES')
if #last > 0 then
  redis.call('PEXPIRE', KEYS[4], math.max(1, math.floor(tonumber(last[2]) - now)))
end
return 'OK'
`)

// dropConfirmationsScript deletes one batch of a deleted host's confirmation
// keys and removes them from its index. It works only while the engine lease
// holds the fence and the label's record still names the value that the delete
// released it to, so that no host has claimed the label and its index since.
// KEYS: lease, index, owner record, then the confirmation keys. ARGV: fence,
// released owner.
var dropConfirmationsScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 'STOP' end
local raw = redis.call('GET', KEYS[3])
if not raw or cjson.decode(raw).owner ~= ARGV[2] then return 'STOP' end
for i = 4, #KEYS do
  redis.call('DEL', KEYS[i])
  redis.call('ZREM', KEYS[2], KEYS[i])
end
return 'OK'
`)

// readOwnedScript returns, for each label, the value at its entry key when the
// label's live owner wrote it, and nil otherwise.
// KEYS: an owner record and an entry key per label.
var readOwnedScript = redis.NewScript(redisNowLua + ownerRecordLua + `
local out = {}
for i = 1, #KEYS, 2 do
  local current = ownerRecord(KEYS[i])
  local raw = redis.call('GET', KEYS[i + 1])
  out[#out + 1] = raw and current ~= '' and cjson.decode(raw).owner == current and raw
end
return out
`)

// A stored host and a stored confirmation name the owner that wrote them: readers
// return only what the label's live owner wrote.
type storedHost struct {
	Owner         server.HostOwner  `json:"owner"`
	NodeKey       protocol.NodeKey  `json:"node_key"`
	DiscoKey      protocol.DiscoKey `json:"disco_key"`
	Endpoints     []netip.AddrPort  `json:"endpoints"`
	Origin        string            `json:"origin,omitempty"`
	PresenceEndMS int64             `json:"presence_end_ms"`
}

type storedConfirmation struct {
	Owner        server.HostOwner      `json:"owner"`
	ExpiresMS    int64                 `json:"expires_ms"`
	Confirmation protocol.Confirmation `json:"confirmation"`
}

// errNotLeaseHolder refuses a host or confirmation write because the engine
// lease does not hold the store's fence value: another process runs the engine,
// or none does. Nothing was written. It is not server.ErrUnavailable, because
// Redis answered.
var errNotLeaseHolder = errors.New("this process does not hold the direct engine lease")

// fencedResult maps a fenced script's result.
func fencedResult(op string, res string, err error) error {
	if err != nil {
		return unavailable(op, err)
	}
	switch res {
	case scriptOK:
		return nil
	case scriptFenced:
		return fmt.Errorf("%s: %w", op, errNotLeaseHolder)
	case scriptStale:
		return fmt.Errorf("%s: %w", op, server.ErrStaleHost)
	case scriptUnclaimed:
		return fmt.Errorf("%s: %w", op, server.ErrHostUnclaimed)
	default:
		return malformed(op + " result")
	}
}

// checkWrite refuses a write of an unserved label or with no owner.
func (s *redisStore) checkWrite(op, label string, owner server.HostOwner) error {
	if err := s.checkLabel(label); err != nil {
		return err
	}
	if owner == "" {
		return fmt.Errorf("%s: %w", op, server.ErrStaleHost)
	}
	return nil
}

func (s *redisStore) HostOwner(ctx context.Context, label string, _ time.Time) (server.HostOwner, error) {
	if err := s.checkLabel(label); err != nil {
		return "", err
	}
	owner, err := hostOwnerScript.Run(ctx, s.client, []string{hostOwnerKey(label)}).Text()
	if err != nil {
		return "", unavailable("read host owner", err)
	}
	return server.HostOwner(owner), nil
}

func (s *redisStore) ClaimHost(ctx context.Context, h server.HostEntry, prev, owner server.HostOwner, now time.Time) error {
	return s.writeHost(ctx, "claim host", "claim", h, prev, owner, now)
}

func (s *redisStore) PutHost(ctx context.Context, h server.HostEntry, owner server.HostOwner, now time.Time) error {
	return s.writeHost(ctx, "put host", "put", h, "", owner, now)
}

// writeHost runs putHostScript as mode, "claim" or "put". Both lifetimes are
// durations from now, so the caller's clock error cancels out of the deadlines
// that the script sets on Redis time.
func (s *redisStore) writeHost(ctx context.Context, op, mode string, h server.HostEntry, prev, owner server.HostOwner, now time.Time) error {
	if err := s.checkWrite(op, h.Label, owner); err != nil {
		return err
	}
	ttl := h.PresenceExpires.Sub(now)
	lifetime := max(ttl, 0) + server.HostOwnerRetention
	live := ttl.Milliseconds() > 0
	var value []byte
	if live {
		var err error
		value, err = json.Marshal(storedHost{Owner: owner, NodeKey: h.NodeKey, DiscoKey: h.DiscoKey, Endpoints: h.Endpoints, Origin: h.Origin, PresenceEndMS: h.PresenceExpires.UnixMilli()})
		if err != nil {
			return fmt.Errorf("encode host: %w", err)
		}
	}
	for range storeAttempts {
		// An expired entry takes no key, so it needs no read of the key's holders.
		var holders keyHolders
		if live {
			var err error
			if holders, err = s.readKeyHolders(ctx, h.Label, h.NodeKey); err != nil {
				return err
			}
		}
		keys := append([]string{engineLeaseKey, hostOwnerKey(h.Label), hostKey(h.Label)}, holders.keys...)
		args := []any{s.fence, mode, string(owner), string(prev), string(value), ttl.Milliseconds(), lifetime.Milliseconds(),
			hex.EncodeToString(h.NodeKey[:]), holders.enrollment, holders.did, holders.others, holders.owned}
		for range holders.others {
			args = append(args, string(server.NewHostOwner()))
		}
		res, err := putHostScript.Run(ctx, s.client, keys, args...).Text()
		if err == nil && res == scriptRetry {
			continue
		}
		return fencedResult(op, res, err)
	}
	return unavailable(op, errors.New("the node key's holder kept changing"))
}

// keyHolders is what putHostScript needs to know about who else holds a key.
type keyHolders struct {
	keys            []string
	enrollment, did string
	others, owned   int
}

// readKeyHolders reads who holds k beside host label and lays out the script's
// KEYS from nk on.
func (s *redisStore) readKeyHolders(ctx context.Context, label string, k protocol.NodeKey) (keyHolders, error) {
	holders := keyHolders{keys: []string{nkKey(k)}}
	var others, hosts []string
	for _, other := range s.labels {
		if other != label {
			others = append(others, other)
			hosts = append(hosts, hostKey(other))
			holders.keys = append(holders.keys, hostOwnerKey(other), hostKey(other), confIndexKey(other))
		}
	}
	holders.others = len(others)

	enrollment, err := s.client.Get(ctx, nkKey(k)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return keyHolders{}, unavailable("read node key owner", err)
	}
	if enrollment != "" {
		ref, err := parseOwner(enrollment)
		if err != nil {
			return keyHolders{}, malformed("node key owner")
		}
		owned := append([]string{devKey(ref), regKey(ref)}, s.confKeys(ref)...)
		holders.enrollment, holders.did, holders.owned = enrollment, encodeDeviceID(ref.Device), len(owned)
		holders.keys = append(append(holders.keys, acctKey(ref.Account)), owned...)
	}
	if len(others) == 0 {
		return holders, nil
	}

	values, err := s.client.MGet(ctx, hosts...).Result()
	if err != nil {
		return keyHolders{}, unavailable("read hosts", err)
	}
	for i, v := range values {
		raw, ok := v.(string)
		if !ok {
			continue
		}
		var stored storedHost
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			return keyHolders{}, malformed("host")
		}
		if stored.NodeKey != k {
			continue
		}
		members, err := s.client.ZRange(ctx, confIndexKey(others[i]), 0, -1).Result()
		if err != nil {
			return keyHolders{}, unavailable("read host confirmation index", err)
		}
		holders.keys = append(holders.keys, members...)
	}
	return holders, nil
}

// DeleteHost releases the label and removes its host entry in one step, then
// removes the label's confirmations, one batch of the host's index at a time.
// Readers return none of them from the first step on, so the rest is cleanup:
// it ends early, with no error, when the lease or the label has moved on, and
// what it leaves expires by itself. It reads only the index, so its cost follows
// the host's confirmations, not the size of the keyspace the store shares with
// other applications.
func (s *redisStore) DeleteHost(ctx context.Context, label string, owner server.HostOwner) error {
	if err := s.checkWrite("delete host", label, owner); err != nil {
		return err
	}
	released := string(server.NewHostOwner())
	res, err := deleteHostScript.Run(ctx, s.client, []string{engineLeaseKey, hostOwnerKey(label), hostKey(label)},
		s.fence, string(owner), released).Text()
	if err := fencedResult("delete host", res, err); err != nil {
		return err
	}
	index := confIndexKey(label)
	for {
		members, err := s.client.ZRange(ctx, index, 0, confIndexBatch-1).Result()
		if err != nil {
			return unavailable("read host confirmation index", err)
		}
		if len(members) == 0 {
			return nil
		}
		res, err := dropConfirmationsScript.Run(ctx, s.client, append([]string{engineLeaseKey, index, hostOwnerKey(label)}, members...), s.fence, released).Text()
		if err == nil && res == scriptStop {
			return nil
		}
		if err := fencedResult("delete host confirmations", res, err); err != nil {
			return err
		}
	}
}

// readOwned returns, for each label in order, the value at entry(label) when the
// label's live owner wrote it, and nil otherwise. A cached script takes one
// round trip. On a cache miss the client retries with EVAL.
func (s *redisStore) readOwned(ctx context.Context, op string, entry func(label string) string) ([]any, error) {
	keys := make([]string, 0, 2*len(s.labels))
	for _, label := range s.labels {
		keys = append(keys, hostOwnerKey(label), entry(label))
	}
	values, err := readOwnedScript.Run(ctx, s.client, keys).Slice()
	if err != nil {
		return nil, unavailable(op, err)
	}
	return values, nil
}

func (s *redisStore) Hosts(ctx context.Context, now time.Time) ([]server.HostEntry, error) {
	result := make([]server.HostEntry, 0, len(s.labels))
	if len(s.labels) == 0 {
		return result, nil
	}
	values, err := s.readOwned(ctx, "read hosts", hostKey)
	if err != nil {
		return nil, err
	}
	for i, v := range values {
		raw, ok := v.(string)
		if !ok {
			continue
		}
		var stored storedHost
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			return nil, malformed("host")
		}
		if stored.PresenceEndMS <= now.UnixMilli() {
			continue
		}
		result = append(result, server.HostEntry{
			Label: s.labels[i], NodeKey: stored.NodeKey, DiscoKey: stored.DiscoKey, Endpoints: stored.Endpoints,
			Origin: stored.Origin, PresenceExpires: time.UnixMilli(stored.PresenceEndMS).UTC(),
		})
	}
	return result, nil
}

func (s *redisStore) PutConfirmation(ctx context.Context, hostLabel string, owner server.HostOwner, ref server.DeviceRef, c *protocol.Confirmation, expires, now time.Time) error {
	live := c != nil && expires.Sub(now).Milliseconds() > 0
	op := "delete confirmation"
	if live {
		op = "put confirmation"
	}
	if err := s.checkWrite(op, hostLabel, owner); err != nil {
		return err
	}
	// A cleared or expired confirmation has no value and no lifetime.
	var value []byte
	var ttl, lifetime time.Duration
	if live {
		ttl = expires.Sub(now)
		lifetime = ttl + server.HostOwnerRetention
		var err error
		value, err = json.Marshal(storedConfirmation{Owner: owner, ExpiresMS: expires.UnixMilli(), Confirmation: *c})
		if err != nil {
			return fmt.Errorf("encode confirmation: %w", err)
		}
	}
	res, err := putConfirmationScript.Run(ctx, s.client,
		[]string{engineLeaseKey, hostOwnerKey(hostLabel), confKey(hostLabel, ref), confIndexKey(hostLabel)},
		s.fence, string(owner), string(value), ttl.Milliseconds(), lifetime.Milliseconds()).Text()
	return fencedResult(op, res, err)
}

func (s *redisStore) Confirmations(ctx context.Context, ref server.DeviceRef, now time.Time) (map[string]protocol.Confirmation, error) {
	result := make(map[string]protocol.Confirmation)
	if len(s.labels) == 0 {
		return result, nil
	}
	values, err := s.readOwned(ctx, "read confirmations", func(label string) string { return confKey(label, ref) })
	if err != nil {
		return nil, err
	}
	for i, v := range values {
		raw, ok := v.(string)
		if !ok {
			continue
		}
		var stored storedConfirmation
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			return nil, malformed("confirmation")
		}
		if stored.ExpiresMS > now.UnixMilli() {
			result[s.labels[i]] = stored.Confirmation
		}
	}
	return result, nil
}
