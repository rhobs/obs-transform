//go:build integration

// Package testutil shares Docker, HTTP, and mock OAuth helpers between E2E suites.
package testutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	EnvoyImage        = "docker.io/envoyproxy/envoy:v1.39.4"
	OAuth2Image       = "ghcr.io/navikt/mock-oauth2-server:6.0.6"
	AlertmanagerImage = "docker.io/prom/alertmanager:v0.35.0"
	PrometheusImage   = "docker.io/prom/prometheus:v3.15.1"
)

type Stack struct {
	Client                                     *http.Client
	OAuth2, Proxy, Unbuffered, Backend, Probes string
	network                                    *testcontainers.DockerNetwork
}

func New(t *testing.T) *Stack {
	t.Helper()
	nw, err := network.New(t.Context())
	if err != nil {
		t.Fatalf("create Docker network (is Docker running?): %v", err)
	}
	testcontainers.CleanupNetwork(t, nw)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	return &Stack{Client: client, network: nw}
}

func (s *Stack) Run(t *testing.T, alias, image string, options ...testcontainers.ContainerCustomizer) *testcontainers.DockerContainer {
	t.Helper()
	options = append(options, network.WithNetwork([]string{alias}, s.network))
	container, err := testcontainers.Run(t.Context(), image, options...)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start %s: %v", alias, err)
	}
	return container
}

func File(source, destination string) testcontainers.ContainerFile {
	return testcontainers.ContainerFile{HostFilePath: "testdata/" + source, ContainerFilePath: destination, FileMode: 0644}
}

func Endpoint(t *testing.T, container testcontainers.Container, port string) string {
	t.Helper()
	endpoint, err := container.PortEndpoint(t.Context(), port, "http")
	if err != nil {
		t.Fatal(err)
	}
	return endpoint
}

func (s *Stack) StartOAuth(t *testing.T, fixture string) {
	t.Helper()
	container := s.Run(t, "oauth2", OAuth2Image,
		testcontainers.WithFiles(File(fixture, "/config.json")),
		testcontainers.WithEnv(map[string]string{"JSON_CONFIG_PATH": "/config.json"}),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/isalive").WithPort("8080/tcp").WithStartupTimeout(2*time.Minute)),
	)
	s.OAuth2 = Endpoint(t, container, "8080/tcp")
}

func (s *Stack) StartProcessor(t *testing.T, fixture string) *testcontainers.DockerContainer {
	t.Helper()
	image := os.Getenv("OBS_TRANSFORM_IMAGE")
	if image == "" {
		image = "obs-transform:e2e"
	}
	container := s.Run(t, "extproc", image,
		testcontainers.WithFiles(File(fixture, "/api.yaml")),
		testcontainers.WithCmd("-config-file=/api.yaml"),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8080/tcp")),
	)
	s.Probes = Endpoint(t, container, "8080/tcp")
	return container
}

func (s *Stack) StartEnvoy(t *testing.T, alias string, config io.Reader, ports ...string) *testcontainers.DockerContainer {
	t.Helper()
	return s.Run(t, alias, EnvoyImage,
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: config, ContainerFilePath: "/etc/envoy/envoy.yaml", FileMode: 0644}),
		testcontainers.WithCmd("-c", "/etc/envoy/envoy.yaml", "--concurrency", "2", "--log-level", "error"),
		testcontainers.WithExposedPorts(append(ports, "9901/tcp")...),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ready").WithPort("9901/tcp")),
	)
}

func (s *Stack) Token(t *testing.T, identity string, host ...string) string {
	t.Helper()
	return s.TokenFrom(t, "e2e", identity, host...)
}

func (s *Stack) TokenFrom(t *testing.T, issuer, identity string, host ...string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"e2e"}, "identity": {identity}}
	request, err := http.NewRequestWithContext(t.Context(), "POST", s.OAuth2+"/"+issuer+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth("e2e", "e2e")
	request.Host = "oauth2:8080"
	if len(host) > 0 {
		request.Host = host[0]
	}
	response, err := s.Client.Do(request)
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

type Response struct {
	Status int
	Body   []byte
}

func (s *Stack) Request(t *testing.T, base, method, path, token, body string, headers ...string) Response {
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
	response, err := s.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return Response{Status: response.StatusCode, Body: data}
}

func (r Response) WantStatus(t *testing.T, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("HTTP status = %d, want %d", r.Status, status)
	}
}
