package directconn

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darthShadow/shunpike/engine"
)

// outsideWindow is how long one outside sample keeps the reachability row on.
const outsideWindow = 7 * 24 * time.Hour

const reasonNoOutsidePeer = "no_outside_peer"

// carrierGradeNAT is the shared address space of RFC 6598.
var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

// outsideRecord is the passive evidence of one engine instance that an enrolled
// device outside this server's networks reached the server directly. The engine
// events worker writes it; the status read overlays it on the reachability row.
// It holds no device address. A new engine starts a new record, so a restart
// starts at "not measured".
type outsideRecord struct {
	// fence is the engine's grant fence, nil without Redis. A closed fence means
	// another process may hold the engine lease, so the record is not shown.
	fence *grantFence

	mu sync.Mutex
	// stun are the STUN endpoints of the last sample.
	stun []netip.AddrPort
	// report is the engine's STUN report of the last sample.
	report engine.STUNReport
	// at is the latest outside last-pong time. It never decreases.
	at time.Time
	// endpoints is the last list the engine reported, and haveEndpoints is set
	// once one has been stored.
	endpoints     []engine.Endpoint
	haveEndpoints bool
}

// setSTUN stores what the engine's last netcheck says about its own socket.
func (r *outsideRecord) setSTUN(e engineHandle) {
	stun, report := e.STUNEndpoints(), e.STUNReport()
	r.mu.Lock()
	r.stun, r.report = stun, report
	r.mu.Unlock()
}

// setEndpoints stores the engine's registered endpoint list. A failed read keeps
// the previous list.
func (r *outsideRecord) setEndpoints(e engineHandle) {
	endpoints, err := e.Endpoints()
	if err != nil {
		return
	}
	r.mu.Lock()
	r.endpoints, r.haveEndpoints = endpoints, true
	r.mu.Unlock()
}

// raise moves at forward to t.
func (r *outsideRecord) raise(t time.Time) {
	r.mu.Lock()
	if t.After(r.at) {
		r.at = t
	}
	r.mu.Unlock()
}

// readEndpoints returns the stored endpoint list and whether one has been stored.
func (r *outsideRecord) readEndpoints() ([]engine.Endpoint, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.endpoints, r.haveEndpoints
}

func (r *outsideRecord) read() (stun []netip.AddrPort, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stun, r.at
}

// sample records one wake of the engine events worker. The STUN endpoints are
// stored first, so the row detail shows them without coordination. Live
// confirmations are classified only when one is live, and the interface list is
// read only then.
func (r *outsideRecord) sample(e engineHandle, withConfirmations bool) {
	r.setSTUN(e)
	if !withConfirmations {
		return
	}
	live := e.LiveConfirmations()
	if len(live) == 0 {
		return
	}
	prefixes, err := interfacePrefixes()
	stun, _ := r.read()
	if at := latestOutside(live, prefixes, err, stun); !at.IsZero() {
		r.raise(at)
	}
}

// latestOutside returns the largest last-pong time among the confirmations that
// count as outside, or the zero time when none does. A device counts when its
// address, after unmapping, is global unicast and none of private, carrier-grade
// NAT, unique-local, link-local or loopback; lies in none of the interface
// prefixes; and does not equal the address of any STUN endpoint, which is this
// server's own public address, so a device behind the server's own NAT does not
// count. With no STUN endpoint, or when the interface read failed, nothing
// counts: without them the test cannot tell outside from inside. The test is the
// same for both families, and it compares against the STUN addresses of both: a
// pass that measured only one family still counts the other family's devices.
func latestOutside(live []engine.LiveConfirmation, prefixes []netip.Prefix, prefixErr error, stun []netip.AddrPort) time.Time {
	if prefixErr != nil || len(stun) == 0 {
		return time.Time{}
	}
	var latest time.Time
	for _, c := range live {
		addr := c.Endpoint.Addr().Unmap()
		if !addr.IsGlobalUnicast() || addr.IsPrivate() || carrierGradeNAT.Contains(addr) {
			continue
		}
		if inAnyPrefix(addr, prefixes) || equalsSTUN(addr, stun) {
			continue
		}
		if c.LastPong.After(latest) {
			latest = c.LastPong
		}
	}
	return latest
}

