//go:build integration

package alertmanager

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"testing"
	"text/template"
	"time"

	"github.com/go-openapi/runtime"
	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	amclient "github.com/prometheus/alertmanager/api/v2/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"obs-transform/e2e/internal/testutil"
)

type suite struct {
	*testutil.Stack
	prefixed                              string
	alertmanager, extproc                 *testcontainers.DockerContainer
	prod, staging, otherNamespace, direct *amclient.AlertmanagerAPI
	prodToken                             string
}

func startSuite(t *testing.T) *suite {
	t.Helper()
	stack := testutil.New(t)
	stack.StartOAuth(t, "oauth2.json")
	backend := stack.Run(t, "alertmanager", testutil.AlertmanagerImage,
		testcontainers.WithFiles(testutil.File("alertmanager.yaml", "/etc/alertmanager/e2e.yaml")),
		testcontainers.WithCmd("--config.file=/etc/alertmanager/e2e.yaml", "--storage.path=/alertmanager", "--cluster.listen-address="),
		testcontainers.WithExposedPorts("9093/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/-/ready").WithPort("9093/tcp")),
	)
	extproc := stack.StartProcessor(t, "api.yaml")
	config, err := template.ParseFiles("testdata/envoy.yaml.tmpl")
	noError(t, err)
	type listener struct {
		Name, BodyMode, PathPrefix string
		Port                       int
	}
	var rendered bytes.Buffer
	noError(t, config.Execute(&rendered, []listener{
		{Name: "alertmanager", BodyMode: "BUFFERED", Port: 8080},
		{Name: "unbuffered", BodyMode: "STREAMED", Port: 8081},
	}))
	envoy := stack.StartEnvoy(t, "envoy", &rendered, "8080/tcp", "8081/tcp")
	var cliConfig bytes.Buffer
	noError(t, config.Execute(&cliConfig, []listener{
		{Name: "alertmanager-cli", BodyMode: "BUFFERED", PathPrefix: "/alertmanager", Port: 8080},
	}))
	cliEnvoy := stack.StartEnvoy(t, "cli-envoy", &cliConfig, "8080/tcp")
	stack.Proxy = testutil.Endpoint(t, envoy, "8080/tcp")
	stack.Unbuffered = testutil.Endpoint(t, envoy, "8081/tcp")
	stack.Backend = testutil.Endpoint(t, backend, "9093/tcp")
	return &suite{
		Stack: stack, prefixed: testutil.Endpoint(t, cliEnvoy, "8080/tcp") + "/alertmanager",
		alertmanager: backend, extproc: extproc,
	}
}

func (s *suite) api(t *testing.T, base, token string, headers ...string) *amclient.AlertmanagerAPI {
	t.Helper()
	endpoint, err := url.Parse(base)
	noError(t, err)
	transport := httptransport.NewWithClient(endpoint.Host, endpoint.JoinPath("api/v2").Path, []string{endpoint.Scheme}, s.Client)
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
