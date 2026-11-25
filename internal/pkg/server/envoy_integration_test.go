//go:build integration

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"text/template"
	"time"

	"github.com/mccutchen/go-httpbin/v2/httpbin"

	"obs_ext_proc/internal/pkg/alertmanager"
	"obs_ext_proc/internal/pkg/extproc"
	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

func TestEnvoyAlertmanagerPolicies(t *testing.T) {
	// Envoy supplies tenant_id=prod-west and namespace=payments as metadata.
	file, err := os.Open("testdata/alertmanager.api.yaml")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := api.Decode(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	const ownedID = "11111111-1111-4111-8111-111111111111"
	const foreignID = "22222222-2222-4222-8222-222222222222"
	const missingID = "33333333-3333-4333-8333-333333333333"
	const failedID = "44444444-4444-4444-8444-444444444444"
	var forwarded atomic.Int32
	echo := httpbin.New().Handler()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v2/silence/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/silence/")
			if id == missingID {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if id == failedID {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tenant := "prod-west"
			if id == foreignID {
				tenant = "other"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":[{"name":"tenant","value":%q,"isRegex":false},{"name":"namespace","value":"payments","isRegex":false}]}`, id, tenant)
			return
		}
		forwarded.Add(1)
		echo.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	policy.Alertmanager.Upstream = upstream.URL
	backend, err := alertmanager.NewBackend(policy.Alertmanager)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backend.Close)
	selected, err := backend.NewProcessor(policy.Tenants[0].Alertmanager)
	if err != nil {
		t.Fatal(err)
	}
	_, grpcListener, _, _, _ := startApp(t, extproc.Config{
		Attributes: policy.DataSources.Attributes,
		Processors: map[string][]processor.Processor{policy.Tenants[0].Name: {selected}},
	})
	proxyURL := startEnvoy(t, grpcListener.Addr().String(), upstream.Listener.Addr().String())
	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	tests := []struct {
		name, method, path, body string
		status                   int
	}{
		{name: "list alerts", method: "GET", path: "/api/v2/alerts?filter=tenant%3D%22other%22&active=true"},
		{name: "list alert groups", method: "GET", path: "/api/v2/alerts/groups?filter=tenant%3D%22other%22&active=true"},
		{name: "list silences", method: "GET", path: "/api/v2/silences?filter=tenant%3D%22other%22&active=true"},
		{name: "read owned silence", method: "GET", path: "/api/v2/silence/" + ownedID},
		{name: "read owned silence headers", method: "HEAD", path: "/api/v2/silence/" + ownedID},
		{name: "expire owned silence", method: "DELETE", path: "/api/v2/silence/" + ownedID},
		{name: "read foreign silence", method: "GET", path: "/api/v2/silence/" + foreignID, status: 404},
		{name: "expire foreign silence", method: "DELETE", path: "/api/v2/silence/" + foreignID, status: 404},
		{name: "missing silence", method: "GET", path: "/api/v2/silence/" + missingID, status: 404},
		{name: "failed lookup", method: "GET", path: "/api/v2/silence/" + failedID, status: 502},
		{name: "status passes through", method: "GET", path: "/api/v2/status"},
		{name: "receivers pass through", method: "GET", path: "/api/v2/receivers"},
		{name: "update owned silence", method: "POST", path: "/api/v2/silences", body: `{"id":"` + ownedID + `","matchers":[],"comment":"Scope this silence"}`},
		{name: "update foreign silence", method: "POST", path: "/api/v2/silences", body: `{"id":"` + foreignID + `","matchers":[]}`, status: 404},
		{
			name: "submit alerts", method: "POST", path: "/api/v2/alerts",
			body: `[
  {"labels": {"alertname": "HighErrors", "tenant": "other"}},
  {"labels": {"alertname": "DiskFull"}}
]`,
		},
		{
			name: "write silence", method: "POST", path: "/api/v2/silences",
			body: `{
  "matchers": [{"name": "tenant", "value": ".*", "isRegex": true}],
  "startsAt": "2026-11-19T00:00:00Z",
  "endsAt": "2099-01-01T00:00:00Z",
  "createdBy": "test",
  "comment": "Scope this silence"
}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), test.method, proxyURL+test.path, strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			before := forwarded.Load()
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := test.status
			if wantStatus == 0 {
				wantStatus = http.StatusOK
			}
			if response.StatusCode != wantStatus {
				t.Fatalf("HTTP %d: %s; want %d", response.StatusCode, body, wantStatus)
			}
			if wantStatus != http.StatusOK {
				if forwarded.Load() != before {
					t.Error("rejected request reached the forwarding backend")
				}
				t.Logf("Client: %s %s; processor returned HTTP %d", test.method, test.path, wantStatus)
				return
			}
			if forwarded.Load() != before+1 {
				t.Error("allowed request did not reach the forwarding backend")
			}
			if test.method == "HEAD" {
				if len(body) != 0 {
					t.Error("HEAD response has a body")
				}
				return
			}
			var echoed struct {
				Method string          `json:"method"`
				URL    string          `json:"url"`
				Args   url.Values      `json:"args"`
				JSON   json.RawMessage `json:"json"`
			}
			if err := json.Unmarshal(body, &echoed); err != nil {
				t.Fatal(err)
			}
			formatted, err := json.MarshalIndent(echoed, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("Client: %s %s\nBody: %s\nhttpbin receives:\n%s", test.method, test.path, test.body, formatted)
			upstreamURL, err := url.Parse(echoed.URL)
			if err != nil {
				t.Fatal(err)
			}
			path, _, _ := strings.Cut(test.path, "?")
			if echoed.Method != test.method || upstreamURL.Path != "/anything"+path {
				t.Fatalf("unexpected forwarded method or path: %s %s", echoed.Method, echoed.URL)
			}
			switch {
			case test.method == "GET" && slices.Contains([]string{"/api/v2/alerts", "/api/v2/alerts/groups", "/api/v2/silences"}, path):
				if !slices.Equal(echoed.Args["filter"], []string{`tenant="prod-west"`, `namespace="payments"`}) || echoed.Args.Get("active") != "true" {
					t.Errorf("unexpected query parameters: %v", echoed.Args)
				}
			case path == "/api/v2/alerts":
				var alerts []struct{ Labels map[string]string }
				if err := json.Unmarshal(echoed.JSON, &alerts); err != nil {
					t.Fatal(err)
				}
				if len(alerts) != 2 {
					t.Fatalf("expected two alerts, got %d", len(alerts))
				}
				for i, alert := range alerts {
					if alert.Labels["tenant"] != "prod-west" || alert.Labels["namespace"] != "payments" {
						t.Errorf("unexpected alert labels: %v", alert.Labels)
					}
					if want := []string{"HighErrors", "DiskFull"}[i]; alert.Labels["alertname"] != want {
						t.Errorf("alertname = %q, want %q", alert.Labels["alertname"], want)
					}
				}
			case path == "/api/v2/silences":
				type matcher struct {
					Name, Value      string
					IsRegex, IsEqual bool
				}
				var silence struct {
					Matchers []matcher
					Comment  string
					ID       string
				}
				if err := json.Unmarshal(echoed.JSON, &silence); err != nil {
					t.Fatal(err)
				}
				expected := []matcher{{"tenant", "prod-west", false, true}, {"namespace", "payments", false, true}}
				if !slices.Equal(silence.Matchers, expected) || silence.Comment != "Scope this silence" {
					t.Errorf("unexpected silence: %+v", silence)
				}
				if test.name == "update owned silence" && silence.ID != ownedID {
					t.Error("silence update ID changed")
				}
			default:
				if len(echoed.Args) != 0 {
					t.Errorf("passthrough request was modified: %v", echoed.Args)
				}
			}
		})
	}
}

func startEnvoy(t *testing.T, grpcAddress, upstreamAddress string) string {
	t.Helper()
	program, err := exec.LookPath("envoy")
	if err != nil {
		t.Fatal("install Envoy to run integration tests")
	}
	listener := listen(t)
	proxyAddress := listener.Addr().String()
	_ = listener.Close()
	port := func(address string) string {
		_, value, err := net.SplitHostPort(address)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	config, err := template.ParseFiles("testdata/alertmanager.envoy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := config.Execute(&rendered, map[string]string{
		"GRPCPort": port(grpcAddress), "ProxyPort": port(proxyAddress), "UpstreamPort": port(upstreamAddress),
	}); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "envoy.yaml")
	if err := os.WriteFile(path, rendered.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(directory, "envoy.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	command := exec.CommandContext(t.Context(), program, "-c", path, "--concurrency", "1", "--log-level", "error")
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = 5 * time.Second
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = command.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(7 * time.Second):
			_ = command.Process.Kill()
			<-done
		}
		if t.Failed() {
			_, _ = log.Seek(0, io.SeekStart)
			contents, _ := io.ReadAll(log)
			t.Logf("Envoy log:\n%s", contents)
		}
	})
	client := &http.Client{Timeout: 200 * time.Millisecond}
	t.Cleanup(client.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("Envoy did not become ready")
		case <-done:
			t.Fatal("Envoy stopped during startup")
		case <-ticker.C:
			response, err := client.Get("http://" + proxyAddress + "/ready")
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return "http://" + proxyAddress
				}
			}
		}
	}
}
