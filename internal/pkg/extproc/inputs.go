package extproc

import (
	"errors"
	"strings"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"obs-transform/internal/pkg/processor"
)

func resolveInputs(config Config, request *extprocv3.ProcessingRequest) (string, *processor.Inputs) {
	metadata := request.GetMetadataContext().GetFilterMetadata()
	attributes := metadata[config.Attributes.Namespace]
	for _, key := range config.Attributes.Key {
		attributes = attributes.GetFields()[key].GetStructValue()
	}
	inputs := &processor.Inputs{Attributes: attributes.AsMap(), JWT: map[string]any{}, Envoy: map[string]any{}}
	if config.JWT != nil {
		inputs.JWT, inputs.JWTError = verifiedPayload(metadata[config.JWT.Namespace])
	}
	// Envoy places selected dotted properties in the ext_proc filter's struct.
	for key, value := range request.GetAttributes()["envoy.filters.http.ext_proc"].GetFields() {
		group, name, ok := strings.Cut(key, ".")
		if !ok {
			continue
		}
		object, _ := inputs.Envoy[group].(map[string]any)
		if object == nil {
			object = map[string]any{}
			inputs.Envoy[group] = object
		}
		object[name] = value.AsInterface()
	}
	tenant, _ := inputs.Attribute(config.Attributes.Tenant)
	return tenant, inputs
}

func verifiedPayload(namespace *structpb.Struct) (map[string]any, error) {
	if len(namespace.GetFields()) == 0 {
		return map[string]any{}, nil
	}
	if len(namespace.Fields) != 1 {
		return nil, errors.New("expected one verified JWT payload")
	}
	for _, value := range namespace.Fields {
		payload, ok := value.GetKind().(*structpb.Value_StructValue)
		if !ok || payload.StructValue == nil {
			return nil, errors.New("invalid verified JWT payload")
		}
		return payload.StructValue.AsMap(), nil
	}
	return map[string]any{}, nil
}
