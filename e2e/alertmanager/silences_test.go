//go:build integration

package alertmanager

import (
	"reflect"
	"testing"

	"github.com/go-openapi/strfmt"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testSilenceLifecycle(t *testing.T) {
	value := newSilence("owned silence",
		newMatcher("alertname", "High.*", true, true),
		newMatcher("tenant", ".*", true, true),
		newMatcher("namespace", "other", false, false),
		newMatcher("environment", "other", false, true),
	)
	value.Annotations = models.LabelSet{"ticket": "keep this"}
	id := postSilence(t, s.prod, value)
	stored := getSilence(t, s.direct, id)
	wantPolicyMatchers(t, stored.Matchers)
	if *stored.Comment != *value.Comment || *stored.CreatedBy != *value.CreatedBy || !reflect.DeepEqual(stored.Annotations, value.Annotations) || stored.EndsAt.String() != value.EndsAt.String() {
		t.Error("unrelated silence fields changed")
	}
	if len(stored.Matchers) != 4 || *stored.Matchers[0].Name != "alertname" || *stored.Matchers[0].Value != "High.*" || !*stored.Matchers[0].IsRegex {
		t.Error("unrelated matcher changed")
	}
	if actual := getSilence(t, s.prod, id); !reflect.DeepEqual(actual, stored) {
		t.Error("owned silence read differs from the backend")
	}
	s.Request(t, s.Proxy, "HEAD", "/api/v2/silence/"+id, s.prodToken, "").WantStatus(t, 405)

	update := &models.PostableSilence{ID: id, Silence: stored.Silence}
	update.Comment = pointer("updated silence")
	update.Matchers = append(models.Matchers(nil), stored.Matchers...)
	for i, matcher := range update.Matchers {
		if *matcher.Name == "tenant" {
			update.Matchers[i] = newMatcher("tenant", "staging", false, true)
		}
	}
	if updatedID := postSilence(t, s.prod, update); updatedID != id {
		t.Fatal("update did not retain the silence ID")
	}
	stored = getSilence(t, s.direct, id)
	wantPolicyMatchers(t, stored.Matchers)
	if *stored.Comment != "updated silence" {
		t.Error("authorized update did not reach Alertmanager")
	}
	_, err := s.prod.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(id)))
	noError(t, err)
	if stored = getSilence(t, s.direct, id); *stored.Status.State != "expired" {
		t.Error("authorized expiration did not reach Alertmanager")
	}
}

func (s *suite) testSilenceOwnership(t *testing.T) {
	ownedID := postSilence(t, s.prod, newSilence("ownership list"))
	foreignID := postSilence(t, s.staging, newSilence("foreign tenant"))
	otherID := postSilence(t, s.otherNamespace, newSilence("foreign namespace"))
	wrongEnvironmentID := postSilence(t, s.direct, newSilence("wrong environment",
		newMatcher("tenant", "prod-west", false, true),
		newMatcher("namespace", "payments", false, true),
		newMatcher("environment", "staging", false, true)))
	for _, test := range []struct{ name, id string }{
		{"foreign tenant", foreignID}, {"foreign namespace", otherID}, {"wrong environment", wrongEnvironmentID},
		{"regex ownership", postSilence(t, s.direct, newSilence("regex ownership", newMatcher("tenant", "prod-west", true, true), newMatcher("namespace", "payments", false, true), newMatcher("environment", "production", false, true)))},
		{"negative ownership", postSilence(t, s.direct, newSilence("negative ownership", newMatcher("tenant", "prod-west", false, false), newMatcher("namespace", "payments", false, true), newMatcher("environment", "production", false, true)))},
		{"missing label", postSilence(t, s.direct, newSilence("missing label", newMatcher("tenant", "prod-west", false, true), newMatcher("namespace", "payments", false, true)))},
		{"not found", "00000000-0000-4000-8000-000000000000"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var before *models.GettableSilence
			if test.name != "not found" {
				before = getSilence(t, s.direct, test.id)
			}
			_, err := s.prod.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(test.id)))
			wantErrorStatus(t, err, 404)
			_, err = s.prod.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(strfmt.UUID(test.id)))
			wantErrorStatus(t, err, 404)
			update := newSilence("unauthorized update")
			update.ID = test.id
			_, err = s.prod.Silence.PostSilences(silence.NewPostSilencesParamsWithContext(t.Context()).WithSilence(update))
			wantErrorStatus(t, err, 404)
			s.Request(t, s.Proxy, "HEAD", "/api/v2/silence/"+test.id, s.prodToken, "").WantStatus(t, 404)
			if before != nil && !reflect.DeepEqual(getSilence(t, s.direct, test.id), before) {
				t.Error("denied operation changed a stored silence")
			}
		})
	}
	seenOwned := false
	for _, value := range getSilences(t, s.prod, `tenant=~".*"`, `namespace=~".*"`, `environment=~".*"`) {
		if *value.ID == foreignID || *value.ID == otherID || *value.ID == wrongEnvironmentID {
			t.Error("silence list leaked another scope")
		}
		seenOwned = seenOwned || *value.ID == ownedID
	}
	if !seenOwned {
		t.Error("silence list omitted the owned silence")
	}
}

func wantPolicyMatchers(t *testing.T, matchers models.Matchers) {
	t.Helper()
	for name, value := range map[string]string{"tenant": "prod-west", "namespace": "payments", "environment": "production"} {
		count := 0
		for _, matcher := range matchers {
			if *matcher.Name != name {
				continue
			}
			count++
			if *matcher.Value != value || *matcher.IsRegex || matcher.IsEqual == nil || !*matcher.IsEqual {
				t.Errorf("matcher %q is not the required equality constraint", name)
			}
		}
		if count != 1 {
			t.Errorf("got %d matchers for %q, want 1", count, name)
		}
	}
}
