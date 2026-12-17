package api_test

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"obs-transform/pkg/api"
)

func TestDecode(t *testing.T) {
	for _, test := range []struct {
		name, fixture string
		check         func(*testing.T, api.API)
	}{
		{"alertmanager", "api.yaml", func(t *testing.T, config api.API) {
			if len(config.Tenants) != 2 || config.Tenants[0].Name != "prod-west" || config.Tenants[1].Name != "staging" {
				t.Fatalf("tenants = %+v", config.Tenants)
			}
			if source := config.DataSources.Attributes; source.Namespace != "standalone.metadata" || source.Tenant != "requested_tenant" || !reflect.DeepEqual(source.Key, api.KeyPath{"request", "attributes"}) {
				t.Errorf("attributes source = %+v", source)
			}
			if config.Alertmanager.Upstream != "http://alertmanager.invalid" {
				t.Errorf("shared Alertmanager configuration = %+v", config.Alertmanager)
			}
			labels := config.Tenants[0].Alertmanager.Labels
			if len(labels) != 3 {
				t.Fatalf("labels = %+v", labels)
			}
			if labels[0].FromAttribute != "requested_tenant" || labels[0].Value != nil || labels[1].FromAttribute != "namespace" {
				t.Errorf("attribute bindings = %+v", labels)
			}
			if labels[2].Value == nil || *labels[2].Value != "production" || labels[2].FromAttribute != "" {
				t.Errorf("literal binding = %+v", labels[2])
			}
		}},
		{"prometheus", "prometheus.yaml", func(t *testing.T, config api.API) {
			if config.Alertmanager.Upstream != "" || config.Tenants[0].Alertmanager != nil {
				t.Fatal("Prometheus-only configuration requires Alertmanager")
			}
			policy := config.Tenants[0].Prometheus
			if policy == nil || len(policy.Policies) != 3 || len(policy.PathPrefixes) != 2 {
				t.Fatalf("prometheus policy = %+v", policy)
			}
			matchers := policy.Policies[2].Matchers
			if len(matchers) != 3 || matchers[0].Name != matchers[1].Name || matchers[1].Value == nil || *matchers[1].Value != "" {
				t.Fatal("repeated matcher names or empty operands changed")
			}
			if config.DataSources.JWT == nil || config.DataSources.JWT.Namespace != "envoy.filters.http.jwt_authn" {
				t.Fatal("JWT source was not decoded")
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) { test.check(t, load(t, test.fixture)) })
	}
}

func TestRoundTrip(t *testing.T) {
	for _, file := range []string{"api.yaml", "prometheus.yaml"} {
		t.Run(file, func(t *testing.T) {
			want := load(t, file)
			literal := "  a quoted value: \"x\" \\ with whitespace  "
			if want.Tenants[0].Alertmanager != nil {
				want.Tenants[0].Alertmanager.Labels[2].Value = &literal
			} else {
				want.Tenants[0].Prometheus.Policies[0].Matchers[0].Value = &literal
			}
			encoded, err := yaml.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			got, err := api.Decode(strings.NewReader(string(encoded)))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("round trip = %+v, want %+v", got, want)
			}
		})
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*api.API)
		want   string
	}{
		{"missing sources", func(a *api.API) { a.DataSources = api.DataSources{} }, "data_sources: attributes"},
		{"missing attributes source", func(a *api.API) { a.DataSources.Attributes = api.AttributesSource{} }, "attributes: namespace"},
		{"missing namespace", func(a *api.API) { a.DataSources.Attributes.Namespace = "" }, "namespace"},
		{"missing key", func(a *api.API) { a.DataSources.Attributes.Key = nil }, "key"},
		{"blank key part", func(a *api.API) {
			a.DataSources.Attributes.Key = api.KeyPath{"request", ""}
		}, "key[1]"},
		{"missing tenant field", func(a *api.API) { a.DataSources.Attributes.Tenant = "" }, "attributes: tenant"},
		{"blank tenant field", func(a *api.API) { a.DataSources.Attributes.Tenant = " " }, "attributes: tenant"},
		{"empty tenants", func(a *api.API) { a.Tenants = nil }, "at least one tenant"},
		{"missing tenant name", func(a *api.API) { a.Tenants[0].Name = "" }, "tenants[0]: name"},
		{"whitespace tenant", func(a *api.API) { a.Tenants[0].Name = " prod-west" }, "surrounding whitespace"},
		{"control in tenant", func(a *api.API) { a.Tenants[0].Name = "prod\nwest" }, "control characters"},
		{"duplicate tenants", func(a *api.API) { a.Tenants[1].Name = a.Tenants[0].Name }, "duplicate tenant name"},
		{"missing policy", func(a *api.API) { a.Tenants[0].Alertmanager = nil }, "alertmanager policy is required"},
		{"missing upstream", func(a *api.API) { a.Alertmanager.Upstream = "" }, "alertmanager: upstream"},
		{"relative upstream", func(a *api.API) { a.Alertmanager.Upstream = "/alertmanager" }, "alertmanager: upstream"},
		{"invalid upstream scheme", func(a *api.API) { a.Alertmanager.Upstream = "file:///tmp/backend" }, "alertmanager: upstream"},
		{"upstream credentials", func(a *api.API) { a.Alertmanager.Upstream = "http://user:dummy@localhost" }, "alertmanager: upstream"},
		{"upstream query", func(a *api.API) { a.Alertmanager.Upstream = "http://localhost/?query=value" }, "alertmanager: upstream"},
		{"upstream fragment", func(a *api.API) { a.Alertmanager.Upstream = "http://localhost/#fragment" }, "alertmanager: upstream"},
		{"empty labels", func(a *api.API) { a.Tenants[0].Alertmanager.Labels = nil }, "at least one label"},
		{"missing label name", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[0].Name = "" }, "labels[0]: name"},
		{"duplicate labels", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[1].Name = "tenant" }, "duplicate label name"},
		{"missing value", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[0].FromAttribute = "" }, "exactly one"},
		{"both values", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[0].Value = stringPointer("prod-west") }, "exactly one"},
		{"empty literal", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[2].Value = stringPointer("") }, "value must not be empty"},
		{"blank attribute reference", func(a *api.API) { a.Tenants[0].Alertmanager.Labels[0].FromAttribute = " " }, "from_attribute"},
		{"prometheus empty policies", func(a *api.API) { *a = load(t, "prometheus.yaml"); a.Tenants[0].Prometheus.Policies = nil }, "at least one policy"},
		{"prometheus empty matchers", func(a *api.API) { *a = load(t, "prometheus.yaml"); a.Tenants[0].Prometheus.Policies[0].Matchers = nil }, "at least one matcher"},
		{"prometheus duplicate names", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.Tenants[0].Prometheus.Policies[1].Name = "tenant-scope"
		}, "duplicate policy name"},
		{"prometheus invalid mode", func(a *api.API) { *a = load(t, "prometheus.yaml"); a.Tenants[0].Prometheus.Policies[0].Mode = "merge" }, "mode must be"},
		{"prometheus invalid label", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.Tenants[0].Prometheus.Policies[0].Matchers[0].Name = "bad-name"
		}, "valid Prometheus label name"},
		{"prometheus invalid regex", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.Tenants[0].Prometheus.Policies[2].Matchers[0].Value = stringPointer("[")
		}, "matchers[0]"},
		{"prometheus empty literal", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.Tenants[0].Prometheus.Policies[0].Matchers[0].Value = stringPointer("")
		}, ""},
		{"prometheus without upstream", func(a *api.API) { *a = load(t, "prometheus.yaml") }, ""},
		{"both APIs", func(a *api.API) {
			a.Tenants[0].Prometheus = load(t, "prometheus.yaml").Tenants[0].Prometheus
			a.DataSources.JWT = &api.JWTSource{Namespace: "verified"}
		}, ""},
		{"JWT-dependent policy without source", func(a *api.API) { *a = load(t, "prometheus.yaml"); a.DataSources.JWT = nil }, "without data_sources.jwt"},
		{"attribute-only policies without JWT", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.DataSources.JWT = nil
			a.Tenants[0].Prometheus.Policies = a.Tenants[0].Prometheus.Policies[:2]
		}, ""},
		{"policy names local to tenants", func(a *api.API) {
			*a = load(t, "prometheus.yaml")
			a.Tenants = append(a.Tenants, a.Tenants[0])
			a.Tenants[1].Name = "staging"
		}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := load(t)
			test.change(&config)
			err := config.Valid()
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Valid() = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDecodeRejectsInvalidYAML(t *testing.T) {
	valid := fixture(t)
	prometheus := fixture(t, "prometheus.yaml")
	changePrometheus := func(old, replacement string) string { return strings.Replace(prometheus, old, replacement, 1) }
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty", "", "is empty"},
		{"comments only", "# no configuration\n", "is empty"},
		{"null", "null\n", "nonempty string"},
		{"empty object", "{}\n", "data_sources: attributes"},
		{"syntax", "tenants: [\n", "decode API configuration"},
		{"extra document", valid + "\n---\n{}\n", "exactly one YAML document"},
		{"empty extra document", valid + "\n---\n", "exactly one YAML document"},
		{"malformed extra document", valid + "\n---\n[", "trailing YAML"},
		{"unknown root field", valid + "\nunknown: value\n", "field unknown"},
		{"unknown source field", strings.Replace(valid, "namespace: standalone.metadata", "namespace: standalone.metadata\n    unknown: value", 1), "field unknown"},
		{"old named sources", "data_sources:\n  tenant:\n    namespace: old\n    key: tenant_id\n", "field tenant"},
		{"old label source", strings.Replace(valid, "from_attribute: namespace", "from_source: caller_namespace", 1), "field from_source"},
		{"unknown tenant field", strings.Replace(valid, "- name: prod-west", "- name: prod-west\n    unknown: value", 1), "field unknown"},
		{"unknown global Alertmanager field", strings.Replace(valid, "\nalertmanager:\n", "\nalertmanager:\n  unknown: value\n", 1), "field unknown"},
		{"missing global Alertmanager config", strings.Replace(valid, "alertmanager:\n  upstream: http://alertmanager.invalid\n", "", 1), "alertmanager: upstream"},
		{"unknown policy field", strings.Replace(valid, "    alertmanager:", "    alertmanager:\n      unknown: value", 1), "field unknown"},
		{"tenant upstream", strings.Replace(valid, "    alertmanager:", "    alertmanager:\n      upstream: http://other.invalid", 1), "field upstream"},
		{"unknown label field", strings.Replace(valid, "value: production", "value: production\n          unknown: value", 1), "field unknown"},
		{"duplicate source", strings.Replace(valid, "data_sources:", "data_sources:\n  attributes: {}", 1), "already defined"},
		{"duplicate field", strings.Replace(valid, "value: production", "value: production\n          value: other", 1), "already defined"},
		{"numeric literal", strings.Replace(valid, "value: production", "value: 123", 1), "nonempty string"},
		{"Boolean literal", strings.Replace(valid, "value: production", "value: true", 1), "nonempty string"},
		{"null literal", strings.Replace(valid, "value: production", "value: null", 1), "nonempty string"},
		{"empty source alongside literal", strings.Replace(valid, "value: production", "value: production\n          from_attribute: ''", 1), "nonempty string"},
		{"numeric tenant", strings.Replace(valid, "name: prod-west", "name: 123", 1), "nonempty string"},
		{"numeric source namespace", strings.Replace(valid, "namespace: standalone.metadata", "namespace: 123", 1), "nonempty string"},
		{"numeric tenant field", strings.Replace(valid, "tenant: requested_tenant", "tenant: 123", 1), "nonempty string"},
		{"missing tenant field", strings.Replace(valid, "    tenant: requested_tenant\n", "", 1), "attributes: tenant"},
		{"null attributes", strings.Replace(valid, "  attributes:\n    namespace: standalone.metadata\n    key: [request, attributes]\n    tenant: requested_tenant", "  attributes: null", 1), "nonempty string"},
		{"no attribute value", strings.Replace(valid, "from_attribute: namespace", "from_attribute: ''", 1), "nonempty string"},
		{"prometheus duplicate names", changePrometheus("name: verified-reader", "name: tenant-scope"), "duplicate policy name"},
		{"prometheus empty name", changePrometheus("name: tenant-scope", "name: ''"), "nonempty string"},
		{"prometheus invalid mode", changePrometheus("mode: replace", "mode: merge"), "mode must be"},
		{"prometheus empty mode", changePrometheus("mode: replace", "mode: ''"), "nonempty string"},
		{"undeclared query", changePrometheus("match: 'true'", "match: 'query == \"up\"'"), "undeclared reference"},
		{"undeclared selector", changePrometheus("match: 'true'", "match: 'selector.name == \"tenant\"'"), "undeclared reference"},
		{"non-Boolean expression", changePrometheus("match: 'true'", "match: '42'"), "must return a Boolean"},
		{"YAML Boolean expression", changePrometheus("match: 'true'", "match: true"), "nonempty string"},
		{"prometheus invalid label", changePrometheus("name: tenant\n", "name: bad-name\n"), "valid Prometheus label name"},
		{"prometheus invalid operator", changePrometheus("operator: \"=\"", "operator: <>"), "operator must be"},
		{"prometheus absent operator", changePrometheus("              operator: \"=\"\n", ""), "operator must be"},
		{"prometheus invalid regex", changePrometheus("value: rep.*", "value: '['"), "matchers[0]"},
		{"prometheus absent source", changePrometheus("              value: prod-west\n", ""), "exactly one"},
		{"prometheus both sources", changePrometheus("value: prod-west", "value: prod-west\n              from_attribute: tenant_id"), "exactly one"},
		{"prometheus numeric value", changePrometheus("value: prod-west", "value: 42"), "nonempty string"},
		{"prometheus Boolean value", changePrometheus("value: prod-west", "value: false"), "nonempty string"},
		{"prometheus null value", changePrometheus("value: prod-west", "value: null"), "nonempty string"},
		{"prometheus empty attribute", changePrometheus("from_attribute: namespace", "from_attribute: ''"), "nonempty string"},
		{"empty JWT namespace", changePrometheus("namespace: envoy.filters.http.jwt_authn", "namespace: ''"), "nonempty string"},
		{"JWT without source", changePrometheus("  jwt:\n    namespace: envoy.filters.http.jwt_authn\n", ""), "without data_sources.jwt"},
		{"per-tenant sources", changePrometheus("    prometheus:", "    data_sources: {}\n    prometheus:"), "field data_sources"},
		{"prometheus upstream", changePrometheus("    prometheus:", "    prometheus:\n      upstream: http://localhost"), "field upstream"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config, err := api.Decode(strings.NewReader(test.input))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Decode() = %v, want %q", err, test.want)
			}
			if !reflect.DeepEqual(config, api.API{}) {
				t.Error("Decode returned a partial configuration on failure")
			}
		})
	}
}

