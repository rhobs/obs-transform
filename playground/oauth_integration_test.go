//go:build integration

package playground

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/api/v2/client/alert"
)

func checkStaleSessions(t *testing.T, browser func(*testing.T) *http.Client, config Config) {
	t.Helper()
	for _, tenant := range config.Tenants {
		t.Run(tenant.Name, func(t *testing.T) {
			for _, recovery := range []string{"tenant root", "signout after failed callback"} {
				t.Run(recovery, func(t *testing.T) {
					client := browser(t)
					origin, err := url.Parse(tenant.URL)
					check(t, err)
					var cookies []*http.Cookie
					for _, name := range []string{"BearerToken", "IdToken", "RefreshToken", "OauthHMAC", "CodeVerifier"} {
						cookies = append(cookies, &http.Cookie{Name: name, Value: "stale-demo-cookie", Path: "/", Secure: true})
					}
					cookies = append(cookies,
						&http.Cookie{Name: "OauthExpires", Value: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10), Path: "/", Secure: true},
						&http.Cookie{Name: "OauthNonce", Value: "dummy_nonce.dummy_hmac", Path: "/", Secure: true},
					)
					client.Jar.SetCookies(origin, cookies)
					if recovery == "signout after failed callback" {
						state, err := json.Marshal(map[string]string{"url": tenant.URL + "/", "csrf_token": "dummy_nonce.dummy_hmac", "flow_id": "old"})
						check(t, err)
						query := url.Values{"code": {"expired-demo-code"}, "state": {base64.URLEncoding.EncodeToString(state)}}
						response := request(t, client, "GET", tenant.URL+"/oauth2/callback?"+query.Encode())
						_ = response.Body.Close()
						if response.StatusCode != 401 {
							t.Fatalf("stale callback returned HTTP %d, want 401", response.StatusCode)
						}
						withoutRedirects := *client
						withoutRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
						response = request(t, &withoutRedirects, "GET", tenant.URL+"/signout")
						_ = response.Body.Close()
						if response.StatusCode != 302 || len(client.Jar.Cookies(origin)) != 0 {
							t.Fatal("signout did not clear the stale session and redirect")
						}
					}
					status, err := Login(t.Context(), client, tenant)
					check(t, err)
					if status != 200 {
						t.Fatalf("login with stale cookies returned HTTP %d", status)
					}
					_, err = API(client, tenant).Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(t.Context()))
					check(t, err)
				})
			}
		})
	}
}
