package playground

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/models"
)

// NewBrowser uses a private cookie jar and trusts only the playground certificate.
// dialAddress lets container tests keep public hostnames with dynamic host ports.
func NewBrowser(certificate []byte, dialAddress string) (*http.Client, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		return nil, errors.New("invalid playground certificate")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if host != "prod-west.127.0.0.1.nip.io" && host != "staging.127.0.0.1.nip.io" && host != "auth.127.0.0.1.nip.io" {
				return nil, errors.New("request outside the playground")
			}
			if dialAddress == "" {
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			}
			return dialer.DialContext(ctx, network, dialAddress)
		},
	}
	return &http.Client{Transport: transport, Jar: jar, Timeout: 15 * time.Second}, nil
}

func API(client *http.Client, tenant Tenant) *amclient.AlertmanagerAPI {
	transport := httptransport.NewWithClient(tenant.Authority, "/api/v2", []string{"https"}, client)
	transport.Debug = false
	return amclient.New(transport, strfmt.Default)
}

// Login follows the same redirects and form submission as the mock login page.
func Login(ctx context.Context, client *http.Client, tenant Tenant) (int, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", tenant.URL+"/", nil)
	if err != nil {
		return 0, err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, requestError(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.Request.URL.Host == tenant.Authority {
		return response.StatusCode, nil
	}
	if response.StatusCode != http.StatusOK || response.Request.URL.Hostname() != "auth.127.0.0.1.nip.io" {
		return response.StatusCode, errors.New("mock login page was not reached")
	}
	form := url.Values{"username": {tenant.Username}}
	request, err = http.NewRequestWithContext(ctx, "POST", response.Request.URL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err = client.Do(request)
	if err != nil {
		return 0, requestError(err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode == http.StatusOK && response.Request.URL.Host != tenant.Authority {
		return response.StatusCode, errors.New("login did not return to the tenant")
	}
	return response.StatusCode, nil
}

// Seed writes sample alerts through each tenant's authenticated gateway.
func Seed(ctx context.Context, config Config, certificate []byte, dialAddress string) error {
	for _, tenant := range config.Tenants {
		client, err := NewBrowser(certificate, dialAddress)
		if err != nil {
			return err
		}
		err = seedTenant(ctx, client, tenant)
		client.CloseIdleConnections()
		if err != nil {
			return fmt.Errorf("seed %s: %w", tenant.Name, err)
		}
	}
	return nil
}

func seedTenant(ctx context.Context, client *http.Client, tenant Tenant) error {
	status, err := Login(ctx, client, tenant)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("login returned HTTP %d", status)
	}
	var alerts models.PostableAlerts
	for _, name := range []string{"HighErrorRate", "DiskSpaceLow"} {
		alerts = append(alerts, &models.PostableAlert{
			Alert:       models.Alert{Labels: models.LabelSet{"alertname": name, "severity": "warning", "tenant": "replace-me"}},
			Annotations: models.LabelSet{"summary": "Sample " + name + " alert for " + tenant.Name},
			StartsAt:    strfmt.DateTime(time.Now().Add(-5 * time.Minute).UTC()),
			EndsAt:      strfmt.DateTime(time.Now().Add(24 * time.Hour).UTC()),
		})
	}
	_, err = API(client, tenant).Alert.PostAlerts(alert.NewPostAlertsParamsWithContext(ctx).WithAlerts(alerts))
	return err
}

// Wait retries discovery while Compose starts the mock issuer.
func Wait(ctx context.Context, client *http.Client, config Config) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		request, err := http.NewRequestWithContext(ctx, "GET", config.AuthURL+"/.well-known/openid-configuration", nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("playground issuer did not become ready: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func requestError(err error) error {
	var urlError *url.Error
	if errors.As(err, &urlError) {
		return fmt.Errorf("playground request failed: %w", urlError.Err)
	}
	return err
}
