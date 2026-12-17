//go:build integration

package prometheus

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

func TestPrometheusE2E(t *testing.T) {
	s, admin := startPrometheusSuite(t)
	at := time.Now().Truncate(time.Second)
	seedSeries(t, s, at)
	prodToken := s.Token(t, "prod")
	t.Run("remote write readback", func(t *testing.T) {
		result, _, _, err := prometheusAPI(t, s, s.Backend, "").Query(t.Context(), "policy_series", at)
		noError(t, err)
		wantSamples(t, result.(model.Vector), "prod-a", "prod-b", "prod-test", "prod-missing", "unverified", "other-namespace", "staging")
	})
	t.Run("discovery", func(t *testing.T) { testDiscovery(t, s) })
	t.Run("authentication", func(t *testing.T) {
		parts := strings.Split(prodToken, ".")
		parts[1] = base64.RawURLEncoding.EncodeToString([]byte(`{"tenant_id":"staging"}`))
		for _, test := range []struct {
			name, token string
			status      int
		}{
			{"missing token", "", 401},
			{"malformed token", "invalid", 401},
			{"tampered claims", strings.Join(parts, "."), 401},
			{"wrong audience", s.Token(t, "wrong-audience"), 403},
			{"expired token", s.Token(t, "expired"), 401},
		} {
			t.Run(test.name, func(t *testing.T) {
				s.Request(t, s.Proxy, "GET", "/api/v1/query?query=policy_series", test.token, "", "X-Tenant-Id", "prod-west", "X-Namespace", "payments").WantStatus(t, test.status)
			})
		}
	})
	for _, test := range []struct {
		name, identity, issuer, mount, query string
		want                                 []string
	}{
		{"production", "prod", "e2e", "", "policy_series", []string{"prod-a", "prod-missing", "prod-test"}},
		{"mounted", "prod", "e2e", "/metrics", "policy_series", []string{"prod-a", "prod-missing", "prod-test"}},
		{"second issuer", "prod", "partner", "", "policy_series", []string{"prod-a", "prod-missing", "prod-test"}},
		{"staging", "staging", "e2e", "", "policy_series", []string{"staging"}},
		{"namespace", "other-namespace", "e2e", "", "policy_series", []string{"other-namespace"}},
		{"all environments", "all", "e2e", "", "policy_series", []string{"prod-a", "prod-b", "prod-missing", "prod-test"}},
		{"replace caller tenant", "prod", "e2e", "", `policy_series{tenant="staging",namespace=~".*"}`, []string{"prod-a", "prod-missing", "prod-test"}},
		{"regex intersection", "regex", "e2e", "", `policy_series{replica=~"rep-a|rep-b"}`, []string{"prod-b"}},
		{"negative includes missing", "negative", "e2e", "", "policy_series", []string{"prod-a", "prod-b", "prod-missing"}},
		{"empty includes missing", "empty", "e2e", "", "policy_series", []string{"prod-missing"}},
		{"contradictory caller", "regex", "e2e", "", `policy_series{replica="rep-a"}`, nil},
		{"unknown tenant", "unknown-tenant", "e2e", "", `policy_series{tenant="staging"}`, []string{"staging"}},
		{"no policy match", "bypass", "e2e", "", `policy_series{tenant="staging"}`, []string{"staging"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := prometheusAPI(t, s, s.Proxy+test.mount, s.TokenFrom(t, test.issuer, test.identity))
			result, _, _, err := api.Query(t.Context(), test.query, at)
			noError(t, err)
			wantSamples(t, result.(model.Vector), test.want...)
		})
	}
	t.Run("GET POST and range", func(t *testing.T) {
		api := prometheusAPI(t, s, s.Proxy+"/metrics", prodToken)
		matrix, _, _, err := api.QueryRange(t.Context(), "policy_series", promv1.Range{Start: at.Add(-time.Minute), End: at, Step: time.Minute})
		noError(t, err)
		if len(matrix.(model.Matrix)) != 3 {
			t.Fatalf("range series count = %d", len(matrix.(model.Matrix)))
		}
		for _, series := range matrix.(model.Matrix) {
			if series.Metric["tenant"] != "prod-west" || series.Metric["namespace"] != "payments" || series.Metric["environment"] != "production" || series.Metric["verified"] != "yes" {
				t.Fatal("range query returned series outside the policy scope")
			}
			if len(series.Values) != 2 {
				t.Fatalf("range samples = %d, want 2", len(series.Values))
			}
			for i, sample := range series.Values {
				wantTime := model.TimeFromUnixNano(at.Add(time.Duration(i-1) * time.Minute).UnixNano())
				if sample.Value != 1 || sample.Timestamp != wantTime {
					t.Fatalf("range sample = %v, want value 1 at %v", sample, wantTime)
				}
			}
		}
		for _, method := range []string{"GET", "POST"} {
			path := "/metrics/api/v1/query?time=" + url.QueryEscape(at.Format(time.RFC3339))
			body := "query=policy_series"
			if method == "GET" {
				path += "&" + body
				body = ""
			}
			result := s.Request(t, s.Proxy, method, path, prodToken, body, "Content-Type", "application/x-www-form-urlencoded")
			wantQuerySamples(t, result, "prod-a", "prod-missing", "prod-test")
		}
		// A URL query plus unrelated POST fields must be mutated at the body stage.
		result := s.Request(t, s.Proxy, "POST", "/metrics/api/v1/query?query=policy_series", prodToken, "timeout=1s", "Content-Type", "application/x-www-form-urlencoded")
		wantQuerySamples(t, result, "prod-a", "prod-missing", "prod-test")
	})
	t.Run("rejected requests never reach backend", func(t *testing.T) {
		before := s.Request(t, admin, "GET", "/stats?filter=cluster.prometheus.upstream_rq_total", "", "")
		for _, test := range []struct {
			name, identity, method, path, body string
			status                             int
			headers                            []string
		}{
			{"missing environment", "missing-environment", "GET", "?query=policy_series", "", 500, nil},
			{"missing namespace", "missing-namespace", "GET", "?query=policy_series", "", 403, nil},
			{"invalid resolved regex", "bad-regex", "GET", "?query=policy_series", "", 500, nil},
			{"malformed", "prod", "GET", "?query=rate%28", "", 400, nil},
			{"info", "prod", "GET", "?query=info%28policy_series%29", "", 400, nil},
			{"duplicate URL", "prod", "GET", "?query=up&query=up", "", 400, nil},
			{"duplicate body", "prod", "POST", "", "query=up&query=up", 400, nil},
			{"URL and body", "prod", "POST", "?query=up", "query=up", 400, nil},
			{"missing", "prod", "GET", "", "", 400, nil},
			{"media type", "prod", "POST", "", "query=up", 415, []string{"Content-Type", "application/json"}},
			{"encoding", "prod", "POST", "", "query=up", 415, []string{"Content-Encoding", "gzip"}},
			{"too large", "prod", "POST", "", "query=up&padding=" + strings.Repeat("x", 1<<20), 413, nil},
		} {
			t.Run(test.name, func(t *testing.T) {
				headers := append([]string{"Content-Type", "application/x-www-form-urlencoded"}, test.headers...)
				s.Request(t, s.Proxy, test.method, "/api/v1/query"+test.path, s.Token(t, test.identity), test.body, headers...).WantStatus(t, test.status)
			})
		}
		after := s.Request(t, admin, "GET", "/stats?filter=cluster.prometheus.upstream_rq_total", "", "")
		if string(before.Body) != string(after.Body) {
			t.Fatal("rejected requests reached Prometheus")
		}
	})
	t.Run("passthrough and body mode", func(t *testing.T) {
		// Unconfigured routes and methods retain the backend's own response.
		for _, path := range []string{"/-/ready", "/metrics-other/api/v1/query?query=up"} {
			direct := s.Request(t, s.Backend, "GET", path, "", "")
			actual := s.Request(t, s.Proxy, "GET", path, prodToken, "")
			if actual.Status != direct.Status || string(actual.Body) != string(direct.Body) {
				t.Fatalf("passthrough differs for %s", path)
			}
		}
		s.Request(t, s.Unbuffered, "POST", "/api/v1/query", prodToken, "query=up", "Content-Type", "application/x-www-form-urlencoded").WantStatus(t, 500)
	})
	t.Run("policy metrics", func(t *testing.T) {
		result := s.Request(t, s.Probes, "GET", "/metrics", "", "")
		result.WantStatus(t, 200)
		for _, metric := range []string{
			`ext_proc_policy_evaluations_total{outcome="applied",policy="tenant-scope",tenant="prod-west"}`,
			`ext_proc_policy_evaluations_total{outcome="not_matched",policy="environment-scope",tenant="prod-west"}`,
			`ext_proc_policy_evaluations_total{outcome="evaluation_error",policy="environment-scope",tenant="prod-west"}`,
			`ext_proc_policy_evaluations_total{outcome="attribute_error",policy="tenant-scope",tenant="prod-west"}`,
			`ext_proc_policy_evaluations_total{outcome="matcher_error",policy="replica-pattern",tenant="prod-west"}`,
			`ext_proc_policy_duration_seconds_count{policy="tenant-scope",tenant="prod-west"}`,
		} {
			if !strings.Contains(string(result.Body), metric) {
				t.Errorf("missing application metric %s", metric)
			}
		}
		for _, forbidden := range []string{"ext_proc_streams_total", "ext_proc_messages_total", "policy_series"} {
			if strings.Contains(string(result.Body), forbidden) {
				t.Errorf("metrics contain duplicated Envoy telemetry or query text: %s", forbidden)
			}
		}
	})
}
