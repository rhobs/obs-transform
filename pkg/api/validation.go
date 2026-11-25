package api

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode"
)

// Valid checks the attribute source and tenant policies.
func (a API) Valid() error {
	if err := a.DataSources.Valid(); err != nil {
		return fmt.Errorf("data_sources: %w", err)
	}
	if err := a.Alertmanager.Valid(); err != nil {
		return fmt.Errorf("alertmanager: %w", err)
	}
	if len(a.Tenants) == 0 {
		return errors.New("tenants must contain at least one tenant")
	}
	seen := make(map[string]bool, len(a.Tenants))
	for i, tenant := range a.Tenants {
		if err := tenant.Valid(); err != nil {
			return fmt.Errorf("tenants[%d]: %w", i, err)
		}
		if seen[tenant.Name] {
			return fmt.Errorf("tenants[%d]: duplicate tenant name %q", i, tenant.Name)
		}
		seen[tenant.Name] = true
	}
	return nil
}

func (d DataSources) Valid() error {
	if err := d.Attributes.Valid(); err != nil {
		return fmt.Errorf("attributes: %w", err)
	}
	return nil
}

func (s AttributesSource) Valid() error {
	if err := required("namespace", s.Namespace); err != nil {
		return err
	}
	if err := s.Key.Valid(); err != nil {
		return err
	}
	return required("tenant", s.Tenant)
}

func (t Tenant) Valid() error {
	if err := required("name", t.Name); err != nil {
		return err
	}
	if t.Alertmanager == nil {
		return errors.New("alertmanager policy is required")
	}
	if err := t.Alertmanager.Valid(); err != nil {
		return fmt.Errorf("alertmanager: %w", err)
	}
	return nil
}

func (c AlertmanagerConfig) Valid() error {
	if err := required("upstream", c.Upstream); err != nil {
		return err
	}
	upstream, err := url.Parse(c.Upstream)
	if err != nil || (upstream.Scheme != "http" && upstream.Scheme != "https") || upstream.Host == "" ||
		upstream.User != nil || upstream.RawQuery != "" || upstream.ForceQuery || upstream.Fragment != "" || upstream.Opaque != "" {
		return errors.New("upstream must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	return nil
}

func (p AlertmanagerPolicy) Valid() error {
	if p.PathPrefixes != nil && len(p.PathPrefixes) == 0 {
		return errors.New("path_prefixes must contain at least one prefix")
	}
	prefixes := make(map[string]bool, len(p.PathPrefixes))
	for i, prefix := range p.PathPrefixes {
		if prefix != "" {
			if err := required("prefix", prefix); err != nil {
				return fmt.Errorf("path_prefixes[%d]: %w", i, err)
			}
			if !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") ||
				path.Clean(prefix) != prefix || strings.ContainsAny(prefix, "\\%?#") ||
				strings.IndexFunc(prefix, unicode.IsSpace) >= 0 {
				return fmt.Errorf("path_prefixes[%d]: expected a literal absolute path without trailing slash, dot segments, escaping, whitespace, query, or fragment; use an empty string for the root mount", i)
			}
		}
		if prefixes[prefix] {
			return fmt.Errorf("path_prefixes[%d]: duplicate prefix %q", i, prefix)
		}
		prefixes[prefix] = true
	}
	if len(p.Labels) == 0 {
		return errors.New("labels must contain at least one label")
	}
	seen := make(map[string]bool, len(p.Labels))
	for i, label := range p.Labels {
		if err := label.Valid(); err != nil {
			return fmt.Errorf("labels[%d]: %w", i, err)
		}
		if seen[label.Name] {
			return fmt.Errorf("labels[%d]: duplicate label name %q", i, label.Name)
		}
		seen[label.Name] = true
	}
	return nil
}

func (l LabelBinding) Valid() error {
	if err := required("name", l.Name); err != nil {
		return err
	}
	if (l.Value != nil) == (l.FromAttribute != "") {
		return errors.New("exactly one of value or from_attribute is required")
	}
	if l.Value != nil {
		if *l.Value == "" {
			return errors.New("value must not be empty")
		}
		return nil
	}
	return required("from_attribute", l.FromAttribute)
}

func required(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%s must not have surrounding whitespace", field)
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return fmt.Errorf("%s must not contain control characters", field)
		}
	}
	return nil
}
