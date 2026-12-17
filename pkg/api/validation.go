package api

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"obs-transform/internal/pkg/expression"
)

// Valid checks the attribute source and tenant policies.
func (a API) Valid() error {
	if err := a.DataSources.Valid(); err != nil {
		return fmt.Errorf("data_sources: %w", err)
	}
	usesAlertmanager := a.Alertmanager.Upstream != ""
	for _, tenant := range a.Tenants {
		usesAlertmanager = usesAlertmanager || tenant.Alertmanager != nil
	}
	if err := a.Alertmanager.Valid(); usesAlertmanager && err != nil {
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
		var queryPolicies []QueryPolicy
		if tenant.Prometheus != nil {
			queryPolicies = append(queryPolicies, tenant.Prometheus.Policies...)
		}
		if tenant.Loki != nil {
			queryPolicies = append(queryPolicies, tenant.Loki.Policies...)
		}
		if a.DataSources.JWT == nil {
			for _, policy := range queryPolicies {
				program, err := expression.Compile(policy.Match)
				if err != nil {
					return err
				}
				if program.Uses("jwt") {
					return fmt.Errorf("tenants[%d]: policy %q references jwt without data_sources.jwt", i, policy.Name)
				}
			}
		}
	}
	return nil
}

func (d DataSources) Valid() error {
	if err := d.Attributes.Valid(); err != nil {
		return fmt.Errorf("attributes: %w", err)
	}
	if d.JWT != nil {
		if err := required("namespace", d.JWT.Namespace); err != nil {
			return fmt.Errorf("jwt: %w", err)
		}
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
	if t.Alertmanager == nil && t.Prometheus == nil && t.Loki == nil {
		return errors.New("a loki, prometheus or alertmanager policy is required")
	}
	if t.Alertmanager != nil {
		if err := t.Alertmanager.Valid(); err != nil {
			return fmt.Errorf("alertmanager: %w", err)
		}
	}
	if t.Prometheus != nil {
		if err := t.Prometheus.Valid(); err != nil {
			return fmt.Errorf("prometheus: %w", err)
		}
	}
	if t.Loki != nil {
		if err := t.Loki.Valid(); err != nil {
			return fmt.Errorf("loki: %w", err)
		}
	}
	if t.Prometheus != nil && t.Loki != nil {
		lokiPrefixes := t.Loki.PathPrefixes
		if lokiPrefixes == nil {
			lokiPrefixes = []string{""}
		}
		for _, lokiPrefix := range lokiPrefixes {
			for _, prometheusPrefix := range t.Prometheus.PathPrefixes {
				if prometheusPrefix == lokiPrefix+"/loki" {
					return fmt.Errorf("prometheus and loki query paths overlap at %q", prometheusPrefix+"/api/v1/query")
				}
			}
		}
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
	if err := validPrefixes(p.PathPrefixes); err != nil {
		return err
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

func validPrefixes(values []string) error {
	if values != nil && len(values) == 0 {
		return errors.New("path_prefixes must contain at least one prefix")
	}
	prefixes := make(map[string]bool, len(values))
	for i, prefix := range values {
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
	return nil
}

func (p PrometheusPolicy) Valid() error {
	if err := validPrefixes(p.PathPrefixes); err != nil {
		return err
	}
	if len(p.Policies) == 0 {
		return errors.New("policies must contain at least one policy")
	}
	names := make(map[string]bool)
	for i, policy := range p.Policies {
		if err := policy.Valid(); err != nil {
			return fmt.Errorf("policies[%d]: %w", i, err)
		}
		if names[policy.Name] {
			return fmt.Errorf("duplicate policy name %q", policy.Name)
		}
		names[policy.Name] = true
	}
	return nil
}

func (p LokiPolicy) Valid() error {
	return PrometheusPolicy(p).Valid()
}

func (p QueryPolicy) Valid() error {
	if err := required("name", p.Name); err != nil {
		return err
	}
	if _, err := expression.Compile(p.Match); err != nil {
		return fmt.Errorf("match: %w", err)
	}
	if p.Mode != "" && p.Mode != "append" && p.Mode != "replace" {
		return errors.New("mode must be append or replace")
	}
	if len(p.Matchers) == 0 {
		return errors.New("matchers must contain at least one matcher")
	}
	for i, matcher := range p.Matchers {
		if err := matcher.Valid(); err != nil {
			return fmt.Errorf("matchers[%d]: %w", i, err)
		}
	}
	return nil
}

func (m MatcherBinding) Valid() error {
	if !model.LabelName(m.Name).IsValidLegacy() {
		return errors.New("name must be a valid Prometheus label name")
	}
	if (m.Value != nil) == (m.FromAttribute != "") {
		return errors.New("exactly one of value or from_attribute is required")
	}
	if m.FromAttribute != "" {
		if err := required("from_attribute", m.FromAttribute); err != nil {
			return err
		}
	}
	_, err := m.Resolve("")
	return err
}

// Resolve constructs and validates a matcher without interpreting source text.
func (m MatcherBinding) Resolve(value string) (*labels.Matcher, error) {
	if m.Value != nil {
		value = *m.Value
	}
	if !utf8.ValidString(value) {
		return nil, errors.New("matcher value must be a UTF-8 string")
	}
	var operator labels.MatchType
	switch m.Operator {
	case "=":
		operator = labels.MatchEqual
	case "!=":
		operator = labels.MatchNotEqual
	case "=~":
		operator = labels.MatchRegexp
	case "!~":
		operator = labels.MatchNotRegexp
	default:
		return nil, errors.New("operator must be =, !=, =~, or !~")
	}
	return labels.NewMatcher(operator, m.Name, value)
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
