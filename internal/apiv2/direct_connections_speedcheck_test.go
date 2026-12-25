package apiv2

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/darthShadow/shunpike/coordination/server"

	"github.com/Silo-Server/silo-server/internal/bandwidthprobe"
	"github.com/Silo-Server/silo-server/internal/directconn"
	"github.com/Silo-Server/silo-server/internal/netaccess"
)

// directSpeedCoordination is the real coordination service, with a store outage
// or a draining server added.
type directSpeedCoordination struct {
	DirectCoordinationService
	authorizeErr error
	draining     bool
}

func (c *directSpeedCoordination) Authorize(ctx context.Context, ticket string) (server.Principal, server.Device, error) {
	if c.authorizeErr != nil {
		return server.Principal{}, server.Device{}, c.authorizeErr
	}
	return c.DirectCoordinationService.Authorize(ctx, ticket)
}

func (c *directSpeedCoordination) Capability(ctx context.Context) (directconn.Capability, error) {
	value, err := c.DirectCoordinationService.Capability(ctx)
	value.Host.Draining = value.Host.Draining || c.draining
	return value, err
}

// TestDirectConnectionSpeedCheck: the speed check serves only an HTTP/1.1 ping
// or download check with a live enrollment ticket on the regular listener. A
// download draws on the manual probe's budget and is charged what it sent.
// While automatic speed tests are off it is neither offered nor served, and
// signaling stays on.
func TestDirectConnectionSpeedCheck(t *testing.T) {
	const (
		directPort = "X-Test-Direct-Port"
		ping       = "/ping"
		check      = "/down?mode=check&need=10000000"
	)
	e := newDirectTestEnv(t)
	coord := &directSpeedCoordination{DirectCoordinationService: e.coord}
	e.deps.DirectCoordination = coord
	var budget *bandwidthprobe.Limiter
	e.deps.testRegister = func(reg *Registry) { budget = reg.bandwidthLimiter() }
	e.deps.probeSchemas = true
	h := NewHandler(e.deps)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(directPort) != "" {
			r = r.WithContext(netaccess.WithPath(r.Context(), netaccess.Path{Direct: &netaccess.DirectPath{}}))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	headers := func(ticket string) map[string]string {
		return map[string]string{directconn.SignalingTicketHeader: ticket, directSpeedTestHeader: "1"}
	}
	send := func(t *testing.T, method, path string, header map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+directSpeedTestBase+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range header {
			req.Header.Set(name, value)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	ticket := e.mustEnroll(h, directLoginToken, "tv", directTestKey(1)).Ticket
	ok := headers(ticket)
	bad := headers("not-a-ticket")

	for _, tc := range []struct {
		name, method, path string
		headers            map[string]string
		arrange            func()
		want               int
		retryAfter         string
	}{
		{name: "ping", path: ping, headers: ok, want: http.StatusNoContent},
		{name: "no ticket", path: ping, headers: map[string]string{directSpeedTestHeader: "1"}, want: http.StatusUnauthorized},
		{name: "bad ticket", path: check, headers: bad, want: http.StatusUnauthorized},
		// The header and the Direct port are refused before the ticket is read.
		{name: "no test header", path: check, headers: map[string]string{directconn.SignalingTicketHeader: "not-a-ticket"}, want: http.StatusForbidden},
		{name: "wrong test header", path: ping, headers: with(ok, directSpeedTestHeader, "2"), want: http.StatusForbidden},
		{name: "Direct port ping", path: ping, headers: with(bad, directPort, "1"), want: http.StatusNotFound},
		{name: "Direct port download", path: check, headers: with(ok, directPort, "1"), want: http.StatusNotFound},
		{name: "full test", path: "/down?mode=full", headers: ok, want: http.StatusBadRequest},
		{name: "two modes", path: check + "&mode=check", headers: ok, want: http.StatusBadRequest},
		{name: "no mode", path: "/down?need=10000000", headers: ok, want: http.StatusBadRequest},
		{name: "upload", method: http.MethodPut, path: "/up?mode=check&need=10000000&rtt_ms=1", headers: ok, want: http.StatusNotFound},
		{name: "disabled", path: check, headers: ok, arrange: func() { e.host.host.Enabled = false }, want: http.StatusConflict},
		{name: "settings unread", path: check, headers: ok, arrange: func() { e.host.err = directconn.ErrSettingsNotRead }, want: http.StatusServiceUnavailable, retryAfter: "5"},
		{name: "store outage", path: check, headers: ok, arrange: func() { coord.authorizeErr = server.ErrUnavailable }, want: http.StatusServiceUnavailable, retryAfter: "5"},
		{name: "draining", path: check, headers: ok, arrange: func() { coord.draining = true }, want: http.StatusServiceUnavailable, retryAfter: "5"},
		{name: "draining, bad ticket", path: ping, headers: bad, arrange: func() { coord.draining = true }, want: http.StatusUnauthorized},
		{name: "automatic tests off, ping", path: ping, headers: ok, arrange: func() { e.speedTestsOff = true }, want: http.StatusConflict},
		{name: "automatic tests off, download", path: check, headers: ok, arrange: func() { e.speedTestsOff = true }, want: http.StatusConflict},
		{name: "automatic tests off, bad ticket", path: check, headers: bad, arrange: func() { e.speedTestsOff = true }, want: http.StatusUnauthorized},
	} {
		e.host.host.Enabled, e.host.err, coord.authorizeErr, coord.draining, e.speedTestsOff = true, nil, nil, false, false
		if tc.arrange != nil {
			tc.arrange()
		}
		method := tc.method
		if method == "" {
			method = http.MethodGet
		}
		resp := send(t, method, tc.path, tc.headers)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want || resp.Header.Get("Retry-After") != tc.retryAfter {
			t.Errorf("%s: status %d, Retry-After %q; want %d, %q", tc.name, resp.StatusCode, resp.Header.Get("Retry-After"), tc.want, tc.retryAfter)
		}
	}
	e.host.host.Enabled, e.host.err, coord.authorizeErr, coord.draining, e.speedTestsOff = true, nil, nil, false, false

	// The capability document offers the check only while automatic tests are on.
	offered := func() string {
		t.Helper()
		rec := do(t, h, http.MethodGet, Prefix+"/capabilities/direct-connections", "", directViewer(directLoginToken))
		var body directCapabilityBody
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("capability = %d: %s", rec.Code, rec.Body.String())
		}
		return body.SpeedTestURL
	}
	if got := offered(); got != directSpeedTestBase {
		t.Errorf("speed_test_url = %q, want %q", got, directSpeedTestBase)
	}
	e.speedTestsOff = true
	if got := offered(); got != "" {
		t.Errorf("speed_test_url with automatic tests off = %q, want none", got)
	}
	requireProblem(t, do(t, h, http.MethodGet, directSpeedTestBase+ping, "", ok), TypeCapabilityDisabled)
	if rec := directGetNetmap(t, h, ticket, ""); rec.Code != http.StatusOK {
		t.Errorf("netmap with automatic tests off = %d: %s", rec.Code, rec.Body.String())
	}
	e.speedTestsOff = false

	// Another protocol is refused before the ticket is read.
	req := httptest.NewRequest(http.MethodGet, directSpeedTestBase+ping, nil)
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
	req.Header.Set(directSpeedTestHeader, "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusHTTPVersionNotSupported {
		t.Errorf("HTTP/2: status %d, want 505", rec.Code)
	}

	without := newDirectTestEnv(t)
	without.deps.DirectCoordination = nil
	if rec := do(t, without.handler(), http.MethodGet, directSpeedTestBase+ping, "", ok); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no direct connections service: status %d, want 503", rec.Code)
	}

	// admits reports whether the account's window has room for size bytes, and
	// keeps them charged when asked to.
	admits := func(account, size int, keep bool) bool {
		admitted, window, _ := budget.Acquire(account, size, "", time.Now())
		if admitted {
			unsent := size
			if keep {
				unsent = 0
			}
			budget.Release(account, unsent, "", window, time.Now())
		}
		return admitted
	}
	if !admits(1, 2_000_000_000, false) {
		t.Fatal("a refused request charged the account")
	}

	// A download the client drops is charged what it sent, not its reservation.
	other := e.mustEnroll(h, directLoginOtherToken, "other", directTestKey(2)).Ticket
	resp := send(t, http.MethodGet, check, headers(other))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download = %d", resp.StatusCode)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	directWait(t, "the unsent bytes to be refunded", 10*time.Second, func() bool { return admits(3, 1_800_000_001, false) })
	if admits(3, 2_000_000_000, false) {
		t.Error("the bytes a download sent were not charged")
	}

	// The manual probe draws on the same budget.
	if !admits(1, 1_800_000_000, true) {
		t.Fatal("charge the account")
	}
	if rec := do(t, h, http.MethodGet, Prefix+"/playback/bandwidth-probe?size=1000000", "", bearer(directLoginToken)); rec.Code != http.StatusOK {
		t.Fatalf("manual probe = %d: %s", rec.Code, rec.Body.String())
	}
	resp = send(t, http.MethodGet, check, ok)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("over budget: status %d, Retry-After %q; want 429 with a wait", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	resp = send(t, http.MethodGet, ping, ok)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("ping over budget: status %d, want 204", resp.StatusCode)
	}

	if err := e.coord.Withdraw(t.Context(), 1, "tv"); err != nil {
		t.Fatal(err)
	}
	resp = send(t, http.MethodGet, ping, ok)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("withdrawn ticket: status %d, want 401", resp.StatusCode)
	}
}
