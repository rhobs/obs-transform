package api_test

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"obs_ext_proc/pkg/api"
)

func TestAlertmanagerPathPrefixes(t *testing.T) {
	for _, prefixes := range [][]string{nil, {""}, {"/alertmanager"}, {"", "/alertmanager"}, {"/alertmanager", "/alertmanager/nested"}} {
		config := load(t)
		config.Tenants[0].Alertmanager.PathPrefixes = prefixes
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
}

func TestAlertmanagerRejectsInvalidPrefixes(t *testing.T) {
	for _, prefixes := range [][]string{
		{}, {"", ""}, {"/alerts", "/alerts"}, {"alerts"}, {"/"}, {"/alerts/"},
		{"//alerts"}, {"/a//alerts"}, {"/a/./alerts"}, {"/a/../alerts"},
		{"/alerts?x=y"}, {"/alerts#section"}, {"/alerts?"}, {"/%61lerts"},
		{"/a\\alerts"}, {"/some alerts"}, {" /alerts"}, {"/alerts\n"}, {"/alerts\x00"},
		{"http://example.invalid/alerts"},
	} {
		config := load(t)
		config.Tenants[0].Alertmanager.PathPrefixes = prefixes
		if err := config.Valid(); err == nil || !strings.Contains(err.Error(), "path_prefixes") {
			t.Errorf("prefixes %q: got %v, want path_prefixes validation error", prefixes, err)
		}
	}
}

func TestAlertmanagerPrefixYAMLTypes(t *testing.T) {
	for _, value := range []string{`[""]`, `["", /alertmanager]`, `[/alertmanager]`, `[]`, `null`, `""`, `[/alerts, 42]`, `[/alerts, true]`, `[null]`, `[{}]`} {
		t.Run(value, func(t *testing.T) {
			input := strings.Replace(fixture(t), "    alertmanager:\n", "    alertmanager:\n      path_prefixes: "+value+"\n", 1)
			config, err := api.Decode(strings.NewReader(input))
			valid := value == `[""]` || value == `["", /alertmanager]` || value == `[/alertmanager]`
			if valid {
				if err != nil {
					t.Fatal(err)
				}
				if len(config.Tenants[0].Alertmanager.PathPrefixes) == 0 {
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
}
