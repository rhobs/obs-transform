//go:build integration

package prometheus

import (
	"bytes"
	"testing"
	"text/template"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"obs-transform/e2e/internal/testutil"
)

func startPrometheusSuite(t *testing.T) (*testutil.Stack, string) {
	t.Helper()
	stack := testutil.New(t)
	stack.StartOAuth(t, "oauth2.json")
	backend := stack.Run(t, "prometheus", testutil.PrometheusImage,
		testcontainers.WithFiles(testutil.File("prometheus.yaml", "/etc/prometheus/e2e.yaml")),
		testcontainers.WithCmd("--config.file=/etc/prometheus/e2e.yaml", "--storage.tsdb.path=/prometheus", "--web.enable-remote-write-receiver"),
		testcontainers.WithExposedPorts("9090/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/-/ready").WithPort("9090/tcp")),
	)
	stack.StartProcessor(t, "api.yaml")
	config, err := template.ParseFiles("testdata/envoy.yaml.tmpl")
	noError(t, err)
	var rendered bytes.Buffer
	noError(t, config.Execute(&rendered, []struct {
		Name, BodyMode string
		Port           int
		Issuers        []string
	}{
		{"prometheus", "BUFFERED", 8080, []string{"e2e", "partner"}},
		{"unbuffered", "STREAMED", 8081, []string{"e2e", "partner"}},
	}))
	envoy := stack.StartEnvoy(t, "envoy", &rendered, "8080/tcp", "8081/tcp")
	stack.Proxy = testutil.Endpoint(t, envoy, "8080/tcp")
	stack.Unbuffered = testutil.Endpoint(t, envoy, "8081/tcp")
	stack.Backend = testutil.Endpoint(t, backend, "9090/tcp")
	return stack, testutil.Endpoint(t, envoy, "9901/tcp")
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
