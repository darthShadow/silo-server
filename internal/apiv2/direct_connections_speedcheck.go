package apiv2

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/darthShadow/shunpike/engine/speedtest"

	"github.com/Silo-Server/silo-server/internal/bandwidthprobe"
	"github.com/Silo-Server/silo-server/internal/directconn"
	"github.com/Silo-Server/silo-server/internal/netaccess"
)

// directSpeedTestBase is the base URL a client appends ping and down to. Like
// directCoordinationURL, it is appended to the client's saved base URL.
const directSpeedTestBase = Prefix + "/direct-connections/speed-test"

// directSpeedTestHeader is the header shunpike's speed test requires, with the
// value 1, on every request.
const directSpeedTestHeader = "Shunpike-Test"

// directSpeedTestReserve is what one download holds of its account's bandwidth
// budget while it runs: the most shunpike's speed-test handler sends.
const directSpeedTestReserve = 200_000_000

// directSpeedTestDisabledDoc describes when both speed-test routes are off.
const directSpeedTestDisabledDoc = "409 capability_disabled means an administrator turned direct connections or automatic speed tests off."

// directSpeedPrincipalKey carries the ticket's principal to shunpike's handler.
type directSpeedPrincipalKey struct{}

// registerDirectConnectionSpeedCheck serves the download check of shunpike's
// speed test on the regular listener, so an app can judge whether that path
// carries its stream. Both routes share one handler, and so its test slots and
// ping limits. Uploads are not registered.
func registerDirectConnectionSpeedCheck(reg *Registry) {
	test := http.StripPrefix(directSpeedTestBase, speedtest.NewHandler(func(r *http.Request) (string, bool) {
		principal, ok := r.Context().Value(directSpeedPrincipalKey{}).(string)
		return principal, ok
	}))

	ping := humaOp(http.MethodGet, directSpeedTestBase+"/ping", "pingDirectConnectionSpeedTest", "direct-connections",
		"Time a round trip over the regular path, for the speed check. Authenticated by the enrollment ticket.")
	ping.Description = directSpeedTestDisabledDoc
	ping.Parameters = directSpeedTestHeaders()
	ping.Responses = reg.directSpeedTestRefusals()
	ping.Responses["204"] = &huma.Response{Description: "Answered."}
	RegisterRaw(reg, RawOperation{
		Operation: Operation{Operation: ping, Class: ClassPublic, ServiceBacked: true},
		Protocol:  "speed-test",
		Reason:    "The speed test reads its own headers and sets its own deadlines on the connection.",
	}, reg.directSpeedTest(test, nil))

	down := humaOp(http.MethodGet, directSpeedTestBase+"/down", "downloadDirectConnectionSpeedTest", "direct-connections",
		"Download paced bytes to judge whether the regular path carries a bit rate. Authenticated by the enrollment ticket. The bytes sent count against the account's bandwidth probe budget, and each check holds 200,000,000 bytes of it while it runs.")
	down.Description = directSpeedTestDisabledDoc
	down.Parameters = append(directSpeedTestHeaders(), []*huma.Param{
		{Name: "mode", In: playbackParamQuery, Required: true, Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"check"}}, Description: "Only a check is served, and the parameter appears once."},
		{Name: "need", In: playbackParamQuery, Required: true, Schema: &huma.Schema{Type: huma.TypeInteger, Format: playbackIntegerFormat, Minimum: new(float64(100_000)), Maximum: new(float64(10_000_000_000))}, Description: "The bit rate the path must carry, in bits per second."},
	}...)
	down.Responses = reg.directSpeedTestRefusals()
	down.Responses["200"] = &huma.Response{Description: "Paced random bytes. The client ends the request once it has judged the path.", Content: map[string]*huma.MediaType{playbackMediaBinary: {Schema: &huma.Schema{Type: huma.TypeString, Format: playbackBinaryFormat}}}}
	RegisterRaw(reg, RawOperation{
		Operation: Operation{Operation: down, Class: ClassPublic, ServiceBacked: true, Untimed: true},
		Protocol:  "speed-test",
		Reason:    "A throughput check needs an unbuffered, uncompressible byte stream the client can time and abandon mid-transfer.",
	}, reg.directSpeedTest(test, reg.bandwidthLimiter()))
}

// directSpeedTestHeaders are the two headers both speed-test routes require.
func directSpeedTestHeaders() []*huma.Param {
	return []*huma.Param{
		{Name: directconn.SignalingTicketHeader, In: paramInHeader, Required: true, Schema: &huma.Schema{Type: huma.TypeString}, Description: "The enrollment ticket; a missing or invalid one is 401. Never log it."},
		{Name: directSpeedTestHeader, In: paramInHeader, Required: true, Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"1"}}, Description: "Marks the request as a speed test."},
	}
}

