//go:build integration

package alertmanager

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/client/general"
	"github.com/prometheus/alertmanager/api/v2/client/receiver"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func (s *suite) testAuthentication(t *testing.T) {
	parts := strings.Split(s.prodToken, ".")
	parts[1] = base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"http://oauth2:8080/e2e","aud":"obs-transform","tenant_id":"staging"}`))
	for _, test := range []struct {
		name, token string
		status      int
	}{
		{"missing token", "", 401},
		{"malformed token", "invalid", 401},
		{"tampered claims", strings.Join(parts, "."), 401},
		{"wrong audience", s.Token(t, "wrong-audience"), 403},
		{"wrong issuer", s.Token(t, "prod", "another-issuer:8080"), 401},
		{"expired token", s.Token(t, "expired"), 401},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := s.api(t, s.Proxy, test.token, "X-Tenant-Id", "prod-west", "X-Namespace", "payments")
			_, err := client.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
			wantErrorStatus(t, err, test.status)
			_, err = client.General.GetStatus(general.NewGetStatusParamsWithContext(t.Context()))
			wantErrorStatus(t, err, test.status)
		})
	}
	_, err := s.prod.General.GetStatus(general.NewGetStatusParamsWithContext(t.Context()))
	noError(t, err)
}

func (s *suite) testRequiredAttributes(t *testing.T) {
	for _, identity := range []string{"missing-namespace", "empty-namespace", "invalid-namespace"} {
		t.Run(identity, func(t *testing.T) {
			client := s.api(t, s.Proxy, s.Token(t, identity))
			_, err := client.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
			wantErrorStatus(t, err, 403)
			_, err = client.Alert.PostAlerts(alert.NewPostAlertsParamsWithContext(t.Context()).WithAlerts([]*models.PostableAlert{newAlert("RejectedAttributes")}))
			wantErrorStatus(t, err, 403)
			_, err = client.General.GetStatus(general.NewGetStatusParamsWithContext(t.Context()))
			noError(t, err)
			_, err = client.Receiver.GetReceivers(receiver.NewGetReceiversParamsWithContext(t.Context()))
			noError(t, err)
		})
	}
	wantNames(t, getAlerts(t, s.direct, `alertname="RejectedAttributes"`))
}

func (s *suite) testPassthrough(t *testing.T) {
	for _, identity := range []string{"unknown-tenant", "missing-tenant", "invalid-tenant"} {
		t.Run(identity, func(t *testing.T) {
			client := s.api(t, s.Proxy, s.Token(t, identity))
			name := "Passthrough-" + identity
			value := newAlert(name)
			value.Labels["tenant"] = "unchanged"
			value.Labels["namespace"] = "unchanged"
			postAlerts(t, client, value)
			alerts := getAlerts(t, s.direct, `alertname="`+name+`"`)
			wantNames(t, alerts, name)
			if !reflect.DeepEqual(alerts[0].Labels, value.Labels) {
				t.Error("unmatched tenant labels were changed")
			}
			wantNames(t, getAlerts(t, client, `alertname="`+name+`"`, `tenant="unchanged"`), name)
		})
	}
	for _, test := range []struct{ method, path string }{
		{"GET", "/api/v1/alerts"}, {"GET", "/ui/assets/app.js"},
		{"PUT", "/api/v2/alerts"}, {"PATCH", "/api/v2/silences"},
		{"POST", "/api/v2/unknown"}, {"DELETE", "/api/v2/silence/invalid"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			backend := s.Request(t, s.Backend, test.method, test.path, "", "")
			result := s.Request(t, s.Proxy, test.method, test.path, s.prodToken, "")
			result.WantStatus(t, backend.Status)
			if backend.Status == 405 {
				backend.Body = normalizeMethodError(t, backend.Body)
				result.Body = normalizeMethodError(t, result.Body)
			}
			if string(result.Body) != string(backend.Body) {
				t.Error("unmatched operation response differs from Alertmanager")
			}
		})
	}
}

func normalizeMethodError(t *testing.T, body []byte) []byte {
	t.Helper()
	var value map[string]json.RawMessage
	noError(t, json.Unmarshal(body, &value))
	var message string
	noError(t, json.Unmarshal(value["message"], &message))
	start, end := strings.LastIndex(message, "["), strings.LastIndex(message, "]")
	if start < 0 || end <= start {
		t.Fatal("Alertmanager method error did not include allowed methods")
	}
	// Alertmanager can enumerate allowed methods in a different order per reply.
	methods := strings.Split(message[start+1:end], ",")
	slices.Sort(methods)
	value["message"], _ = json.Marshal(message[:start+1] + strings.Join(methods, ",") + message[end:])
	canonical, err := json.Marshal(value)
	noError(t, err)
	return canonical
}
