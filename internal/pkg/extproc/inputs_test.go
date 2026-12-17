package extproc

import (
	"reflect"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
	"obs-transform/pkg/api"
)

func object(t *testing.T, value map[string]any) *structpb.Struct {
	t.Helper()
	result, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestStructuredInputs(t *testing.T) {
	config := processorConfig()
	config.JWT = &api.JWTSource{Namespace: "verified.jwt"}
	request := requestHeaders(t)
	attributes(request).Fields["organization"] = structpb.NewStructValue(object(t, map[string]any{"id": "platform"}))
	attributes(request).Fields["service.name"] = structpb.NewStringValue("metrics")
	for _, provider := range []string{"internal", "partner"} {
		payload := map[string]any{"iss": provider, "realm_access": map[string]any{"roles": []any{"reader"}}, "admin": true}
		request.MetadataContext.FilterMetadata["verified.jwt"] = object(t, map[string]any{provider: payload})
		request.Attributes = map[string]*structpb.Struct{"envoy.filters.http.ext_proc": object(t, map[string]any{
			"request.method": "GET", "request.url_path": "/metrics/api/v1/query", "request.host": "metrics.example.com",
			"connection.requested_server_name": "metrics.example.com", "connection.mtls": true,
			"source.address": "192.0.2.10:1234", "source.port": 1234,
		})}
		tenant, inputs := resolveInputs(config, request)
		if tenant != "prod-west" || inputs.JWTError != nil || !reflect.DeepEqual(inputs.JWT, payload) {
			t.Fatalf("tenant or JWT adaptation failed: %s, %v", tenant, inputs.JWTError)
		}
		if _, exposed := inputs.JWT[provider]; exposed {
			t.Fatal("provider key exposed")
		}
		if !reflect.DeepEqual(inputs.Attributes["organization"], map[string]any{"id": "platform"}) || inputs.Attributes["service.name"] != "metrics" {
			t.Fatal("attribute shape changed")
		}
		if _, ok := inputs.Attribute("organization"); ok {
			t.Fatal("nested object treated as string")
		}
		if inputs.Envoy["request"].(map[string]any)["url_path"] != "/metrics/api/v1/query" || inputs.Envoy["connection"].(map[string]any)["requested_server_name"] != "metrics.example.com" || inputs.Envoy["source"].(map[string]any)["port"] != float64(1234) {
			t.Fatal("native property shape or type changed")
		}
	}
}

func TestVerifiedPayloadValidation(t *testing.T) {
	for _, test := range []struct {
		name      string
		namespace *structpb.Struct
		invalid   bool
	}{
		{"absent", nil, false}, {"empty", object(t, map[string]any{}), false},
		{"empty payload", object(t, map[string]any{"provider": map[string]any{}}), false},
		{"scalar", object(t, map[string]any{"provider": "bad"}), true},
		{"null", object(t, map[string]any{"provider": nil}), true},
		{"list", object(t, map[string]any{"provider": []any{}}), true},
		{"two payloads", object(t, map[string]any{"one": map[string]any{}, "two": map[string]any{}}), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := verifiedPayload(test.namespace)
			if (err != nil) != test.invalid {
				t.Fatalf("validation = %v", err)
			}
		})
	}
	_, inputs := resolveInputs(processorConfig(), requestHeaders(t))
	if len(inputs.JWT) != 0 || len(inputs.Envoy) != 0 {
		t.Fatal("absent inputs must be empty objects")
	}
}
