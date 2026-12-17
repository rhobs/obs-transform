//go:build integration

package alertmanager

import (
	"testing"

	"github.com/go-openapi/strfmt"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testConditionalPolicies(t *testing.T) {
	token := s.Token(t, "prod-reader")
	reader := s.api(t, s.Proxy, token)
	wantNames(t, getAlerts(t, reader), "LabelsFirst", "LabelsSecond")
	s.Request(t, s.Proxy, "POST", "/api/v2/alerts", token, `[{"labels":{"alertname":"RegexIsNotAValue"}}]`).WantStatus(t, 400)
	wantNames(t, getAlerts(t, s.direct, `alertname="RegexIsNotAValue"`))

	id := postSilence(t, reader, newSilence("conditional policy"))
	stored := getSilence(t, s.direct, id)
	found := false
	for _, matcher := range stored.Matchers {
		if matcher != nil && matcher.Name != nil && *matcher.Name == "alertname" &&
			matcher.Value != nil && *matcher.Value == "Labels.*" && matcher.IsRegex != nil && *matcher.IsRegex {
			found = true
		}
	}
	if !found {
		t.Fatal("conditional regex matcher was not stored")
	}
	getSilence(t, reader, id)
	stored.Comment = pointer("updated conditional policy")
	if updated := postSilence(t, reader, &models.PostableSilence{ID: id, Silence: stored.Silence}); updated != id {
		t.Fatal("conditional update changed the silence ID")
	}

	broader := postSilence(t, s.prod, newSilence("outside reader scope"))
	_, err := reader.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(broader)))
	wantErrorStatus(t, err, 404)

	emptyNamespace := s.api(t, s.Proxy, s.Token(t, "empty-namespace"))
	wantNames(t, getAlerts(t, emptyNamespace))
}
