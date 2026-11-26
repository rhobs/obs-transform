//go:build integration

package alertmanager

import (
	"reflect"
	"testing"
	"time"

	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/prometheus/alertmanager/api/v2/client/alertgroup"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testAlertLabels(t *testing.T) {
	first := newAlert("LabelsFirst")
	first.Labels["tenant"] = "staging"
	first.Labels["namespace"] = "other"
	first.Labels["environment"] = "other"
	first.Labels["severity"] = "critical"
	first.Annotations = models.LabelSet{"summary": "preserve this"}
	first.GeneratorURL = "https://example.invalid/alerts/1"
	second := newAlert("LabelsSecond")
	postAlerts(t, s.prod, first, second)
	alerts := getAlerts(t, s.direct, `alertname=~"Labels(First|Second)"`)
	wantNames(t, alerts, "LabelsFirst", "LabelsSecond")
	for _, value := range alerts {
		if value.Labels["tenant"] != "prod-west" || value.Labels["namespace"] != "payments" || value.Labels["environment"] != "production" {
			t.Errorf("incorrect stored policy labels: %v", value.Labels)
		}
		if value.Labels["alertname"] == "LabelsFirst" {
			if value.Labels["severity"] != "critical" || !reflect.DeepEqual(value.Annotations, first.Annotations) || value.GeneratorURL != first.GeneratorURL || value.EndsAt.String() != first.EndsAt.String() {
				t.Error("unrelated alert fields changed")
			}
		}
	}
}

func (s *suite) testAlertIsolation(t *testing.T) {
	identities := []struct {
		name, tenant, namespace, environment string
		client                               *amclient.AlertmanagerAPI
	}{
		{"ProdOnly", "prod-west", "payments", "production", s.prod},
		{"StagingOnly", "staging", "payments", "staging", s.staging},
		{"OtherNamespaceOnly", "prod-west", "other", "production", s.otherNamespace},
	}
	for _, identity := range identities {
		value := newAlert(identity.name)
		value.Labels["e2e_case"] = "isolation"
		value.Labels["tenant"] = "attacker"
		value.Labels["namespace"] = "attacker"
		postAlerts(t, identity.client, value)
	}
	wantNames(t, getAlerts(t, s.direct, `e2e_case="isolation"`), "ProdOnly", "StagingOnly", "OtherNamespaceOnly")
	for _, identity := range identities {
		t.Run(identity.name, func(t *testing.T) {
			filters := []string{`e2e_case="isolation"`, `tenant!="prod-west"`, `tenant=~".*"`, `namespace="attacker"`, `environment="attacker"`}
			alerts := getAlerts(t, identity.client, filters...)
			wantNames(t, alerts, identity.name)
			if alerts[0].Labels["tenant"] != identity.tenant || alerts[0].Labels["namespace"] != identity.namespace || alerts[0].Labels["environment"] != identity.environment {
				t.Error("response leaked another policy scope")
			}
			wantNames(t, getAlerts(t, identity.client, `e2e_case="isolation"`, `alertname="NotPresent"`))
			eventually(t, func() bool {
				result, err := identity.client.Alertgroup.GetAlertGroups(alertgroup.NewGetAlertGroupsParamsWithContext(t.Context()).WithFilter(filters))
				noError(t, err)
				if len(result.Payload) == 0 {
					return false
				}
				if len(result.Payload) != 1 {
					t.Fatalf("got %d groups, want 1", len(result.Payload))
				}
				wantNames(t, result.Payload[0].Alerts, identity.name)
				return true
			})
		})
	}
	spoofed := s.api(t, s.Proxy, s.prodToken, "X-Tenant-Id", "staging", "X-Namespace", "other")
	wantNames(t, getAlerts(t, spoofed, `e2e_case="isolation"`), "ProdOnly")
}

func eventually(t *testing.T, condition func() bool) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-timer.C:
			t.Fatal("Alertmanager did not reach the expected state")
		case <-ticker.C:
		}
	}
}
