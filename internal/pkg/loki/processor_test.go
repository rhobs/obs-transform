package loki

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"obs_ext_proc/internal/pkg/processor"
	"obs_ext_proc/pkg/api"
)

func TestQueryTransport(t *testing.T) {
	p := newProcessor(t, step("replace", literal("tenant", "=", "west")))
	p.prefixes = []string{"", "/logs"}
	for _, test := range []struct {
		name, method, path, body string
		end                      bool
		wantPath, wantBody       bool
	}{
		{"GET", "GET", "/logs/loki/api/v1/query?query=%7Bapp%3D%22api%22%7D&time=123%2e00&timeout=1s", "", true, true, false},
		{"GET range", "GET", "/loki/api/v1/query_range?query=%7Bapp%3D%22api%22%7D&start=1&end=2&step=1", "", true, true, false},
		{"POST form", "POST", "/logs/loki/api/v1/query?time=123", "query=%7Bapp%3D%22api%22%7D&timeout=1%73", false, false, true},
		{"POST URL with empty body", "POST", "/logs/loki/api/v1/query?query=%7Bapp%3D%22api%22%7D&time=123", "", true, true, false},
		{"POST URL with form", "POST", "/logs/loki/api/v1/query?query=%7Bapp%3D%22api%22%7D&time=123", "timeout=1%73", false, true, false},
		{"POST range form", "POST", "/loki/api/v1/query_range", "query=%7Bapp%3D%22api%22%7D&start=1&end=2&step=1", false, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: test.method, Path: test.path, Buffered: true, ContentType: "application/x-www-form-urlencoded; charset=utf-8", EndOfStream: test.end}, nil)
			if r == nil || result.Rejection != nil {
				t.Fatalf("headers: %+v", result)
			}
			if !test.end && test.method == "POST" {
				if result.Path != "" || result.Body != nil {
					t.Fatal("mutated request before complete validation")
				}
				result = r.ProcessBody(t.Context(), []byte(test.body))
			}
			if result.Rejection != nil || (result.Path != "") != test.wantPath || (result.Body != nil) != test.wantBody {
				t.Fatalf("mutation = %+v", result)
			}
			var query string
			if test.wantPath {
				target, err := url.ParseRequestURI(result.Path)
				if err != nil {
					t.Fatal(err)
				}
				query = target.Query().Get("query")
				original, _ := url.ParseRequestURI(test.path)
				if target.EscapedPath() != original.EscapedPath() {
					t.Fatal("changed mount path")
				}
				if strings.Contains(test.path, "123%2e00") && !strings.Contains(result.Path, "123%2e00") {
					t.Fatal("changed unrelated URL bytes")
				}
			} else {
				form, err := url.ParseQuery(string(result.Body))
				if err != nil {
					t.Fatal(err)
				}
				query = form.Get("query")
				if strings.Contains(test.body, "1%73") && !strings.Contains(string(result.Body), "1%73") {
					t.Fatal("changed unrelated body bytes")
				}
			}
			if query != `{app="api", tenant="west"}` {
				t.Fatalf("query = %s", query)
			}
		})
	}
}

func TestRequestFailures(t *testing.T) {
	for _, test := range []struct {
		name, path, body, contentType, encoding string
		end, unbuffered                         bool
		status                                  int
	}{
		{name: "missing", status: 400},
		{name: "empty", body: "query=", status: 400},
		{name: "whitespace", body: "query=++", status: 400},
		{name: "malformed", body: "query=rate%28", status: 400},
		{name: "empty-compatible selector", body: "query=%7Bapp%3D~%22.*%22%7D", status: 400},
		{name: "duplicate URL", path: "?query=%7Bapp%3D%22api%22%7D&query=%7Bapp%3D%22api%22%7D", status: 400},
		{name: "duplicate body", body: "query=%7Bapp%3D%22api%22%7D&query=%7Bapp%3D%22api%22%7D", status: 400},
		{name: "encoded duplicate", body: "qu%65ry=up&query=%7Bapp%3D%22api%22%7D", status: 400},
		{name: "URL and body", path: "?query=%7Bapp%3D%22api%22%7D", body: "query=%7Bapp%3D%22api%22%7D", status: 400},
		{name: "empty duplicate", path: "?query=", body: "query=%7Bapp%3D%22api%22%7D", status: 400},
		{name: "bad URL escape", path: "?query=%xx", status: 400},
		{name: "bad body escape", body: "query=%xx", status: 400},
		{name: "invalid UTF8", body: "query=\xff", status: 400},
		{name: "JSON", contentType: "application/json", body: "query=%7Bapp%3D%22api%22%7D", status: 415},
		{name: "missing type", contentType: "omit", body: "query=%7Bapp%3D%22api%22%7D", status: 415},
		{name: "encoding", encoding: "gzip", body: "query=%7Bapp%3D%22api%22%7D", status: 415},
		{name: "unbuffered", unbuffered: true, body: "query=%7Bapp%3D%22api%22%7D", status: 500},
		{name: "oversized", body: "query=%7Bapp%3D%22api%22%7D&extra=" + strings.Repeat("x", maxBodyBytes), status: 413},
		{name: "empty end", end: true, status: 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			contentType := test.contentType
			if contentType == "" {
				contentType = "application/x-www-form-urlencoded"
			}
			if contentType == "omit" {
				contentType = ""
			}
			p := newProcessor(t, step("append", literal("tenant", "=", "west")))
			r, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "POST", Path: "/loki/api/v1/query" + test.path, ContentType: contentType, ContentEncoding: test.encoding, Buffered: !test.unbuffered, EndOfStream: test.end}, nil)
			if result.Rejection == nil && !test.end {
				result = r.ProcessBody(t.Context(), []byte(test.body))
			}
			if result.Rejection == nil || result.Rejection.StatusCode != test.status || result.Path != "" || result.Body != nil {
				t.Fatalf("result = %+v, want %d", result, test.status)
			}
		})
	}
}

