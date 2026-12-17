//go:build integration

package loki

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"

	"obs-transform/e2e/internal/testutil"
)

func testDiscovery(t *testing.T, s *testutil.Stack) {
	prod := s.Token(t, "prod")
	for _, mount := range []string{"", "/logs"} {
		t.Run(mount+"/labels", func(t *testing.T) {
			response := s.Request(t, s.Proxy, "GET", mount+"/loki/api/v1/labels", prod, "")
			names := discoveryStrings(t, response)
			if !slices.Contains(names, "production_only") || slices.Contains(names, "staging_only") || slices.Contains(names, "other_namespace_only") {
				t.Fatalf("unscoped label names: %v", names)
			}
		})
		for _, test := range []struct {
			label, identity string
			want            []string
		}{
			{"app", "prod", []string{"api", "worker"}},
			{"app", "all", []string{"api", "replicas", "worker"}},
			{"replica", "regex", []string{"rep-b"}},
			{"app", "other-namespace", []string{"api"}},
			{"tenant", "staging", []string{"staging"}},
		} {
			t.Run(mount+"/values/"+test.label+"/"+test.identity, func(t *testing.T) {
				response := s.Request(t, s.Proxy, "GET", mount+"/loki/api/v1/label/"+test.label+"/values", s.Token(t, test.identity), "")
				if got := discoveryStrings(t, response); !slices.Equal(got, test.want) {
					t.Fatalf("values = %v, want %v", got, test.want)
				}
			})
		}
		for _, method := range []string{"GET", "POST"} {
			for _, split := range []bool{false, true} {
				if method == "GET" && split {
					continue
				}
				t.Run(mount+"/series/"+method+map[bool]string{false: "/together", true: "/split"}[split], func(t *testing.T) {
					first := "match%5B%5D=" + url.QueryEscape(`{app="api",tenant="staging"}`)
					second := "match%5B%5D=" + url.QueryEscape(`{app="worker",namespace="other"}`)
					path, body := mount+"/loki/api/v1/series", ""
					if method == "GET" {
						path += "?" + first + "&" + second
					} else if split {
						path += "?" + first
						body = second
					} else {
						body = first + "&" + second
					}
					response := s.Request(t, s.Proxy, method, path, prod, body, "Content-Type", "application/x-www-form-urlencoded")
					response.WantStatus(t, 200)
					var result struct{ Data []map[string]string }
					noError(t, json.Unmarshal(response.Body, &result))
					var apps []string
					for _, stream := range result.Data {
						if stream["tenant"] != "prod-west" || stream["namespace"] != "payments" || stream["environment"] != "production" || stream["verified"] != "yes" {
							t.Fatalf("unscoped stream: %v", stream)
						}
						apps = append(apps, stream["app"])
					}
					slices.Sort(apps)
					if !slices.Equal(apps, []string{"api", "worker"}) {
						t.Fatalf("streams = %v", apps)
					}
				})
			}
		}
	}
	for _, identity := range []string{"bypass", "unknown-tenant"} {
		response := s.Request(t, s.Proxy, "GET", "/loki/api/v1/label/tenant/values", s.Token(t, identity), "")
		if got := discoveryStrings(t, response); !slices.Equal(got, []string{"prod-west", "staging"}) {
			t.Fatalf("unmatched policy changed tenant values: %v", got)
		}
	}
	for _, path := range []string{"/loki/api/v1/labels", "/loki/api/v1/label/app/values", "/loki/api/v1/series?match%5B%5D=" + url.QueryEscape(`{app="api"}`)} {
		s.Request(t, s.Proxy, "GET", path, s.Token(t, "missing-namespace"), "").WantStatus(t, 403)
	}
}

func discoveryStrings(t *testing.T, response testutil.Response) []string {
	t.Helper()
	response.WantStatus(t, 200)
	var result struct{ Data []string }
	noError(t, json.Unmarshal(response.Body, &result))
	slices.Sort(result.Data)
	return result.Data
}
