//go:build integration

package e2e

import "testing"

func TestE2E(t *testing.T) {
	s := startSuite(t)
	s.prodToken = s.token(t, "prod")
	s.prod = s.api(t, s.proxy, s.prodToken)
	s.staging = s.api(t, s.proxy, s.token(t, "staging"))
	s.otherNamespace = s.api(t, s.proxy, s.token(t, "other-namespace"))
	s.direct = s.api(t, s.backend, "")

	t.Run("authentication", s.testAuthentication)
	t.Run("alert labels", s.testAlertLabels)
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
