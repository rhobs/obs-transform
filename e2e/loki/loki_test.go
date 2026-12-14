//go:build integration

package loki

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"obs_ext_proc/e2e/internal/testutil"
)

func TestLogQLPolicies(t *testing.T) {
	s := startSuite(t)
	seed(t, s)
	prod := s.Token(t, "prod")
	for _, test := range []struct {
		name, identity, query string
		want                  []string
	}{
		{"production", "prod", `{app="api"}`, []string{"error production"}},
		{"replace caller tenant", "prod", `{app="api",tenant="staging"}`, []string{"error production"}},
		{"staging", "staging", `{app="api"}`, []string{"error staging"}},
		{"other namespace", "other-namespace", `{app="api"}`, []string{"error other namespace"}},
		{"skip environment", "all", `{app="api"} |= "error"`, []string{"error preview", "error production"}},
		{"line filter", "prod", `{app="api"} |= "missing"`, nil},
		{"pipeline", "prod", `{app="api"} | logfmt | label_format tenant="display"`, []string{"error production"}},
		{"unknown tenant passes through", "unknown-tenant", `{app="api",tenant="staging"}`, []string{"error staging"}},
		{"nonmatch", "bypass", `{app="api",tenant="staging"}`, []string{"error staging"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			token := s.Token(t, test.identity)
			for _, prefix := range []string{"", "/logs"} {
				for _, method := range []string{"GET", "POST"} {
					response := query(t, s, s.Proxy, method, prefix+"/loki/api/v1/query_range", test.query, token)
					response.WantStatus(t, 200)
					var result struct {
						Data struct {
							Result []struct{ Values [][]string } `json:"result"`
						} `json:"data"`
					}
					noError(t, json.Unmarshal(response.Body, &result))
					var lines []string
					for _, stream := range result.Data.Result {
						for _, value := range stream.Values {
							lines = append(lines, value[1])
						}
					}
					slices.Sort(lines)
					if !slices.Equal(lines, test.want) {
						t.Fatalf("%s %s: lines = %v, want %v", method, prefix, lines, test.want)
					}
				}
			}
		})
	}

	t.Run("metric expression scopes both operands", func(t *testing.T) {
		for _, method := range []string{"GET", "POST"} {
			response := query(t, s, s.Proxy, method, "/loki/api/v1/query", `sum(count_over_time({app="api"}[5m])) + sum(count_over_time({app="worker"}[5m]))`, prod)
			response.WantStatus(t, 200)
			var result struct {
				Data struct {
					Result []struct{ Value []json.RawMessage } `json:"result"`
				} `json:"data"`
			}
			noError(t, json.Unmarshal(response.Body, &result))
			if len(result.Data.Result) != 1 || len(result.Data.Result[0].Value) != 2 || string(result.Data.Result[0].Value[1]) != `"2"` {
				t.Fatalf("unexpected scoped metric result: %s", response.Body)
			}
		}
	})

	t.Run("rejections", func(t *testing.T) {
		for _, test := range []struct {
			identity, method, path, body, mediaType string
			status                                  int
		}{
			{"prod", "GET", "/loki/api/v1/query_range", "", "", 400},
			{"prod", "GET", "/loki/api/v1/query_range?query=bad", "", "", 400},
			{"prod", "GET", "/loki/api/v1/query_range?query=bad&query=bad", "", "", 400},
			{"prod", "POST", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D", "query=%7Bapp%3D%22api%22%7D", "application/x-www-form-urlencoded", 400},
			{"prod", "POST", "/loki/api/v1/query_range", `{}`, "application/json", 415},
			{"missing-namespace", "GET", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D", "", "", 403},
			{"missing-environment", "GET", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D", "", "", 500},
			{"bad-regex", "GET", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D", "", "", 500},
			{"wrong-audience", "GET", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D", "", "", 403},
		} {
			s.Request(t, s.Proxy, test.method, test.path, s.Token(t, test.identity), test.body, "Content-Type", test.mediaType).WantStatus(t, test.status)
		}
		query(t, s, s.Unbuffered, "POST", "/loki/api/v1/query_range", `{app="api"}`, prod).WantStatus(t, 500)
	})

	t.Run("global endpoints pass through", func(t *testing.T) {
		for _, path := range []string{"/ready", "/loki/api/v1/status/buildinfo", "/loki/api/v1/labels"} {
			s.Request(t, s.Proxy, "GET", path, s.Token(t, "missing-namespace"), "").WantStatus(t, 200)
		}
	})
}

func query(t *testing.T, s *testutil.Stack, base, method, path, logql, token string) testutil.Response {
	t.Helper()
	parameters := url.Values{"query": {logql}, "since": {"1h"}, "limit": {"100"}, "direction": {"forward"}}
	body := ""
	if method == "POST" {
		body = parameters.Encode()
	} else {
		path += "?" + parameters.Encode()
	}
	return s.Request(t, base, method, path, token, body, "Content-Type", "application/x-www-form-urlencoded")
}

func seed(t *testing.T, s *testutil.Stack) {
	t.Helper()
	var streams []map[string]any
	for _, entry := range []struct{ tenant, namespace, environment, app, line string }{
		{"prod-west", "payments", "production", "api", "error production"},
		{"prod-west", "payments", "production", "worker", "error worker"},
		{"prod-west", "payments", "preview", "api", "error preview"},
		{"prod-west", "other", "production", "api", "error other namespace"},
		{"staging", "payments", "staging", "api", "error staging"},
		{"staging", "payments", "staging", "worker", "error staging worker"},
	} {
		streams = append(streams, map[string]any{
			"stream": map[string]string{"tenant": entry.tenant, "namespace": entry.namespace, "environment": entry.environment, "app": entry.app, "verified": "yes"},
			"values": [][]string{{strconv.FormatInt(time.Now().Add(-time.Minute).UnixNano(), 10), entry.line}},
		})
	}
	body, err := json.Marshal(map[string]any{"streams": streams})
	noError(t, err)
	s.Request(t, s.Backend, "POST", "/loki/api/v1/push", "", string(body)).WantStatus(t, 204)
}

func startSuite(t *testing.T) *testutil.Stack {
	t.Helper()
	s := testutil.New(t)
	s.StartOAuth(t, "oauth2.json")
	backend := s.Run(t, "loki", "docker.io/grafana/loki:3.7.10",
		testcontainers.WithFiles(testutil.File("loki.yaml", "/etc/loki/e2e.yaml")),
		testcontainers.WithCmd("-config.file=/etc/loki/e2e.yaml"),
		testcontainers.WithExposedPorts("3100/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ready").WithPort("3100/tcp").WithStartupTimeout(2*time.Minute)),
	)
	s.StartProcessor(t, "api.yaml")
	config, err := template.ParseFiles("testdata/envoy.yaml.tmpl")
	noError(t, err)
	var rendered bytes.Buffer
	noError(t, config.Execute(&rendered, []struct {
		Name, BodyMode string
		Port           int
		Issuers        []string
	}{
		{"loki", "BUFFERED", 8080, []string{"e2e", "partner"}},
		{"unbuffered", "STREAMED", 8081, []string{"e2e", "partner"}},
	}))
	envoy := s.StartEnvoy(t, "envoy", strings.NewReader(rendered.String()), "8080/tcp", "8081/tcp")
	s.Proxy = testutil.Endpoint(t, envoy, "8080/tcp")
	s.Unbuffered = testutil.Endpoint(t, envoy, "8081/tcp")
	s.Backend = testutil.Endpoint(t, backend, "3100/tcp")
	return s
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
