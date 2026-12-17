package alertmanager

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

func TestBackendSharesConnectionsAcrossTenants(t *testing.T) {
	const stagingID = "22222222-2222-4222-8222-222222222222"
	tenants := map[string]string{testSilenceID: "prod", stagingID: "staging"}
	var connections atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v2/silence/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":[{"name":"tenant","value":%q,"isRegex":false}]}`, id, tenants[id])
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	upstream.Start()
	t.Cleanup(upstream.Close)
	backend, err := NewBackend(api.AlertmanagerConfig{Upstream: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backend.Close)
	var checks []func()
	for _, id := range []string{testSilenceID, stagingID} {
		policy := &api.BackendPolicy{Policies: []api.Policy{{Name: "tenant", Match: "true", Mode: "replace", Matchers: []api.MatcherBinding{{Name: "tenant", Operator: "=", Value: stringPtr(tenants[id])}}}}}
		selected, err := backend.NewProcessor(policy)
		if err != nil {
			t.Fatal(err)
		}
		checks = append(checks, func() {
			headers := processor.Headers{Method: "GET", Path: "/api/v2/silence/" + id}
			_, result := selected.ProcessHeaders(t.Context(), headers, nil)
			if result.Rejection != nil {
				t.Errorf("tenant %s: %+v", tenants[id], result.Rejection)
			}
		})
	}
	for _, check := range checks {
		check()
	}
	if connections.Load() != 1 {
		t.Fatalf("connections across tenant processors = %d, want one shared connection", connections.Load())
	}
	var workers sync.WaitGroup
	for range 10 {
		for _, check := range checks {
			workers.Go(check)
		}
	}
	workers.Wait()
}
