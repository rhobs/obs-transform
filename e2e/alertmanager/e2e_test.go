//go:build integration

package alertmanager

import "testing"

func TestAlertmanagerE2E(t *testing.T) {
	s := startSuite(t)
	s.prodToken = s.Token(t, "prod")
	s.prod = s.api(t, s.Proxy, s.prodToken)
	s.staging = s.api(t, s.Proxy, s.Token(t, "staging"))
	s.otherNamespace = s.api(t, s.Proxy, s.Token(t, "other-namespace"))
	s.direct = s.api(t, s.Backend, "")

	t.Run("authentication", s.testAuthentication)
	t.Run("alert labels", s.testAlertLabels)
	t.Run("conditional policies", s.testConditionalPolicies)
	t.Run("alert isolation and filters", s.testAlertIsolation)
	t.Run("silence lifecycle", s.testSilenceLifecycle)
	t.Run("silence ownership", s.testSilenceOwnership)
	t.Run("root and prefixed gateways", s.testPathPrefixes)
	t.Run("required attributes", s.testRequiredAttributes)
	t.Run("passthrough", s.testPassthrough)
	t.Run("request validation", s.testRequestValidation)
	t.Run("probes and metrics", s.testProbes)
	// These cases stop shared containers.
	t.Run("backend failure", s.testBackendFailure)
	t.Run("processor unavailable", s.testProcessorUnavailable)
}
