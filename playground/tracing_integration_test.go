//go:build integration

package playground

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-openapi/strfmt"
	"github.com/prometheus/alertmanager/api/v2/client/silence"
)

type traceAttribute struct {
	Key   string `json:"key"`
	Value struct {
		StringValue string `json:"stringValue"`
	} `json:"value"`
}

type traceSpan struct {
	Name         string           `json:"name"`
	TraceID      string           `json:"traceId"`
	SpanID       string           `json:"spanId"`
	ParentSpanID string           `json:"parentSpanId"`
	Kind         int              `json:"kind"`
	Attributes   []traceAttribute `json:"attributes"`
	Status       struct {
		Code int `json:"code"`
	} `json:"status"`
	service string
}

type trace struct {
	ResourceSpans []struct {
		Resource struct {
			Attributes []traceAttribute `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Spans []traceSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

func checkTraces(t *testing.T, browser *http.Client, tenant Tenant, endpoint string) {
	t.Helper()
	query := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	t.Cleanup(query.CloseIdleConnections)
	sequence := 0
	perform := func(t *testing.T, method, path, body string, status int, outcome string, operations ...string) []byte {
		t.Helper()
		sequence++
		traceID := fmt.Sprintf("%032x", sequence)
		req, err := http.NewRequestWithContext(t.Context(), method, tenant.URL+path, strings.NewReader(body))
		check(t, err)
		req.Header.Set("Traceparent", "00-"+traceID+"-0123456789abcdef-01")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		response, err := browser.Do(req)
		check(t, requestError(err))
		payload, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		check(t, err)
		if response.StatusCode != status {
			t.Fatalf("traced request returned HTTP %d, want %d", response.StatusCode, status)
		}
		spans := awaitTrace(t, query, endpoint, traceID, append(operations, "ext_proc.request_headers"), status < 400)
		assertTrace(t, spans, traceID, tenant.Name, outcome, status < 400)
		return payload
	}
	t.Run("filter mutation", func(t *testing.T) {
		perform(t, "GET", "/api/v2/alerts?trace_probe=query-value-must-not-be-exported", "", 200,
			"headers_mutated", "alertmanager.enforce_filters")
	})
	var id strfmt.UUID
	t.Run("silence mutation", func(t *testing.T) {
		body, err := json.Marshal(map[string]any{
			"id": nil, "matchers": []any{}, "startsAt": time.Now().UTC(), "endsAt": time.Now().Add(time.Hour).UTC(),
			"comment": "body-value-must-not-be-exported", "createdBy": "trace-test",
		})
		check(t, err)
		payload := perform(t, "POST", "/api/v2/silences", string(body), 200, "body_mutated",
			"ext_proc.request_body", "alertmanager.enforce_silence_matchers")
		var result struct {
			ID strfmt.UUID `json:"silenceID"`
		}
		check(t, json.Unmarshal(payload, &result))
		id = result.ID
	})
	if id != "" {
		t.Run("ownership lookup", func(t *testing.T) {
			perform(t, "GET", "/api/v2/silence/"+string(id), "", 200, "matched", "alertmanager.check_silence_ownership")
		})
		_, err := API(browser, tenant).Silence.DeleteSilence(silence.NewDeleteSilenceParamsWithContext(t.Context()).WithSilenceID(id))
		check(t, err)
	}
	t.Run("rejection", func(t *testing.T) {
		perform(t, "POST", "/api/v2/silences", `{"id":"invalid","matchers":[]}`, 400,
			"rejected", "ext_proc.request_body", "alertmanager.enforce_silence_matchers")
	})
	t.Run("unmatched endpoint", func(t *testing.T) {
		perform(t, "GET", "/api/v2/status", "", 200, "pass_through")
	})
}

func awaitTrace(t *testing.T, client *http.Client, endpoint, traceID string, operations []string, upstream bool) []traceSpan {
	t.Helper()
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		response := request(t, client, "GET", endpoint+"/api/v3/traces/"+traceID)
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		check(t, err)
		if response.StatusCode != 200 && response.StatusCode != 404 {
			t.Fatalf("Jaeger query returned HTTP %d", response.StatusCode)
		}
		for _, marker := range []string{"query-value-must-not-be-exported", "body-value-must-not-be-exported"} {
			if bytes.Contains(body, []byte(marker)) {
				t.Fatal("a request query or body value was exported to Jaeger")
			}
		}
		var spans []traceSpan
		services, names := map[string]bool{}, map[string]bool{}
		decoder := json.NewDecoder(bytes.NewReader(body))
		for {
			var envelope struct {
				Result trace `json:"result"`
			}
			err := decoder.Decode(&envelope)
			if err == io.EOF {
				break
			}
			check(t, err)
			for _, resource := range envelope.Result.ResourceSpans {
				service := traceString(resource.Resource.Attributes, "service.name")
				services[service] = true
				for _, scope := range resource.ScopeSpans {
					for _, span := range scope.Spans {
						span.service = service
						names[span.Name] = true
						spans = append(spans, span)
					}
				}
			}
		}
		complete := services["envoy"] && services["obs-ext-proc"]
		var envoyRoot, filter, grpcServer, upstreamSpan bool
		for _, span := range spans {
			envoyRoot = envoyRoot || span.service == "envoy" && span.Kind == 2
			grpcServer = grpcServer || span.service == "obs-ext-proc" && span.Kind == 2
			if span.service == "envoy" && span.Kind == 3 {
				if strings.Contains(span.Name, "ExternalProcessor.Process") {
					filter = true
				} else {
					upstreamSpan = true
				}
			}
		}
		// Envoy and the service flush independent batches; wait for both trees.
		complete = complete && envoyRoot && filter && grpcServer && (!upstream || upstreamSpan)
		for _, operation := range operations {
			complete = complete && names[operation]
		}
		if complete {
			return spans
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-timeout.C:
			t.Fatalf("trace incomplete: services=%v operations=%v", services, names)
		case <-ticker.C:
		}
	}
}

func assertTrace(t *testing.T, spans []traceSpan, traceID, tenant, outcome string, upstream bool) {
	t.Helper()
	byID := make(map[string]traceSpan, len(spans))
	for _, span := range spans {
		byID[span.SpanID] = span
	}
	var filter, grpcServer, processed, tenantTag, sanitizedURL, upstreamSpan bool
	for _, span := range spans {
		if span.TraceID != traceID {
			t.Error("Jaeger did not preserve the incoming W3C trace ID")
		}
		parent := byID[span.ParentSpanID]
		if span.service == "envoy" && span.Kind == 3 {
			if strings.Contains(span.Name, "ExternalProcessor.Process") {
				filter = parent.Kind == 2 && parent.service == "envoy"
			} else {
				upstreamSpan = true
			}
		}
		if span.service == "obs-ext-proc" {
			if span.Kind == 2 {
				grpcServer = parent.Kind == 3 && parent.service == "envoy" && strings.Contains(parent.Name, "ExternalProcessor.Process")
			} else if parent.service != "obs-ext-proc" {
				t.Error("processor span is disconnected from its service trace")
			}
			if strings.HasPrefix(span.Name, "ext_proc.request_") && traceString(span.Attributes, "ext_proc.outcome") == outcome {
				processed = true
				if traceString(span.Attributes, "tenant.name") != tenant {
					t.Error("processor span is missing the selected tenant")
				}
				if outcome == "rejected" && span.Status.Code != 2 {
					t.Error("processor rejection was not marked as an error")
				}
			}
		}
		for _, attribute := range span.Attributes {
			key := strings.ToLower(attribute.Key)
			if strings.Contains(key, "authorization") || strings.Contains(key, "cookie") {
				t.Error("a credential header attribute reached Jaeger")
			}
			if attribute.Key == "playground.tenant" && attribute.Value.StringValue == tenant {
				tenantTag = true
			}
			if attribute.Key == "http.url" || attribute.Key == "url.full" {
				if strings.Contains(attribute.Value.StringValue, "?") {
					t.Error("a query string reached Jaeger")
				}
				sanitizedURL = true
			}
		}
	}
	if !filter || !grpcServer || !processed || !tenantTag || !sanitizedURL || upstream && !upstreamSpan {
		t.Errorf("trace incomplete: filter=%t gRPC server=%t processing=%t tenant=%t URL=%t upstream=%t",
			filter, grpcServer, processed, tenantTag, sanitizedURL, upstreamSpan)
	}
}

func traceString(attributes []traceAttribute, key string) string {
	for _, attribute := range attributes {
		if attribute.Key == key {
			return attribute.Value.StringValue
		}
	}
	return ""
}
