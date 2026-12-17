package api_test

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"obs-transform/pkg/api"
)

func TestPathPrefixes(t *testing.T) {
	for _, resource := range []struct{ name, fixture string }{{"alertmanager", "api.yaml"}, {"prometheus", "prometheus.yaml"}, {"loki", "loki.yaml"}} {
		t.Run(resource.name, func(t *testing.T) {
			for _, prefixes := range [][]string{nil, {""}, {"/alertmanager"}, {"", "/alertmanager"}, {"/alertmanager", "/alertmanager/nested"}} {
				config := load(t, resource.fixture)
				*policyPrefixes(&config) = prefixes
				if err := config.Valid(); err != nil {
					t.Fatalf("prefixes %q: %v", prefixes, err)
				}
				encoded, err := yaml.Marshal(config)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := api.Decode(strings.NewReader(string(encoded)))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(decoded, config) {
					t.Errorf("prefixes %q did not survive YAML round trip", prefixes)
				}
			}
		})
	}
}

func TestRejectsInvalidPrefixes(t *testing.T) {
	for _, resource := range []struct{ name, fixture string }{{"alertmanager", "api.yaml"}, {"prometheus", "prometheus.yaml"}, {"loki", "loki.yaml"}} {
		t.Run(resource.name, func(t *testing.T) {
			for _, prefixes := range [][]string{
				{}, {"", ""}, {"/alerts", "/alerts"}, {"alerts"}, {"/"}, {"/alerts/"},
				{"//alerts"}, {"/a//alerts"}, {"/a/./alerts"}, {"/a/../alerts"},
				{"/alerts?x=y"}, {"/alerts#section"}, {"/alerts?"}, {"/%61lerts"},
				{"/a\\alerts"}, {"/some alerts"}, {" /alerts"}, {"/alerts\n"}, {"/alerts\x00"},
				{"http://example.invalid/alerts"},
			} {
				config := load(t, resource.fixture)
				*policyPrefixes(&config) = prefixes
				if err := config.Valid(); err == nil || !strings.Contains(err.Error(), "path_prefixes") {
					t.Errorf("prefixes %q: got %v, want path_prefixes validation error", prefixes, err)
				}
			}
		})
	}
}

func TestPrefixYAMLTypes(t *testing.T) {
	for _, resource := range []struct{ name, fixture string }{{"alertmanager", "api.yaml"}, {"prometheus", "prometheus.yaml"}, {"loki", "loki.yaml"}} {
		t.Run(resource.name, func(t *testing.T) {
			for _, value := range []string{`[""]`, `["", /alertmanager]`, `[/alertmanager]`, `[]`, `null`, `""`, `[/alerts, 42]`, `[/alerts, true]`, `[null]`, `[{}]`} {
				t.Run(value, func(t *testing.T) {
					base := strings.Replace(fixture(t, resource.fixture), "      path_prefixes: [\"\", /metrics]\n", "", 1)
					input := strings.Replace(base, "    "+resource.name+":\n", "    "+resource.name+":\n      path_prefixes: "+value+"\n", 1)
					config, err := api.Decode(strings.NewReader(input))
					valid := value == `[""]` || value == `["", /alertmanager]` || value == `[/alertmanager]`
					if valid {
						if err != nil {
							t.Fatal(err)
						}
						if len(*policyPrefixes(&config)) == 0 {
							t.Error("explicit prefixes were not decoded")
						}
					} else {
						if err == nil {
							t.Error("accepted invalid prefix YAML")
						}
						if !reflect.DeepEqual(config, api.API{}) {
							t.Error("invalid prefix returned a partial configuration")
						}
					}
				})
			}
		})
	}
}

func policyPrefixes(config *api.API) *[]string {
	if config.Tenants[0].Loki != nil {
		return &config.Tenants[0].Loki.PathPrefixes
	}
	if config.Tenants[0].Prometheus != nil {
		return &config.Tenants[0].Prometheus.PathPrefixes
	}
	return &config.Tenants[0].Alertmanager.PathPrefixes
}

func TestQueryMountsMustBeDistinct(t *testing.T) {
	for _, test := range []struct {
		name             string
		prometheus, loki []string
		overlap          bool
	}{
		{"default mounts", nil, nil, false},
		{"root collision", []string{"/loki"}, nil, true},
		{"prefixed collision", []string{"/logs/loki"}, []string{"/logs"}, true},
		{"second prefix collides", []string{"", "/logs/loki"}, []string{"", "/logs"}, true},
		{"distinct prefixes", []string{"/metrics"}, []string{"/logs"}, false},
		{"prefix boundary", []string{"/loki-other"}, nil, false},
		{"root Loki is not configured", []string{"/loki"}, []string{"/logs"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := load(t, "loki.yaml")
			tenant := &config.Tenants[0]
			tenant.Loki.PathPrefixes = test.loki
			tenant.Prometheus = &api.PrometheusPolicy{PathPrefixes: test.prometheus, Policies: tenant.Loki.Policies}
			err := config.Valid()
			if (err != nil) != test.overlap || (err != nil && !strings.Contains(err.Error(), "overlap")) {
				t.Fatalf("configuration error = %v, want overlap %t", err, test.overlap)
			}
		})
	}
}
