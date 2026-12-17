package api_test

import (
	"reflect"
	"strings"
	"testing"

	"obs-transform/pkg/api"
)

func TestSharedBackendPolicies(t *testing.T) {
	for _, backend := range []string{"prometheus", "loki", "alertmanager"} {
		t.Run(backend, func(t *testing.T) {
			input := strings.Replace(fixture(t, "prometheus.yaml"), "    prometheus:", "    "+backend+":", 1)
			if backend == "alertmanager" {
				input += "\nalertmanager:\n  upstream: http://alertmanager.invalid\n"
			}
			config, err := api.Decode(strings.NewReader(input))
			if err != nil {
				t.Fatal(err)
			}
			tenant := config.Tenants[0]
			var policy *api.BackendPolicy
			switch backend {
			case "prometheus":
				policy = tenant.Prometheus
			case "loki":
				policy = tenant.Loki
			case "alertmanager":
				policy = tenant.Alertmanager
			}
			want := load(t, "prometheus.yaml").Tenants[0].Prometheus
			if !reflect.DeepEqual(policy, want) {
				t.Fatalf("%s policies differ: %+v", backend, policy)
			}
			config.DataSources.JWT = nil
			if err := config.Valid(); err == nil || !strings.Contains(err.Error(), "without data_sources.jwt") {
				t.Fatalf("JWT-dependent %s policy accepted without its source: %v", backend, err)
			}
		})
	}
}
