//go:build integration

package alertmanager

import (
	"testing"
	"time"

	"github.com/go-openapi/strfmt"
	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func pointer[T any](value T) *T { return &value }

func postAlerts(t *testing.T, client *amclient.AlertmanagerAPI, alerts ...*models.PostableAlert) {
	t.Helper()
	_, err := client.Alert.PostAlerts(alert.NewPostAlertsParamsWithContext(t.Context()).WithAlerts(alerts))
	noError(t, err)
}

func getAlerts(t *testing.T, client *amclient.AlertmanagerAPI, filters ...string) models.GettableAlerts {
	t.Helper()
	result, err := client.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()).WithFilter(filters))
	noError(t, err)
	return result.Payload
}

func newAlert(name string) *models.PostableAlert {
	return &models.PostableAlert{
		Alert:  models.Alert{Labels: models.LabelSet{"alertname": name}},
		EndsAt: strfmt.DateTime(time.Now().Add(time.Hour).UTC()),
	}
}

func newMatcher(name, value string, regex, equal bool) *models.Matcher {
	return &models.Matcher{Name: &name, Value: &value, IsRegex: &regex, IsEqual: &equal}
}

func newSilence(comment string, matchers ...*models.Matcher) *models.PostableSilence {
	if matchers == nil {
		matchers = []*models.Matcher{}
	}
	return &models.PostableSilence{Silence: models.Silence{
		Matchers: matchers, Comment: &comment, CreatedBy: pointer("e2e"),
		StartsAt: pointer(strfmt.DateTime(time.Now().Add(-time.Minute).UTC())),
		EndsAt:   pointer(strfmt.DateTime(time.Now().Add(time.Hour).UTC())),
	}}
}

func postSilence(t *testing.T, client *amclient.AlertmanagerAPI, value *models.PostableSilence) string {
	t.Helper()
	result, err := client.Silence.PostSilences(silence.NewPostSilencesParamsWithContext(t.Context()).WithSilence(value))
	noError(t, err)
	if result.Payload == nil || result.Payload.SilenceID == "" {
		t.Fatal("Alertmanager did not return a silence ID")
	}
	return result.Payload.SilenceID
}

func getSilence(t *testing.T, client *amclient.AlertmanagerAPI, id string) *models.GettableSilence {
	t.Helper()
	result, err := client.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(id)))
	noError(t, err)
	return result.Payload
}

func getSilences(t *testing.T, client *amclient.AlertmanagerAPI, filters ...string) models.GettableSilences {
	t.Helper()
	result, err := client.Silence.GetSilences(silence.NewGetSilencesParamsWithContext(t.Context()).WithFilter(filters))
	noError(t, err)
	return result.Payload
}

func wantNames(t *testing.T, alerts models.GettableAlerts, want ...string) {
	t.Helper()
	names := make(map[string]bool, len(alerts))
	for _, alert := range alerts {
		names[alert.Labels["alertname"]] = true
	}
	if len(alerts) != len(want) || len(names) != len(want) {
		t.Fatalf("alert names = %v, want %v", names, want)
	}
	for _, name := range want {
		if !names[name] {
			t.Errorf("missing alert %q", name)
		}
	}
}
