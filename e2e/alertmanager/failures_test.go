//go:build integration

package alertmanager

import (
	"strings"
	"testing"

	"github.com/go-openapi/strfmt"
	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
)

func (s *suite) testProbes(t *testing.T) {
	postAlerts(t, s.prod, newAlert("MetricsProbe"))
	for _, path := range []string{"/livez", "/readyz", "/metrics"} {
		result := s.Request(t, s.Probes, "GET", path, "", "")
		result.WantStatus(t, 200)
		if path == "/metrics" && (!strings.Contains(string(result.Body), "go_goroutines ") || !strings.Contains(string(result.Body), `ext_proc_alertmanager_lookup_duration_seconds_count{outcome="owned"}`)) {
			t.Error("runtime or ownership lookup metrics are missing")
		}
	}
}

func (s *suite) testBackendFailure(t *testing.T) {
	id := postSilence(t, s.prod, newSilence("backend failure"))
	stop(t, s.alertmanager)
	_, err := s.prod.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(id)))
	wantErrorStatus(t, err, 502)
	_, err = s.prod.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(id)))
	wantErrorStatus(t, err, 502)
	update := newSilence("update")
	update.ID = id
	_, err = s.prod.Silence.PostSilences(silence.NewPostSilencesParamsWithContext(t.Context()).WithSilence(update))
	wantErrorStatus(t, err, 502)
}

func (s *suite) testProcessorUnavailable(t *testing.T) {
	stop(t, s.extproc)
	_, err := s.prod.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
	wantErrorStatus(t, err, 500)
}