func TestDecodePreservesQuotedStrings(t *testing.T) {
	input := strings.Replace(fixture(t), "value: production", `value: "123"`, 1)
	config, err := api.Decode(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if got := *config.Tenants[0].Alertmanager.Labels[2].Value; got != "123" {
		t.Errorf("literal = %q, want 123", got)
	}
}

func TestKeyPaths(t *testing.T) {
	for _, key := range []string{"42", "true", "null", "[]", "[claims, 42]", "[claims, true]", "[claims, '']", "{field: nested}", "' '", "[claims, ' spaced ']", `"a\nb"`} {
		t.Run(key, func(t *testing.T) {
			input := strings.Replace(fixture(t), "key: [request, attributes]", "key: "+key, 1)
			if _, err := api.Decode(strings.NewReader(input)); err == nil {
				t.Errorf("accepted invalid key %s", key)
			}
		})
	}
	for _, path := range []api.KeyPath{nil, {}, {""}, {"claims", " "}} {
		if _, err := yaml.Marshal(path); err == nil {
			t.Errorf("marshaled invalid key path %v", path)
		}
	}
}

func TestAttributeReferences(t *testing.T) {
	config := load(t)
	config.Tenants[0].Alertmanager.Labels[1].FromAttribute = "custom_caller_attribute"
	if err := config.Valid(); err != nil {
		t.Fatalf("attribute fields do not require source declarations: %v", err)
	}
}

func TestLiteralMetadataKey(t *testing.T) {
	input := strings.Replace(fixture(t), "key: [request, attributes]", "key: request.attributes", 1)
	config, err := api.Decode(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.DataSources.Attributes.Key, api.KeyPath{"request.attributes"}) {
		t.Errorf("dotted field names must remain literal: %v", config.DataSources.Attributes.Key)
	}
}

func TestDecodeReadError(t *testing.T) {
	want := errors.New("test read failure")
	if _, err := api.Decode(failingReader{err: want}); !errors.Is(err, want) {
		t.Errorf("Decode() = %v, want read error", err)
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func fixture(t *testing.T, files ...string) string {
	t.Helper()
	name := "api.yaml"
	if len(files) != 0 {
		name = files[0]
	}
	contents, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func load(t *testing.T, files ...string) api.API {
	t.Helper()
	config, err := api.Decode(strings.NewReader(fixture(t, files...)))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func stringPointer(value string) *string { return &value }
