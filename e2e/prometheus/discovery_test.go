//go:build integration

package prometheus

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"

	"obs-transform/e2e/internal/testutil"
)

func testDiscovery(t *testing.T, s *testutil.Stack) {
	prod := s.Token(t, "prod")
	for _, mount := range []string{"", "/metrics"} {
		for _, method := range []string{"GET", "POST"} {
			t.Run(mount+"/labels/"+method, func(t *testing.T) {
				response := s.Request(t, s.Proxy, method, mount+"/api/v1/labels", prod, "", "Content-Type", "application/x-www-form-urlencoded")
				names := discoveryStrings(t, response)
				if !slices.Contains(names, "production_only") || slices.Contains(names, "staging_only") || slices.Contains(names, "other_namespace_only") {
					t.Fatalf("unscoped label names: %v", names)
				}
			})
		}
		for _, test := range []struct {
			label, identity string
			want            []string
		}{
			{"id", "prod", []string{"prod-a", "prod-missing", "prod-test"}},
			{"id", "all", []string{"prod-a", "prod-b", "prod-missing", "prod-test"}},
			{"id", "regex", []string{"prod-b"}},
			{"id", "other-namespace", []string{"other-namespace"}},
			{"id", "staging", []string{"staging"}},
			{"__name__", "prod", []string{"policy_series"}},
		} {
			if mount != "" && test.identity == "staging" {
				continue
			}
			t.Run(mount+"/values/"+test.label+"/"+test.identity, func(t *testing.T) {
				response := s.Request(t, s.Proxy, "GET", mount+"/api/v1/label/"+test.label+"/values", s.Token(t, test.identity), "")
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
					first := "match%5B%5D=" + url.QueryEscape(`policy_series{tenant="staging",namespace="other"}`)
					second := "match%5B%5D=staging_series"
					path, body := mount+"/api/v1/series", ""
					if method == "GET" {
						path += "?" + first + "&" + second
					} else if split {
						path += "?" + second
						body = first
					} else {
						body = first + "&" + second
					}
					response := s.Request(t, s.Proxy, method, path, prod, body, "Content-Type", "application/x-www-form-urlencoded")
					response.WantStatus(t, 200)
					var result struct{ Data []map[string]string }
					noError(t, json.Unmarshal(response.Body, &result))
					var ids []string
					for _, series := range result.Data {
						if series["tenant"] != "prod-west" || series["namespace"] != "payments" || series["environment"] != "production" || series["verified"] != "yes" {
							t.Fatalf("unscoped series: %v", series)
						}
						ids = append(ids, series["id"])
					}
					slices.Sort(ids)
					if !slices.Equal(ids, []string{"prod-a", "prod-missing", "prod-test"}) {
						t.Fatalf("series = %v", ids)
					}
				})
			}
		}
	}
	for _, identity := range []string{"bypass", "unknown-tenant"} {
		response := s.Request(t, s.Proxy, "GET", "/api/v1/label/__name__/values", s.Token(t, identity), "")
		if got := discoveryStrings(t, response); !slices.Equal(got, []string{"policy_series", "staging_series"}) {
			t.Fatalf("unmatched policy changed metric names: %v", got)
		}
	}
	for _, path := range []string{"/api/v1/labels", "/api/v1/label/id/values", "/api/v1/series?match%5B%5D=policy_series"} {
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
