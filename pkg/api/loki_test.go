package api_test

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"obs-transform/pkg/api"
)

func TestLokiPolicyConfiguration(t *testing.T) {
	config := load(t, "loki.yaml")
	if config.Tenants[0].Loki == nil || config.Tenants[0].Prometheus != nil || config.Alertmanager.Upstream != "" {
		t.Fatal("Loki-only configuration requires another API")
	}
	config.Tenants[0].Loki.Policies[0].Matchers[0].Value = stringPointer("")
	encoded, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := api.Decode(strings.NewReader(string(encoded)))
	if err != nil || !reflect.DeepEqual(config, decoded) {
		t.Fatalf("Loki configuration changed during round trip: %v", err)
	}
	config.DataSources.JWT = nil
	config.Tenants[0].Loki.Policies = config.Tenants[0].Loki.Policies[:2]
	if err := config.Valid(); err != nil {
		t.Fatalf("attribute-only Loki configuration requires JWT: %v", err)
	}
	config.DataSources.JWT = &api.JWTSource{Namespace: "verified"}
	config.Tenants[0].Prometheus = load(t, "prometheus.yaml").Tenants[0].Prometheus
	config.Tenants[0].Alertmanager = load(t, "api.yaml").Tenants[0].Alertmanager
	config.Alertmanager.Upstream = "http://alertmanager.invalid"
	if err := config.Valid(); err != nil {
		t.Fatalf("all APIs on one tenant: %v", err)
	}
}

func TestLokiPolicyValidation(t *testing.T) {
	base := fixture(t, "loki.yaml")
	for _, test := range []struct{ old, replacement, want string }{
		{"      policies:", "      policies: []\n      ignored:", "field ignored"},
		{"name: verified-reader", "name: tenant-scope", "duplicate policy name"},
		{"mode: replace", "mode: merge", "mode must be"},
		{"match: 'true'", "match: true", "nonempty string"},
		{"match: 'true'", "match: 'query == \"x\"'", "undeclared reference"},
		{"match: 'true'", "match: '42'", "Boolean"},
		{"name: tenant\n", "name: bad-name\n", "valid Prometheus label name"},
		{"value: rep.*", "value: '['", "matchers[0]"},
		{"operator: \"=\"", "operator: <>", "operator must be"},
		{"value: prod-west", "value: 42", "nonempty string"},
		{"value: prod-west", "value: null", "nonempty string"},
		{"value: prod-west", "value: prod-west\n              from_attribute: tenant_id", "exactly one"},
		{"  jwt:\n    namespace: envoy.filters.http.jwt_authn\n", "", "without data_sources.jwt"},
		{"    loki:", "    loki:\n      upstream: http://localhost", "field upstream"},
	} {
		t.Run(test.want+test.replacement, func(t *testing.T) {
			_, err := api.Decode(strings.NewReader(strings.Replace(base, test.old, test.replacement, 1)))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
	for _, empty := range []string{"policies", "matchers"} {
		config := load(t, "loki.yaml")
		if empty == "policies" {
			config.Tenants[0].Loki.Policies = nil
		} else {
			config.Tenants[0].Loki.Policies[0].Matchers = nil
		}
		if err := config.Valid(); err == nil || !strings.Contains(err.Error(), "at least one") {
			t.Fatalf("empty %s accepted: %v", empty, err)
		}
	}
}
