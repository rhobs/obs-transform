package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// Decode reads and validates exactly one strict YAML configuration document.
func Decode(reader io.Reader) (API, error) {
	contents, err := io.ReadAll(reader)
	if err != nil {
		return API{}, fmt.Errorf("read API configuration: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	decoder.KnownFields(true)
	var config API
	if err := decoder.Decode(&config); err != nil {
		if errors.Is(err, io.EOF) {
			return API{}, errors.New("API configuration is empty")
		}
		return API{}, fmt.Errorf("decode API configuration: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return API{}, errors.New("API configuration must contain exactly one YAML document")
	} else if !errors.Is(err, io.EOF) {
		return API{}, fmt.Errorf("decode trailing YAML: %w", err)
	}

	// yaml.v3 otherwise converts numeric and Boolean scalars into strings.
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return API{}, fmt.Errorf("decode YAML nodes: %w", err)
	}
	if err := stringScalars(&document, false); err != nil {
		return API{}, err
	}
	if err := config.Valid(); err != nil {
		return API{}, fmt.Errorf("invalid API configuration: %w", err)
	}
	return config, nil
}

func stringScalars(node *yaml.Node, allowEmpty bool) error {
	if node.Kind == yaml.ScalarNode && node.Tag != "!!merge" {
		if node.Tag != "!!str" || (node.Value == "" && !allowEmpty) {
			return fmt.Errorf("line %d: expected a nonempty string", node.Line)
		}
	}
	for i, child := range node.Content {
		emptyPrefix := node.Kind == yaml.MappingNode && i%2 == 1 &&
			node.Content[i-1].Value == "path_prefixes" && child.Kind == yaml.SequenceNode
		if err := stringScalars(child, allowEmpty || emptyPrefix); err != nil {
			return err
		}
	}
	return nil
}