func (reg *Registry) automaticSpeedTestsOff() bool {
	return reg.deps.AutomaticSpeedTestsOff != nil && reg.deps.AutomaticSpeedTestsOff()
}

// directSpeedTestRefusals documents what both speed-test routes refuse with.
// The ticket gate, automatic speed tests being off and a draining server answer
// Problem Details; every other refusal is plain text, and a 500 can be either.
func (reg *Registry) directSpeedTestRefusals() map[string]*huma.Response {
	problem := &huma.MediaType{Schema: reg.api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[Problem](), true, "")}
	plain := &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString}}
	refusal := func(content map[string]*huma.MediaType) *huma.Response {
		return &huma.Response{Description: "Refused.", Content: content}
	}
	responses := map[string]*huma.Response{"500": refusal(map[string]*huma.MediaType{problemContentType: problem, eventsPlainMedia: plain})}
	for _, status := range []string{"401", "408", "409", "503"} {
		responses[status] = refusal(map[string]*huma.MediaType{problemContentType: problem})
	}
	for _, status := range []string{"400", "403", "404", "429", "505"} {
		responses[status] = refusal(map[string]*huma.MediaType{eventsPlainMedia: plain})
	}
	responses["429"].Headers = map[string]*huma.Param{"Retry-After": {Description: "Seconds to wait.", Schema: &huma.Schema{Type: huma.TypeInteger}}}
	return responses
}

// directSpeedTest refuses, in this order, a Direct-port request, a protocol
// other than HTTP/1.1, a missing test header, what the ticket gate refuses, any
// request while automatic speed tests are off, a draining server and, on a
// download (budget set), any mode but one check and an account over its budget.
// Only then does test run. A download is charged the bytes it sent.
func (reg *Registry) directSpeedTest(test http.Handler, budget *bandwidthprobe.Limiter) http.Handler {
	refuse := func(w http.ResponseWriter, status int) { http.Error(w, http.StatusText(status), status) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if netaccess.PathFromContext(r.Context()).Direct != nil {
			refuse(w, http.StatusNotFound)
			return
		}
		if r.ProtoMajor != 1 || r.ProtoMinor != 1 {
			refuse(w, http.StatusHTTPVersionNotSupported)
			return
		}
		if v := r.Header.Values(directSpeedTestHeader); len(v) != 1 || v[0] != "1" {
			refuse(w, http.StatusForbidden)
			return
		}
		// No replica availability check: any replica that shares the store can
		// serve a check on the regular path.
		principal, _, value, p := reg.directTicketGate(r.Context(), r.Header.Get(directconn.SignalingTicketHeader))
		if p != nil {
			writeProblem(w, r, p)
			return
		}
		// An app that read the capability earlier still holds the address. The
		// ticket gate is shared with signaling, which this setting leaves on.
		if reg.automaticSpeedTestsOff() {
			writeProblem(w, r, NewProblem(TypeCapabilityDisabled, "Automatic speed tests are turned off by an administrator."))
			return
		}
		if value.Host.Draining {
			writeProblem(w, r, NewProblem(TypeDependencyUnavailable, "This server is shutting down.").WithRetryAfter(directRetryAfterSeconds))
			return
		}
		account := string(principal.Ref.Account)
		r = r.WithContext(context.WithValue(r.Context(), directSpeedPrincipalKey{}, account+":"+string(principal.Ref.Device)))
		if budget == nil {
			test.ServeHTTP(w, r)
			return
		}
		if query, err := url.ParseQuery(r.URL.RawQuery); err != nil || len(query["mode"]) != 1 || query.Get("mode") != "check" {
			refuse(w, http.StatusBadRequest)
			return
		}
		userID, err := strconv.Atoi(account)
		if err != nil {
			writeProblem(w, r, NewProblem(TypeInternalError, "An unexpected error occurred."))
			return
		}
		admitted, window, wait := budget.Acquire(userID, directSpeedTestReserve, "", time.Now())
		if !admitted {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait.Round(time.Second)/time.Second))))
			refuse(w, http.StatusTooManyRequests)
			return
		}
		counted := &directSpeedTestWriter{ResponseWriter: w, sent: countingWriter{w: w}}
		defer func() {
			budget.Release(userID, directSpeedTestReserve-counted.sent.n, "", window, time.Now())
		}()
		test.ServeHTTP(counted, r)
	})
}

// directSpeedTestWriter counts the body bytes of a download.
type directSpeedTestWriter struct {
	http.ResponseWriter
	sent countingWriter
}

func (w *directSpeedTestWriter) Write(p []byte) (int, error) { return w.sent.Write(p) }

// Unwrap lets the speed test flush and set its deadlines.
func (w *directSpeedTestWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
