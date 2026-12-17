package api_test

import (
	"bytes"
	"os"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"obs-transform/pkg/api"
)

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"api.yaml", "prometheus.yaml", "loki.yaml"} {
		contents, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(contents)
	}
	for _, seed := range []string{"", "{}", "tenants: []", "---\n---", "tenants: &tenants [*tenants]"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, contents []byte) {
		if len(contents) > 64<<10 {
			t.Skip()
		}
		config, err := api.Decode(bytes.NewReader(contents))
		if err != nil {
			if !reflect.DeepEqual(config, api.API{}) {
				t.Fatal("invalid configuration returned a partial policy")
			}
			return
		}
		encoded, err := yaml.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		roundTrip, err := api.Decode(bytes.NewReader(encoded))
		if err != nil || !reflect.DeepEqual(config, roundTrip) {
			t.Fatalf("configuration changed after round trip: %v", err)
		}
	})
}
