package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/darthShadow/shunpike/coordination/protocol"

	"github.com/Silo-Server/silo-server/internal/clientip"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/directconn"
)

type speedCheckHost struct{}

func (speedCheckHost) CapabilityHost(context.Context) (directconn.CapabilityHost, error) {
	return directconn.CapabilityHost{Enabled: true, Available: true}, nil
}

// The router NewRouter builds reads "Automatic speed tests" from the live
// config, so turning it off stops the direct speed check without a restart. The
// request goes through a real listener because the speed test sets deadlines on
// the connection.
func TestRouterAutomaticSpeedTestsSettingLive(t *testing.T) {
	load := func(automatic string) *config.Config {
		cfg, err := config.LoadFromDB(map[string]string{"playback.bandwidth_probe_automatic": automatic})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	coord, err := directconn.NewCoordination(directconn.CoordinationConfig{
		Store:      directconn.NewCoordinationStore(nil, ""),
		AuthSecret: "synthetic-direct-api-test-secret",
		Host:       speedCheckHost{},
	})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := coord.Enroll(t.Context(), directconn.EnrollRequest{
		UserID: 1, ProfileID: "p", SessionID: "s", DeviceID: "tv",
		NodeKey: protocol.NodeKey{1}, ConnectionPath: "automatic",
	})
	if err != nil {
		t.Fatal(err)
	}
	startup := load("true")
	var live atomic.Pointer[config.Config]
	live.Store(startup)
	srv := httptest.NewServer(NewRouter(Dependencies{
		Config:             startup,
		LiveConfig:         live.Load,
		AppContext:         t.Context(),
		ClientIPResolver:   clientip.NewResolver(nil),
		DirectCoordination: coord,
	}))
	t.Cleanup(srv.Close)

	for _, step := range []struct {
		automatic string
		want      int
	}{{"false", http.StatusConflict}, {"true", http.StatusNoContent}} {
		live.Store(load(step.automatic))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v2/direct-connections/speed-test/ping", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(directconn.SignalingTicketHeader, enrolled.Ticket)
		req.Header.Set("Shunpike-Test", "1")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != step.want {
			t.Errorf("automatic speed tests %s: status %d, want %d", step.automatic, resp.StatusCode, step.want)
		}
	}
}
