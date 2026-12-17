//go:build integration

package prometheus

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/golang/snappy"
	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/prompb"

	"obs-transform/e2e/internal/testutil"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (r bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copy := request.Clone(request.Context())
	copy.Header.Set("Authorization", "Bearer "+r.token)
	return r.base.RoundTrip(copy)
}

func prometheusAPI(t *testing.T, s *testutil.Stack, base, token string) promv1.API {
	t.Helper()
	client, err := promapi.NewClient(promapi.Config{Address: base, RoundTripper: bearerTransport{token, s.Client.Transport}})
	noError(t, err)
	return promv1.NewAPI(client)
}

func seedSeries(t *testing.T, s *testutil.Stack, at time.Time) {
	t.Helper()
	var write prompb.WriteRequest
	for _, series := range []struct{ tenant, namespace, environment, replica, verified, id string }{
		{"prod-west", "payments", "production", "rep-a", "yes", "prod-a"},
		{"prod-west", "payments", "staging", "rep-b", "yes", "prod-b"},
		{"prod-west", "payments", "production", "rep-test-1", "yes", "prod-test"},
		{"prod-west", "payments", "production", "", "yes", "prod-missing"},
		{"prod-west", "payments", "production", "rep-a", "no", "unverified"},
		{"prod-west", "other", "production", "rep-a", "yes", "other-namespace"},
		{"staging", "payments", "staging", "rep-a", "yes", "staging"},
	} {
		item := prompb.TimeSeries{Labels: []prompb.Label{{Name: "__name__", Value: "policy_series"}, {Name: "tenant", Value: series.tenant}, {Name: "namespace", Value: series.namespace}, {Name: "environment", Value: series.environment}, {Name: "verified", Value: series.verified}, {Name: "id", Value: series.id}}}
		switch series.id {
		case "prod-a":
			item.Labels = append(item.Labels, prompb.Label{Name: "production_only", Value: "yes"})
		case "staging":
			item.Labels = append(item.Labels, prompb.Label{Name: "staging_only", Value: "yes"})
		case "other-namespace":
			item.Labels = append(item.Labels, prompb.Label{Name: "other_namespace_only", Value: "yes"})
		}
		if series.replica != "" {
			item.Labels = append(item.Labels, prompb.Label{Name: "replica", Value: series.replica})
		}
		sort.Slice(item.Labels, func(i, j int) bool { return item.Labels[i].Name < item.Labels[j].Name })
		for _, sampleTime := range []time.Time{at.Add(-time.Minute), at} {
			item.Samples = append(item.Samples, prompb.Sample{Timestamp: sampleTime.UnixMilli(), Value: 1})
		}
		write.Timeseries = append(write.Timeseries, item)
		if series.id == "staging" {
			extra := item
			extra.Labels = slices.Clone(item.Labels)
			for i := range extra.Labels {
				if extra.Labels[i].Name == "__name__" {
					extra.Labels[i].Value = "staging_series"
				}
			}
			write.Timeseries = append(write.Timeseries, extra)
		}
	}
	body, err := write.Marshal()
	noError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), "POST", s.Backend+"/api/v1/write", bytes.NewReader(snappy.Encode(nil, body)))
	noError(t, err)
	request.Header.Set("Content-Type", "application/x-protobuf")
	request.Header.Set("Content-Encoding", "snappy")
	request.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
	response, err := s.Client.Do(request)
	noError(t, err)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 204 {
		t.Fatalf("seed remote write returned %d", response.StatusCode)
	}
}

func wantSamples(t *testing.T, samples model.Vector, want ...string) {
	t.Helper()
	var ids []string
	for _, sample := range samples {
		ids = append(ids, string(sample.Metric["id"]))
		if sample.Value != 1 {
			t.Errorf("sample value = %v, want remote-written value 1", sample.Value)
		}
	}
	slices.Sort(ids)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(ids, want) {
		t.Fatalf("series = %v, want %v", ids, want)
	}
}

func wantQuerySamples(t *testing.T, result testutil.Response, want ...string) {
	t.Helper()
	result.WantStatus(t, 200)
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string       `json:"resultType"`
			Result     model.Vector `json:"result"`
		} `json:"data"`
	}
	noError(t, json.Unmarshal(result.Body, &payload))
	if payload.Status != "success" || payload.Data.ResultType != "vector" {
		t.Fatal("expected a successful vector query response")
	}
	wantSamples(t, payload.Data.Result, want...)
}
