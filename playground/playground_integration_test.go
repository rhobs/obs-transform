//go:build integration

package playground

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-openapi/strfmt"
	"github.com/moby/moby/api/types/container"
	"github.com/prometheus/alertmanager/api/v2/client/alert"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/alertmanager/api/v2/models"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

func TestPlayground(t *testing.T) {
	contents, err := os.ReadFile("compose.yaml")
	check(t, err)
	var compose struct {
		Services map[string]struct{ Image string } `yaml:"services"`
	}
	check(t, yaml.Unmarshal(contents, &compose))
	imageFor := func(service string) string {
		t.Helper()
		image := compose.Services[service].Image
		if image == "" {
			t.Fatalf("missing image for Compose service %q", service)
		}
		return image
	}
	config, err := NewConfig(8443)
	check(t, err)
	directory := t.TempDir()
	check(t, Prepare(directory, config))
	certificate, err := os.ReadFile(filepath.Join(directory, "tls.crt"))
	check(t, err)
	ctx := t.Context()
	nw, err := network.New(ctx)
	check(t, err)
	testcontainers.CleanupNetwork(t, nw)
	file := func(source, destination string) testcontainers.ContainerFile {
		mode := int64(0644)
		if strings.HasSuffix(source, ".key") || strings.HasSuffix(source, ".p12") || filepath.Base(source) == "envoy.yaml" {
			mode = 0600
		}
		return testcontainers.ContainerFile{HostFilePath: source, ContainerFilePath: destination, FileMode: mode}
	}
	run := func(alias, image string, opts ...testcontainers.ContainerCustomizer) *testcontainers.DockerContainer {
		t.Helper()
		result, err := testcontainers.Run(ctx, image, append(opts, network.WithNetwork([]string{alias}, nw))...)
		testcontainers.CleanupContainer(t, result)
		check(t, err)
		return result
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		t.Fatal("invalid generated certificate")
	}
	run("oauth2", imageFor("oauth2"),
		testcontainers.WithConfigModifier(func(config *container.Config) { config.User = "0:0" }),
		testcontainers.WithFiles(file(filepath.Join(directory, "oauth2.json"), "/etc/playground/oauth2.json"),
			file(filepath.Join(directory, "tls.p12"), "/etc/playground/tls.p12"), file("testdata/login.html", "/etc/mock-login.html")),
		testcontainers.WithEnv(map[string]string{"SERVER_PORT": "8443", "JSON_CONFIG_PATH": "/etc/playground/oauth2.json", "LOG_LEVEL": "warn"}),
		testcontainers.WithExposedPorts("8443/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/isalive").WithPort("8443/tcp").WithTLS(true, &tls.Config{RootCAs: roots, ServerName: "oauth2", MinVersion: tls.VersionTLS12}).WithStartupTimeout(2*time.Minute)),
	)
	run("alertmanager", imageFor("alertmanager"),
		testcontainers.WithFiles(file("testdata/alertmanager.yaml", "/etc/alertmanager/playground.yaml")),
		testcontainers.WithCmd("--config.file=/etc/alertmanager/playground.yaml", "--storage.path=/alertmanager", "--cluster.listen-address="),
		testcontainers.WithExposedPorts("9093/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/-/ready").WithPort("9093/tcp")),
	)
	image := os.Getenv("OBS_EXT_PROC_IMAGE")
	if image == "" {
		image = "obs-ext-proc:e2e"
	}
	run("extproc", image,
		testcontainers.WithFiles(file("testdata/api.yaml", "/api.yaml")),
		testcontainers.WithCmd("-api-config=/api.yaml", "-otlp-endpoint=http://envoy:4317"),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8080/tcp")),
	)
	jaeger := run("jaeger", imageFor("jaeger"),
		testcontainers.WithExposedPorts("16686/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/api/v3/services").WithPort("16686/tcp")),
	)
	var files []testcontainers.ContainerFile
	for _, name := range []string{"envoy.yaml", "tls.crt"} {
		files = append(files, file(filepath.Join(directory, name), "/etc/playground/"+name))
	}
	for _, host := range config.Hosts() {
		for _, name := range []string{host.Name + ".crt", host.Name + ".key", "server-" + host.Name + ".yaml"} {
			files = append(files, file(filepath.Join(directory, name), "/etc/playground/"+name))
		}
	}
	envoy := run("envoy", imageFor("envoy"),
		testcontainers.WithEnv(map[string]string{"ENVOY_UID": "0"}),
		testcontainers.WithFiles(files...),
		testcontainers.WithCmd("-c", "/etc/playground/envoy.yaml", "--concurrency", "2", "--log-level", "error"),
		testcontainers.WithExposedPorts("8443/tcp", "9901/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ready").WithPort("9901/tcp")),
	)
	address, err := envoy.PortEndpoint(ctx, "8443/tcp", "")
	check(t, err)
	collector, err := testcontainers.Run(ctx, imageFor("otel-collector"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			config.NetworkMode = container.NetworkMode("container:" + envoy.GetContainerID())
		}),
		testcontainers.WithFiles(file("testdata/otel-collector.yaml", "/etc/otelcol/config.yaml")),
		testcontainers.WithCmd("--config=/etc/otelcol/config.yaml"),
		testcontainers.WithWaitStrategy(wait.ForLog("Everything is ready. Begin running and processing data.")),
	)
	testcontainers.CleanupContainer(t, collector)
	check(t, err)
	t.Run("SNI certificates and ALPN", func(t *testing.T) {
		for _, host := range config.Hosts() {
			connection, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{
				RootCAs: roots, ServerName: host.Hostname, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"},
			}}).DialContext(t.Context(), "tcp", address)
			check(t, err)
			state := connection.(*tls.Conn).ConnectionState()
			_ = connection.Close()
			if state.NegotiatedProtocol != "h2" {
				t.Errorf("%s did not negotiate HTTP/2", host.Name)
			}
			for _, other := range config.Hosts() {
				if other.Name != host.Name && state.PeerCertificates[0].VerifyHostname(other.Hostname) == nil {
					t.Error("server certificate covers another playground hostname")
				}
			}
		}
	})
	check(t, Seed(ctx, config, certificate, address))
	browser := func(t *testing.T) *http.Client {
		t.Helper()
		client, err := NewBrowser(certificate, address)
		check(t, err)
		t.Cleanup(client.CloseIdleConnections)
		return client
	}
	client := browser(t)
	t.Run("stale session recovery", func(t *testing.T) {
		checkStaleSessions(t, browser, config)
	})
	for _, tenant := range config.Tenants {
		t.Run(tenant.Name, func(t *testing.T) {
			status, err := Login(ctx, client, tenant)
			check(t, err)
			if status != 200 {
				t.Fatalf("login returned HTTP %d", status)
			}
			response := request(t, client, "GET", tenant.URL+"/")
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != 200 {
				t.Fatalf("UI returned HTTP %d", response.StatusCode)
			}
			if response.ProtoMajor != 2 {
				t.Error("UI connection did not use HTTP/2")
			}
			page, err := html.Parse(response.Body)
			check(t, err)
			asset := scriptSource(page)
			base, err := url.Parse(tenant.URL + "/")
			check(t, err)
			assetURL, err := base.Parse(asset)
			check(t, err)
			if asset == "" || assetURL.Host != tenant.Authority || assetURL.Scheme != "https" {
				t.Fatal("UI did not reference a local JavaScript asset")
			}
			response = request(t, client, "GET", assetURL.String())
			_ = response.Body.Close()
			if response.StatusCode != 200 {
				t.Errorf("UI asset returned HTTP %d", response.StatusCode)
			}
			alerts, err := API(client, tenant).Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(ctx).WithFilter([]string{`tenant=~".*"`}))
			check(t, err)
			if len(alerts.Payload) != 2 {
				t.Fatalf("got %d alerts, want 2", len(alerts.Payload))
			}
			for _, alert := range alerts.Payload {
				if alert.Labels["tenant"] != tenant.Name || alert.Labels["namespace"] != "payments" {
					t.Error("UI API leaked another tenant's alert")
				}
			}
		})
	}
	t.Run("simultaneous tenant sessions", func(t *testing.T) {
		withoutRedirects := *client
		withoutRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		for range 2 {
			for _, tenant := range config.Tenants {
				for _, path := range []string{"/", "/api/v2/alerts"} {
					response := request(t, &withoutRedirects, "GET", tenant.URL+path)
					_ = response.Body.Close()
					if response.StatusCode != 200 {
						t.Errorf("%s%s returned HTTP %d with both sessions open", tenant.Name, path, response.StatusCode)
					}
				}
			}
		}
	})
	t.Run("traces reach Jaeger", func(t *testing.T) {
		endpoint, err := jaeger.PortEndpoint(ctx, "16686/tcp", "http")
		check(t, err)
		checkTraces(t, client, config.Tenants[0], endpoint)
	})
	t.Run("CLI bearer authentication", func(t *testing.T) {
		checkCLI(t, browser(t), config)
	})
	t.Run("SNI and authority must match", func(t *testing.T) {
		mismatched := browser(t)
		transport := mismatched.Transport.(*http.Transport)
		transport.TLSClientConfig.ServerName = config.Tenants[0].Hostname
		response := request(t, mismatched, "GET", config.Tenants[1].URL+"/")
		_ = response.Body.Close()
		if response.StatusCode != 404 {
			t.Errorf("request for another SNI chain returned HTTP %d, want 404", response.StatusCode)
		}
	})
	t.Run("port-independent hostname matching", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), "GET", config.Tenants[0].URL+"/api/v2/alerts", nil)
		check(t, err)
		req.Host = config.Tenants[0].Hostname
		response, err := client.Do(req)
		check(t, requestError(err))
		_ = response.Body.Close()
		if response.StatusCode != 200 {
			t.Errorf("hostname without a port returned HTTP %d", response.StatusCode)
		}
	})
	t.Run("tenant hostname authorization", func(t *testing.T) {
		for _, username := range []string{"alice", "unknown-user"} {
			tenant := config.Tenants[1]
			tenant.Username = username
			status, err := Login(ctx, browser(t), tenant)
			check(t, err)
			if status != 403 {
				t.Errorf("wrong-tenant login returned HTTP %d, want 403", status)
			}
		}
	})
	t.Run("session isolation", func(t *testing.T) {
		isolated := browser(t)
		_, err := Login(ctx, isolated, config.Tenants[0])
		check(t, err)
		other, err := url.Parse(config.Tenants[1].URL)
		check(t, err)
		if len(isolated.Jar.Cookies(other)) != 0 {
			t.Error("session cookies crossed tenant hostnames")
		}
		response := request(t, isolated, "GET", config.Tenants[1].URL+"/api/v2/alerts")
		_ = response.Body.Close()
		if response.StatusCode != 401 {
			t.Errorf("unauthenticated API returned HTTP %d, want 401", response.StatusCode)
		}
	})
	t.Run("login callback protection", func(t *testing.T) {
		fresh := browser(t)
		response := request(t, fresh, "GET", config.Tenants[0].URL+"/oauth2/callback?code=invalid&state=invalid")
		_ = response.Body.Close()
		if response.StatusCode != 401 {
			t.Errorf("callback without login state returned HTTP %d, want 401", response.StatusCode)
		}
	})
	t.Run("redirect hostname", func(t *testing.T) {
		fresh := browser(t)
		fresh.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		req, err := http.NewRequestWithContext(ctx, "GET", config.Tenants[0].URL+"/", nil)
		check(t, err)
		req.Header.Set("X-Forwarded-Host", "untrusted.invalid")
		req.Header.Set("X-Forwarded-Proto", "http")
		response, err := fresh.Do(req)
		check(t, requestError(err))
		_ = response.Body.Close()
		location, err := response.Location()
		check(t, err)
		if response.StatusCode != 302 || location.Host != config.AuthAuthority || location.Query().Get("redirect_uri") != config.Tenants[0].URL+"/oauth2/callback" {
			t.Error("caller forwarding headers changed the login redirect")
		}
	})
	t.Run("silence through browser session", func(t *testing.T) {
		now, end := strfmt.DateTime(time.Now()), strfmt.DateTime(time.Now().Add(time.Hour))
		comment, creator := "Browser session test", "alice"
		result, err := API(client, config.Tenants[0]).Silence.PostSilences(silence.NewPostSilencesParamsWithContext(ctx).WithSilence(&models.PostableSilence{Silence: models.Silence{
			Comment: &comment, CreatedBy: &creator, StartsAt: &now, EndsAt: &end, Matchers: models.Matchers{},
		}}))
		check(t, err)
		id := strfmt.UUID(result.Payload.SilenceID)
		_, err = API(client, config.Tenants[0]).Silence.GetSilence(silence.NewGetSilenceParamsWithContext(ctx).WithSilenceID(id))
		check(t, err)
		_, err = API(client, config.Tenants[1]).Silence.GetSilence(silence.NewGetSilenceParamsWithContext(ctx).WithSilenceID(id))
		var status interface{ IsCode(int) bool }
		if !errors.As(err, &status) || !status.IsCode(404) {
			t.Fatal("another tenant could read the silence")
		}
		_, err = API(client, config.Tenants[0]).Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(ctx).WithSilenceID(id))
		check(t, err)
	})
	t.Run("silence selected alert with UI payload", func(t *testing.T) {
		tenant := config.Tenants[0]
		for _, tenant := range config.Tenants {
			status, err := Login(ctx, client, tenant)
			check(t, err)
			if status != 200 {
				t.Fatalf("login returned HTTP %d", status)
			}
		}
		api := API(client, tenant)
		alerts, err := api.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(ctx))
		check(t, err)
		matchers := make([]map[string]any, 0, len(alerts.Payload[0].Labels))
		for name, value := range alerts.Payload[0].Labels {
			matchers = append(matchers, map[string]any{"name": name, "value": value, "isRegex": false, "isEqual": true})
		}
		// The UI encodes absent optional fields as null; the Go client omits them.
		body, err := json.Marshal(map[string]any{
			"id": nil, "annotations": nil, "matchers": matchers,
			"startsAt": time.Now().UTC(), "endsAt": time.Now().Add(time.Hour).UTC(),
			"createdBy": tenant.Username, "comment": "Silence selected playground alert",
		})
		check(t, err)
		req, err := http.NewRequestWithContext(ctx, "POST", tenant.URL+"/api/v2/silences", bytes.NewReader(body))
		check(t, err)
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		check(t, requestError(err))
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			message, err := io.ReadAll(io.LimitReader(response.Body, 1024))
			check(t, err)
			t.Fatalf("UI silence request returned HTTP %d: %s", response.StatusCode, message)
		}
		var created struct {
			ID strfmt.UUID `json:"silenceID"`
		}
		check(t, json.NewDecoder(response.Body).Decode(&created))
		if created.ID == "" {
			t.Fatal("UI silence response did not contain a silence ID")
		}
		_, err = api.Silence.GetSilence(silence.NewGetSilenceParamsWithContext(ctx).WithSilenceID(created.ID))
		check(t, err)
		alerts, err = api.Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(ctx))
		check(t, err)
		silenced := false
		for _, alert := range alerts.Payload {
			for _, id := range alert.Status.SilencedBy {
				silenced = silenced || id == string(created.ID)
			}
		}
		if !silenced {
			t.Error("the selected alert was not silenced")
		}
		_, err = API(client, config.Tenants[1]).Silence.GetSilence(silence.NewGetSilenceParamsWithContext(ctx).WithSilenceID(created.ID))
		var status interface{ IsCode(int) bool }
		if !errors.As(err, &status) || !status.IsCode(404) {
			t.Error("another tenant could read the UI-created silence")
		}
		_, err = api.Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(ctx).WithSilenceID(created.ID))
		check(t, err)
	})
	t.Run("signout", func(t *testing.T) {
		response := request(t, client, "GET", config.Tenants[0].URL+"/signout")
		_ = response.Body.Close()
		if response.Request.URL.Host != config.AuthAuthority {
			t.Error("signout did not return to the login page")
		}
		response = request(t, client, "GET", config.Tenants[0].URL+"/api/v2/alerts")
		_ = response.Body.Close()
		if response.StatusCode != 401 {
			t.Error("signed-out session still has API access")
		}
		_, err := API(client, config.Tenants[1]).Alert.GetAlerts(alert.NewGetAlertsParamsWithContext(ctx))
		check(t, err)
	})
}

func request(t *testing.T, client *http.Client, method, address string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, nil)
	check(t, err)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(requestError(err))
	}
	return response
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func scriptSource(node *html.Node) string {
	if node.Type == html.ElementNode && node.Data == "script" {
		for _, attribute := range node.Attr {
			if attribute.Key == "src" {
				return attribute.Val
			}
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if source := scriptSource(child); source != "" {
			return source
		}
	}
	return ""
}
