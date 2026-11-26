//go:build integration

package alertmanager

import (
	"testing"

	"github.com/go-openapi/strfmt"
	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/prometheus/alertmanager/api/v2/client/alertgroup"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testPathPrefixes(t *testing.T) {
	cli := s.api(t, s.prefixed, s.prodToken)
	clients := []*amclient.AlertmanagerAPI{s.prod, cli}
	for i, client := range clients {
		name := []string{"RootMount", "PrefixedMount"}[i]
		value := newAlert(name)
		value.Labels["e2e_case"] = "mounts"
		value.Labels["tenant"] = "other"
		postAlerts(t, client, value)
	}
	foreignAlert := newAlert("ForeignMount")
	foreignAlert.Labels["e2e_case"] = "mounts"
	postAlerts(t, s.staging, foreignAlert)
	wantNames(t, getAlerts(t, s.direct, `e2e_case="mounts"`), "RootMount", "PrefixedMount", "ForeignMount")
	for _, client := range clients {
		alerts := getAlerts(t, client, `e2e_case="mounts"`, `tenant=~".*"`, `namespace="attacker"`)
		wantNames(t, alerts, "RootMount", "PrefixedMount")
		for _, value := range alerts {
			if value.Labels["tenant"] != "prod-west" || value.Labels["namespace"] != "payments" || value.Labels["environment"] != "production" {
				t.Error("a gateway returned alerts outside the shared policy scope")
			}
		}
		eventually(t, func() bool {
			groups, err := client.Alertgroup.GetAlertGroups(alertgroup.NewGetAlertGroupsParamsWithContext(t.Context()).WithFilter([]string{`e2e_case="mounts"`, `tenant=~".*"`}))
			noError(t, err)
			var values models.GettableAlerts
			for _, group := range groups.Payload {
				values = append(values, group.Alerts...)
			}
			if len(values) != 2 {
				return false
			}
			wantNames(t, values, "RootMount", "PrefixedMount")
			return true
		})
	}

	foreignID := postSilence(t, s.staging, newSilence("foreign mount silence"))
	for i, create := range clients {
		other := clients[1-i]
		id := postSilence(t, create, newSilence("cross-gateway lifecycle", newMatcher("alertname", "PrefixedMount", false, true)))
		stored := getSilence(t, other, id)
		wantPolicyMatchers(t, stored.Matchers)
		listed := getSilences(t, other, `tenant=~".*"`)
		found := false
		for _, value := range listed {
			if *value.ID == foreignID {
				t.Error("silence list leaked another tenant through a gateway")
			}
			found = found || *value.ID == id
		}
		if !found {
			t.Fatal("silence created through one gateway is missing through the other")
		}
		update := &models.PostableSilence{ID: id, Silence: stored.Silence}
		update.Comment = pointer("updated through the other gateway")
		if updatedID := postSilence(t, other, update); updatedID != id {
			t.Fatal("cross-gateway update changed the silence ID")
		}
		_, err := create.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(id)))
		noError(t, err)
		if *getSilence(t, other, id).Status.State != "expired" {
			t.Error("cross-gateway expiration did not reach the same backend")
		}
		_, err = create.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(foreignID)))
		wantErrorStatus(t, err, 404)
		_, err = create.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(foreignID)))
		wantErrorStatus(t, err, 404)
		update.ID = foreignID
		_, err = create.Silence.PostSilences(silence.NewPostSilencesParamsWithContext(t.Context()).WithSilence(update))
		wantErrorStatus(t, err, 404)
	}
	s.Request(t, s.prefixed, "POST", "/api/v2/alerts", s.prodToken, "{").WantStatus(t, 400)
	s.Request(t, s.prefixed, "GET", "/api/v2/silences?filter=invalid", s.prodToken, "").WantStatus(t, 400)
}
