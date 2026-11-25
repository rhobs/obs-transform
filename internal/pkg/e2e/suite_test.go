//go:build integration

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/go-openapi/runtime"
	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	envoyImage        = "docker.io/envoyproxy/envoy:v1.39.4"
	oauth2Image       = "ghcr.io/navikt/mock-oauth2-server:6.0.6"
	alertmanagerImage = "docker.io/prom/alertmanager:v0.35.0"
)

type suite struct {
	client                                       *http.Client
	proxy, prefixed, unbuffered, backend, probes string
	oauth2                                       string
	alertmanager, extproc                        *testcontainers.DockerContainer
	prod, staging, otherNamespace, direct        *amclient.AlertmanagerAPI
	prodToken                                    string
}

func startSuite(t *testing.T) *suite {
	t.Helper()
	ctx := t.Context()
	nw, err := network.New(ctx)
	if err != nil {
		t.Fatalf("create Docker network (is Docker running?): %v", err)
	}
	testcontainers.CleanupNetwork(t, nw)
	run := func(alias, image string, opts ...testcontainers.ContainerCustomizer) *testcontainers.DockerContainer {
		t.Helper()
		opts = append(opts, network.WithNetwork([]string{alias}, nw))
		container, err := testcontainers.Run(ctx, image, opts...)
		testcontainers.CleanupContainer(t, container)
		if err != nil {
			t.Fatalf("start %s: %v", alias, err)
		}
		return container
	}
	file := func(source, destination string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{HostFilePath: "testdata/" + source, ContainerFilePath: destination, FileMode: 0644}
	}
	oauth := run("oauth2", oauth2Image,
		testcontainers.WithFiles(file("oauth2.json", "/config.json")),
		testcontainers.WithEnv(map[string]string{"JSON_CONFIG_PATH": "/config.json"}),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/isalive").WithPort("8080/tcp").WithStartupTimeout(2*time.Minute)),
	)
	alertmanager := run("alertmanager", alertmanagerImage,
		testcontainers.WithFiles(file("alertmanager.yaml", "/etc/alertmanager/e2e.yaml")),
		testcontainers.WithCmd("--config.file=/etc/alertmanager/e2e.yaml", "--storage.path=/alertmanager", "--cluster.listen-address="),
		testcontainers.WithExposedPorts("9093/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/-/ready").WithPort("9093/tcp")),
	)
	image := os.Getenv("OBS_EXT_PROC_IMAGE")
	if image == "" {
		image = "obs-ext-proc:e2e"
	}
	extproc := run("extproc", image,
		testcontainers.WithFiles(file("api.yaml", "/api.yaml")),
		testcontainers.WithCmd("-api-config=/api.yaml"),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8080/tcp")),
	)
	config, err := template.ParseFiles("testdata/envoy.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	type listener struct {
		Name, BodyMode, PathPrefix string
		Port                       int
	}
	var rendered bytes.Buffer
	if err := config.Execute(&rendered, []listener{
		{Name: "alertmanager", BodyMode: "BUFFERED", Port: 8080},
		{Name: "unbuffered", BodyMode: "STREAMED", Port: 8081},
	}); err != nil {
		t.Fatal(err)
	}
	envoy := run("envoy", envoyImage,
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader: &rendered, ContainerFilePath: "/etc/envoy/envoy.yaml", FileMode: 0644,
		}),
		testcontainers.WithCmd("-c", "/etc/envoy/envoy.yaml", "--concurrency", "2", "--log-level", "error"),
		testcontainers.WithExposedPorts("8080/tcp", "8081/tcp", "9901/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ready").WithPort("9901/tcp")),
	)
	var cliConfig bytes.Buffer
	if err := config.Execute(&cliConfig, []listener{
		{Name: "alertmanager-cli", BodyMode: "BUFFERED", PathPrefix: "/alertmanager", Port: 8080},
	}); err != nil {
		t.Fatal(err)
	}
	cliEnvoy := run("cli-envoy", envoyImage,
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader: &cliConfig, ContainerFilePath: "/etc/envoy/envoy.yaml", FileMode: 0644,
		}),
		testcontainers.WithCmd("-c", "/etc/envoy/envoy.yaml", "--concurrency", "2", "--log-level", "error"),
		testcontainers.WithExposedPorts("8080/tcp", "9901/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ready").WithPort("9901/tcp")),
	)
	endpoint := func(container testcontainers.Container, port string) string {
		t.Helper()
		address, err := container.PortEndpoint(ctx, port, "http")
		if err != nil {
			t.Fatal(err)
		}
		return address
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	return &suite{
		client: client, oauth2: endpoint(oauth, "8080/tcp"),
		proxy: endpoint(envoy, "8080/tcp"), unbuffered: endpoint(envoy, "8081/tcp"),
		prefixed: endpoint(cliEnvoy, "8080/tcp") + "/alertmanager",
		backend:  endpoint(alertmanager, "9093/tcp"),
		probes:   endpoint(extproc, "8080/tcp"), alertmanager: alertmanager, extproc: extproc,
	}
}

func (s *suite) token(t *testing.T, identity string, host ...string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"e2e"}, "identity": {identity}}
	request, err := http.NewRequestWithContext(t.Context(), "POST", s.oauth2+"/e2e/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth("e2e", "e2e")
	request.Host = "oauth2:8080"
	if len(host) > 0 {
		request.Host = host[0]
	}
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("request test token: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("test token endpoint returned %d", response.StatusCode)
	}
	var result struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || result.AccessToken == "" {
		t.Fatal("test token endpoint did not return an access token")
	}
	return result.AccessToken
}

type response struct {
	status int
	body   []byte
}

func (s *suite) request(t *testing.T, base, method, path, token, body string, headers ...string) response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	result, err := s.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = result.Body.Close() }()
	data, err := io.ReadAll(result.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: result.StatusCode, body: data}
}

func (r response) wantStatus(t *testing.T, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("HTTP status = %d, want %d", r.status, status)
	}
}

func (s *suite) api(t *testing.T, base, token string, headers ...string) *amclient.AlertmanagerAPI {
	t.Helper()
	endpoint, err := url.Parse(base)
	noError(t, err)
	transport := httptransport.NewWithClient(endpoint.Host, endpoint.JoinPath("api/v2").Path, []string{endpoint.Scheme}, s.client)
	transport.Debug = false
	transport.DefaultAuthentication = runtime.ClientAuthInfoWriterFunc(func(request runtime.ClientRequest, _ strfmt.Registry) error {
		if token != "" {
			if err := request.SetHeaderParam("Authorization", "Bearer "+token); err != nil {
				return err
			}
		}
		for i := 0; i < len(headers); i += 2 {
			if err := request.SetHeaderParam(headers[i], headers[i+1]); err != nil {
				return err
			}
		}
		return nil
	})
	return amclient.New(transport, strfmt.Default)
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErrorStatus(t *testing.T, err error, status int) {
	t.Helper()
	var response interface{ IsCode(int) bool }
	if !errors.As(err, &response) || !response.IsCode(status) {
		t.Fatalf("API error = %v, want HTTP %d", err, status)
	}
}

func stop(t *testing.T, container testcontainers.Container) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := container.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
}
