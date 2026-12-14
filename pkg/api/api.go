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
	Name         string              `yaml:"name"`
	Alertmanager *AlertmanagerPolicy `yaml:"alertmanager,omitempty"`
	Prometheus   *PrometheusPolicy   `yaml:"prometheus,omitempty"`
	Loki         *LokiPolicy         `yaml:"loki,omitempty"`
}

// PrometheusPolicy applies an ordered pipeline to supported query endpoints.
type PrometheusPolicy struct {
	PathPrefixes []string      `yaml:"path_prefixes,omitempty"`
	Policies     []QueryPolicy `yaml:"policies"`
}

// LokiPolicy applies an ordered pipeline to supported LogQL query endpoints.
type LokiPolicy PrometheusPolicy

type QueryPolicy struct {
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

// AlertmanagerPolicy configures mounts and label constraints.
type AlertmanagerPolicy struct {
	// Nil selects the root mount.
	PathPrefixes []string       `yaml:"path_prefixes,omitempty"`
	Labels       []LabelBinding `yaml:"labels"`
}

// LabelBinding uses either a literal value or a field in the attributes object.
type LabelBinding struct {
	Name          string  `yaml:"name"`
	Value         *string `yaml:"value,omitempty"`
	FromAttribute string  `yaml:"from_attribute,omitempty"`
}