func TestPolicyFailureMapping(t *testing.T) {
	for _, test := range []struct {
		name, match string
		value       any
		jwtError    error
		status      int
	}{
		{"missing", "true", nil, nil, 403},
		{"number", "true", 42, nil, 403},
		{"empty", "true", "", nil, 0},
		{"invalid regex", "true", "[", nil, 500},
		{"evaluation error", `attributes.missing == "x"`, "ok", nil, 500},
		{"JWT malformed", `has(jwt.iss)`, "ok", errors.New("bad JWT"), 403},
		{"JWT unused", "true", "ok", errors.New("bad JWT"), 0},
		{"no JWT", `has(jwt.iss)`, nil, nil, 0},
		{"cost exhausted", `attributes.items.all(x, x >= 0)`, "ok", nil, 500},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newProcessor(t, api.QueryPolicy{Name: "test", Match: test.match, Matchers: []api.MatcherBinding{{Name: "scope", Operator: "=~", FromAttribute: "scope"}}})
			inputs := &processor.Inputs{Attributes: map[string]any{"items": make([]int, 10000)}, JWTError: test.jwtError}
			if test.value != nil {
				inputs.Attributes["scope"] = test.value
			}
			_, result := p.ProcessHeaders(t.Context(), processor.Headers{Method: "GET", Path: "/loki/api/v1/query?query=%7Bapp%3D%22api%22%7D"}, inputs)
			if test.status == 0 {
				if result.Rejection != nil {
					t.Fatal(result.Rejection)
				}
				return
			}
			if result.Rejection == nil || result.Rejection.StatusCode != test.status {
				t.Fatalf("result = %+v, want %d", result, test.status)
			}
		})
	}
}

func TestUnmatchedPathsAndPrefixes(t *testing.T) {
	for _, prefixes := range [][]string{nil, {""}, {"/logs"}, {"", "/logs", "/nested/logs"}} {
		p := newProcessor(t, step("append", literal("tenant", "=", "west")))
		p.prefixes = prefixes
		for _, path := range []string{
			"/loki/api/v1/query", "/logs/loki/api/v1/query", "/nested/logs/loki/api/v1/query", "/logs-other/loki/api/v1/query",
			"/loki/api/v1/series", "/loki/api/v1/labels", "/loki/api/v1/query/", "/api/v1/query", "/api/prom/query",
			"/loki/api/v1/tail", "/loki/api/v1/label/app/values", "/loki/api/v1/push", "/otlp/v1/logs", "/loki/api/v1/delete",
			"/loki/api/v1/rules", "/loki/api/v1/format_query", "/config", "/ready", "/loki/api/v1/index/stats",
		} {
			want := false
			if prefixes == nil {
				want = path == "/loki/api/v1/query"
			} else {
				for _, prefix := range prefixes {
					want = want || path == prefix+"/loki/api/v1/query"
				}
			}
			for _, method := range []string{"GET", "POST", "HEAD", "DELETE"} {
				r, _ := p.ProcessHeaders(t.Context(), processor.Headers{Method: method, Path: path + "?query=%7Bapp%3D%22api%22%7D", Buffered: true, EndOfStream: true}, nil)
				if (r != nil) != (want && (method == "GET" || method == "POST")) {
					t.Errorf("prefixes %v, %s %s: matched %t", prefixes, method, path, r != nil)
				}
			}
		}
	}
}

func TestBodyStateAndOutputLimit(t *testing.T) {
	p := newProcessor(t, step("append", literal("tenant", "=", "west")))
	r, _ := p.ProcessHeaders(t.Context(), processor.Headers{Method: "POST", Path: "/loki/api/v1/query", ContentType: "application/x-www-form-urlencoded", Buffered: true}, nil)
	if result := r.ProcessBody(t.Context(), []byte("query=%7Bapp%3D%22api%22%7D")); result.Rejection != nil {
		t.Fatal(result.Rejection)
	}
	if result := r.ProcessBody(t.Context(), []byte("query=%7Bapp%3D%22api%22%7D")); result.Rejection == nil || result.Rejection.StatusCode != 400 {
		t.Fatal(result)
	}
	p = newProcessor(t, step("append", literal("tenant", "=", strings.Repeat("x", maxBodyBytes))))
	r, _ = p.ProcessHeaders(t.Context(), processor.Headers{Method: "POST", Path: "/loki/api/v1/query", ContentType: "application/x-www-form-urlencoded", Buffered: true}, nil)
	if result := r.ProcessBody(t.Context(), []byte("query=%7Bapp%3D%22api%22%7D")); result.Rejection == nil || result.Rejection.StatusCode != 400 {
		t.Fatal(result)
	}
	p = newProcessor(t, step("append", literal("tenant", "=", strings.Repeat("%", 100<<10))))
	r, _ = p.ProcessHeaders(t.Context(), processor.Headers{Method: "POST", Path: "/loki/api/v1/query", ContentType: "application/x-www-form-urlencoded", Buffered: true}, nil)
	body := "query=%7Bapp%3D%22api%22%7D&extra=" + strings.Repeat("x", 800<<10)
	if result := r.ProcessBody(t.Context(), []byte(body)); result.Rejection == nil || result.Rejection.StatusCode != 413 {
		t.Fatal("transformed form exceeded the body limit", result)
	}
}
