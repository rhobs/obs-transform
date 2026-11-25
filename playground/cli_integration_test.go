//go:build integration

package playground

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
)

func checkCLI(t *testing.T, client *http.Client, config Config) {
	t.Helper()
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, tenant := range config.Tenants {
		t.Run(tenant.Name, func(t *testing.T) {
			// Request only disposable identities from the local mock issuer.
			form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"playground"}, "subject": {tenant.Username}, "scope": {"openid"}}
			req, err := http.NewRequestWithContext(t.Context(), "POST", config.AuthURL+"/token", strings.NewReader(form.Encode()))
			check(t, err)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.SetBasicAuth("playground", "playground")
			response, err := client.Do(req)
			check(t, requestError(err))
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != 200 {
				t.Fatalf("mock token endpoint returned HTTP %d", response.StatusCode)
			}
			var token struct {
				AccessToken string `json:"access_token"`
			}
			check(t, json.NewDecoder(response.Body).Decode(&token))
			if token.AccessToken == "" {
				t.Fatal("mock issuer did not return an access token")
			}
			api := API(client, tenant)
			api.Transport.(*httptransport.Runtime).DefaultAuthentication = httptransport.BearerToken(token.AccessToken)
			alerts, err := api.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
			check(t, err)
			if len(alerts.Payload) != 2 {
				t.Fatalf("CLI received %d alerts, want 2", len(alerts.Payload))
			}
			for _, alert := range alerts.Payload {
				if alert.Labels["tenant"] != tenant.Name {
					t.Error("CLI received another tenant's alert")
				}
			}
			start, end := strfmt.DateTime(time.Now()), strfmt.DateTime(time.Now().Add(time.Hour))
			comment, author := "CLI silence", "cli-test"
			created, err := api.Silence.PostSilences(silence.NewPostSilencesParamsWithContext(t.Context()).WithSilence(&models.PostableSilence{Silence: models.Silence{
				StartsAt: &start, EndsAt: &end, Comment: &comment, CreatedBy: &author, Matchers: models.Matchers{},
			}}))
			check(t, err)
			id := strfmt.UUID(created.Payload.SilenceID)
			_, err = api.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(t.Context()).WithSilenceID(id))
			check(t, err)
			_, err = api.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(id))
			check(t, err)
			for _, other := range config.Tenants {
				if other.Name == tenant.Name {
					continue
				}
				wrongTenant := API(client, other)
				wrongTenant.Transport.(*httptransport.Runtime).DefaultAuthentication = httptransport.BearerToken(token.AccessToken)
				_, err = wrongTenant.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
				var status interface{ IsCode(int) bool }
				if !errors.As(err, &status) || !status.IsCode(403) {
					t.Error("CLI token was not rejected on another tenant's hostname")
				}
			}
		})
	}
	for _, authorization := range []string{"", "Bearer invalid"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", config.Tenants[0].URL+"/api/v2/alerts", nil)
		check(t, err)
		req.Header.Set("Authorization", authorization)
		response, err := client.Do(req)
		check(t, requestError(err))
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != 401 {
			t.Errorf("missing or invalid CLI token returned HTTP %d", response.StatusCode)
		}
	}
}
