// Package api defines tenant policies for observability request processing.
package api

// API configures attribute inputs and tenant processing policies.
type API struct {
	DataSources  DataSources        `yaml:"data_sources"`
	Alertmanager AlertmanagerConfig `yaml:"alertmanager,omitempty"`
	Tenants      []Tenant           `yaml:"tenants"`
}

// AlertmanagerConfig supplies the shared backend for all tenant policies.
type AlertmanagerConfig struct {
	Upstream string `yaml:"upstream"`
}

// DataSources selects the metadata object used for request attributes.
type DataSources struct {
	Attributes AttributesSource `yaml:"attributes"`
	JWT        *JWTSource       `yaml:"jwt,omitempty"`
}

// JWTSource selects Envoy's verified payload namespace.
type JWTSource struct {
	Namespace string `yaml:"namespace"`
}

// AttributesSource selects an attributes object and its tenant field.
type AttributesSource struct {
	Namespace string  `yaml:"namespace"`
	Key       KeyPath `yaml:"key"`
	Tenant    string  `yaml:"tenant"`
}

// Tenant contains the processing policies for one exact tenant name.
type Tenant struct {
	Name         string         `yaml:"name"`
	Alertmanager *BackendPolicy `yaml:"alertmanager,omitempty"`
	Prometheus   *BackendPolicy `yaml:"prometheus,omitempty"`
	Loki         *BackendPolicy `yaml:"loki,omitempty"`
}

// BackendPolicy applies an ordered pipeline to supported API operations.
type BackendPolicy struct {
	PathPrefixes []string `yaml:"path_prefixes,omitempty"`
	Policies     []Policy `yaml:"policies"`
}

type Policy struct {
	Name     string           `yaml:"name"`
	Match    string           `yaml:"match"`
	Mode     string           `yaml:"mode,omitempty"`
	Matchers []MatcherBinding `yaml:"matchers"`
}

// MatcherBinding retains repeated names and native Prometheus operators.
type MatcherBinding struct {
	Name          string  `yaml:"name"`
	Operator      string  `yaml:"operator"`
	Value         *string `yaml:"value,omitempty"`
	FromAttribute string  `yaml:"from_attribute,omitempty"`
}
