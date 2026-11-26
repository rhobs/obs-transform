//go:build integration

package alertmanager

import (
	"strings"
	"testing"

	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testRequestValidation(t *testing.T) {
	prefix, suffix := `[{"padding":"`, `"}]`
	for _, test := range []struct {
		name, path, body string
		headers          []string
		status           int
	}{
		{"invalid alert JSON", "/api/v2/alerts", "{", nil, 400},
		{"alert object", "/api/v2/alerts", "{}", nil, 400},
		{"null alerts", "/api/v2/alerts", "null", nil, 400},
		{"null alert entry", "/api/v2/alerts", "[null]", nil, 400},
		{"invalid labels", "/api/v2/alerts", `[{"labels":[]}]`, nil, 400},
		{"ambiguous labels", "/api/v2/alerts", `[{"Labels":{}}]`, nil, 400},
		{"atomic alert batch", "/api/v2/alerts", `[{"labels":{"alertname":"MustNotBeStored"}},null]`, nil, 400},
		{"empty body", "/api/v2/alerts", "", nil, 400},
		{"invalid UTF-8", "/api/v2/alerts", "[{\"labels\":{\"bad\":\"\xff\"}}]", nil, 400},
		{"text media type", "/api/v2/alerts", "[]", []string{"Content-Type", "text/plain"}, 415},
		{"missing media type", "/api/v2/alerts", "[]", []string{"Content-Type", ""}, 415},
		{"compressed body", "/api/v2/alerts", "[]", []string{"Content-Encoding", "gzip"}, 415},
		{"oversized body", "/api/v2/alerts", strings.Repeat(" ", 1<<20) + "[]", nil, 413},
		{"oversized transformation", "/api/v2/alerts", prefix + strings.Repeat("x", (1<<20)-len(prefix)-len(suffix)-1) + suffix, nil, 413},
		{"silence array", "/api/v2/silences", "[]", nil, 400},
		{"null matchers", "/api/v2/silences", `{"matchers":null}`, nil, 400},
		{"invalid matchers", "/api/v2/silences", `{"matchers":[null]}`, nil, 400},
		{"ambiguous matchers", "/api/v2/silences", `{"Matchers":[]}`, nil, 400},
		{"malformed silence ID", "/api/v2/silences", `{"id":"bad","matchers":[]}`, nil, 400},
		{"ambiguous silence ID", "/api/v2/silences", `{"ID":"11111111-1111-4111-8111-111111111111"}`, nil, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.Request(t, s.Proxy, "POST", test.path, s.prodToken, test.body, test.headers...).WantStatus(t, test.status)
		})
	}
	wantNames(t, getAlerts(t, s.direct, `alertname="MustNotBeStored"`))
	for _, filter := range []string{"invalid", `tenant=~"["`} {
		_, err := s.prod.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()).WithFilter([]string{filter}))
		wantErrorStatus(t, err, 400)
	}
	s.Request(t, s.Proxy, "GET", "/api/v2/alerts?filter=%ZZ", s.prodToken, "").WantStatus(t, 400)
	unbuffered := s.api(t, s.Unbuffered, s.prodToken)
	_, err := unbuffered.Alert.PostAlerts(alert.NewPostAlertsParamsWithContext(t.Context()).WithAlerts([]*models.PostableAlert{newAlert("UnbufferedRejected")}))
	wantErrorStatus(t, err, 500)
	wantNames(t, getAlerts(t, s.direct, `alertname="UnbufferedRejected"`))
	for _, path := range []string{"/api/v2/alerts", "/api/v2/alerts/groups", "/api/v2/silences"} {
		backend := s.Request(t, s.Backend, "HEAD", path, "", "")
		backend.WantStatus(t, 405)
		actual := s.Request(t, s.Proxy, "HEAD", path, s.prodToken, "")
		actual.WantStatus(t, backend.Status)
		if len(actual.Body) != 0 {
			t.Error("HEAD response contains a body")
		}
	}
}
