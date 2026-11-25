package api

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

// KeyPath is a field name or a path through nested metadata objects.
type KeyPath []string

// UnmarshalYAML accepts a string or a nonempty list of strings.
func (p *KeyPath) UnmarshalYAML(node *yaml.Node) error {
	var path KeyPath
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return errors.New("key must be a string or list of strings")
		}
		path = KeyPath{node.Value}
	case yaml.SequenceNode:
		for i, part := range node.Content {
			if part.Kind != yaml.ScalarNode || part.Tag != "!!str" {
				return fmt.Errorf("key[%d] must be a string", i)
			}
			path = append(path, part.Value)
		}
	default:
		return errors.New("key must be a string or list of strings")
	}
	if err := path.Valid(); err != nil {
		return err
	}
	*p = path
	return nil
}

// MarshalYAML writes one field as a string and nested fields as a list.
func (p KeyPath) MarshalYAML() (any, error) {
	if err := p.Valid(); err != nil {
		return nil, err
	}
	if len(p) == 1 {
		return p[0], nil
	}
	return []string(p), nil
}

// Valid checks each path component without splitting dotted field names.
func (p KeyPath) Valid() error {
	if len(p) == 0 {
		return errors.New("key must contain at least one field")
	}
	for i, part := range p {
		if err := required(fmt.Sprintf("key[%d]", i), part); err != nil {
			return err
		}
	}
	return nil
}
