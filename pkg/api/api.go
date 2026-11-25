// Package api defines tenant policies for observability request processing.
package api

// API configures attribute inputs and tenant processing policies.
type API struct {
	DataSources  DataSources        `yaml:"data_sources"`
	Alertmanager AlertmanagerConfig `yaml:"alertmanager"`
	Tenants      []Tenant           `yaml:"tenants"`
}

// AlertmanagerConfig supplies the shared backend for all tenant policies.
type AlertmanagerConfig struct {
	Upstream string `yaml:"upstream"`
}

// DataSources selects the metadata object used for request attributes.
type DataSources struct {
	Attributes AttributesSource `yaml:"attributes"`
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