func inAnyPrefix(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func equalsSTUN(addr netip.Addr, stun []netip.AddrPort) bool {
	for _, s := range stun {
		if s.Addr().Unmap() == addr {
			return true
		}
	}
	return false
}

// interfacePrefixes lists the address prefixes of this host's interfaces.
func interfacePrefixes() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err //nolint:wrapcheck // The caller only branches on the error.
	}
	prefixes := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipNet.IP)
		if !ok {
			continue
		}
		ones, bits := ipNet.Mask.Size()
		if addr.Is4In6() {
			addr = addr.Unmap()
			if bits == 128 {
				ones -= 96
			}
		}
		if p := netip.PrefixFrom(addr, ones); p.IsValid() {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes, nil
}

// overlayNATMapping rewrites the nat_mapping row from what this process's
// engine observed for its own socket. The self-check's probe opens a socket on
// a port of its own, and a router that keeps the engine's port (a static-port
// rule) can still map that other port differently for each STUN server, so the
// probe alone can report a mapping that varies while the port devices use does
// not. Only a verdict the probe reached is replaced: one STUN reply can't show
// whether a mapping varies, and a failed probe stays visible.
//
//	probe row neither on nor mapping_varies   the probe's row stays
//	no report, or the fence closed            the probe's row stays
//	report says the mapping varies            degraded/mapping_varies
//	more than one IPv6 endpoint               degraded/mapping_varies
//	report says it does not vary              on
//	report has no verdict                     the probe's row stays
//
// The report's verdict covers IPv4 only, so IPv6 is judged by the endpoints it
// lists. The verdict is unknown before the first netcheck finishes and when
// fewer than two STUN servers answered, and an unknown one never clears what the
// probe found. The detail lists the report's endpoints.
func (s *Service) overlayNATMapping(features []Feature) {
	i := slices.IndexFunc(features, func(f Feature) bool { return f.Feature == featureNATMapping })
	if i < 0 {
		return
	}
	f := &features[i]
	if f.State != stateOn && f.Reason != reasonMappingVaries {
		return
	}
	report := s.engineSTUNReport()
	v6 := 0
	endpoints := make([]string, len(report.Endpoints))
	for j, e := range report.Endpoints {
		if !e.Addr().Unmap().Is4() {
			v6++
		}
		endpoints[j] = e.String()
	}
	varies := report.MappingVariesByDest == engine.TriYes || v6 > 1
	if !varies && report.MappingVariesByDest != engine.TriNo {
		return
	}
	f.State, f.Reason, f.Detail = stateOn, "", strings.Join(endpoints, ",")
	if varies {
		f.State, f.Reason = stateDegraded, reasonMappingVaries
	}
}

// engineSTUNReport returns the STUN report of this process's engine record. It
// returns the zero report when there is no record or its fence is closed.
func (s *Service) engineSTUNReport() engine.STUNReport {
	l := s.lifecycle
	l.mu.Lock()
	rec := l.outside
	l.mu.Unlock()
	if rec == nil || !rec.fence.open() {
		return engine.STUNReport{}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.report
}

// overlayReachability rewrites the reachability row from this process's
// engine record, at read time:
//
//	no record, or its fence closed   unknown/not_measured, no detail
//	record, no outside sample        unknown/not_measured, STUN endpoints
//	sample within 7 days             on, STUN endpoints, observed at the sample
//	sample older than 7 days         unknown/no_outside_peer, STUN endpoints, observed at the sample
//
// The row is an estimate. It never names the server address a device used.
func (s *Service) overlayReachability(features []Feature, now time.Time) {
	l := s.lifecycle
	l.mu.Lock()
	rec := l.outside
	l.mu.Unlock()
	for i := range features {
		if features[i].Feature != featureReachability {
			continue
		}
		f := &features[i]
		f.State, f.Reason, f.Detail, f.ObservedAt = stateUnknown, reasonNotMeasured, "", time.Time{}
		if rec == nil || !rec.fence.open() {
			continue
		}
		stun, at := rec.read()
		endpoints := make([]string, len(stun))
		for j, e := range stun {
			endpoints[j] = e.String()
		}
		f.Detail = strings.Join(endpoints, ",")
		switch {
		case at.IsZero():
		case now.Sub(at) <= outsideWindow:
			f.State, f.Reason, f.ObservedAt = stateOn, "", at
		default:
			f.Reason, f.ObservedAt = reasonNoOutsidePeer, at
		}
	}
}
