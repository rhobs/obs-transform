package alertmanager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
)

const testSilenceID = "11111111-1111-4111-8111-111111111111"

func TestSilenceOwnership(t *testing.T) {
	for _, test := range []struct {
		name, matchers string
		want           error
	}{
		{"owned", `[{"name":"tenant","value":"prod","isRegex":false,"isEqual":true},{"name":"namespace","value":"payments","isRegex":false}]`, nil},
		{"foreign", `[{"name":"tenant","value":"other","isRegex":false},{"name":"namespace","value":"payments","isRegex":false}]`, ErrForeignSilence},
		{"foreign namespace", `[{"name":"tenant","value":"prod","isRegex":false},{"name":"namespace","value":"other","isRegex":false}]`, ErrForeignSilence},
		{"missing label", `[{"name":"tenant","value":"prod","isRegex":false}]`, ErrForeignSilence},
		{"negative matcher", `[{"name":"tenant","value":"prod","isRegex":false,"isEqual":false},{"name":"namespace","value":"payments","isRegex":false}]`, ErrForeignSilence},
		{"regex matcher", `[{"name":"tenant","value":"prod","isRegex":true},{"name":"namespace","value":"payments","isRegex":false}]`, ErrForeignSilence},
		{"missing matcher type", `[{"name":"tenant","value":"prod"},{"name":"namespace","value":"payments","isRegex":false}]`, ErrForeignSilence},
		{"null matcher", `[null]`, ErrForeignSilence},
		{"empty", `[]`, ErrForeignSilence},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/prefix/api/v2/silence/"+testSilenceID {
					t.Errorf("unexpected lookup: %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("lookup forwarded caller credentials")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":%s}`, testSilenceID, test.matchers)
			}))
			t.Cleanup(backend.Close)
			client, err := NewSilenceClient(backend.URL+"/prefix", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			err = client.Check(t.Context(), testSilenceID, equalityMatchers("tenant", "prod", "namespace", "payments"))
			if !errors.Is(err, test.want) {
				t.Errorf("Check() = %v, want %v", err, test.want)
			}
		})
	}
}

func TestSilenceLookupFailures(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"missing", "", 404, ErrSilenceNotFound},
		{"backend failure", "internal details", 500, ErrLookupFailed},
		{"redirect", "", 302, ErrLookupFailed},
		{"invalid JSON", "{", 200, ErrLookupFailed},
		{"wrong ID", `{"id":"other","matchers":[]}`, 200, ErrLookupFailed},
		{"missing ID", `{"matchers":[]}`, 200, ErrLookupFailed},
		{"null silence", `null`, 200, ErrLookupFailed},
		{"trailing JSON", `{"id":"` + testSilenceID + `","matchers":[]} {}`, 200, ErrLookupFailed},
		{"invalid UTF-8", `{"id":"` + testSilenceID + `","comment":"` + string([]byte{0xff}) + `","matchers":[]}`, 200, ErrLookupFailed},
		{"oversized", strings.Repeat(" ", maxLookupBytes+1), 200, ErrLookupFailed},
		{"oversized valid JSON", `{"id":"` + testSilenceID + `","matchers":[{"name":"tenant","value":"prod","isRegex":false}]}` + strings.Repeat(" ", maxLookupBytes), 200, ErrLookupFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					t.Error("lookup followed a redirect")
				}
				w.Header().Set("Location", "/redirected")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			t.Cleanup(backend.Close)
			client, err := NewSilenceClient(backend.URL, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			if err := client.Check(t.Context(), testSilenceID, equalityMatchers("tenant", "prod")); !errors.Is(err, test.want) {
				t.Errorf("Check() = %v, want %v", err, test.want)
			}
		})
	}
}

func TestSilenceLookupDeadline(t *testing.T) {
	for _, stage := range []string{"headers", "body"} {
		t.Run(stage, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stage == "body" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			t.Cleanup(backend.Close)
			client, err := NewSilenceClient(backend.URL, 20*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			if err := client.Check(context.Background(), testSilenceID, equalityMatchers("tenant", "prod")); !errors.Is(err, ErrLookupTimeout) {
				t.Errorf("Check() = %v, want timeout", err)
			}
		})
	}
}

func TestSilenceLookupPathPrefix(t *testing.T) {
	for _, prefix := range []string{"", "/prefix", "/prefix%3Ftenant%3Dprod", "/prefix%23status", "/prefix%25name"} {
		t.Run(prefix, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != prefix+"/api/v2/silence/"+testSilenceID || r.URL.RawQuery != "" {
					t.Errorf("unexpected lookup URL: %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":[{"name":"tenant","value":"prod","isRegex":false}]}`, testSilenceID)
			}))
			t.Cleanup(backend.Close)
			client, err := NewSilenceClient(backend.URL+prefix, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			if err := client.Check(t.Context(), testSilenceID, equalityMatchers("tenant", "prod")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSilenceID(t *testing.T) {
	for _, body := range []string{`{}`, `{"id":null}`, `{"id":""}`, `{"id":"` + testSilenceID + `"}`} {
		if _, err := SilenceID([]byte(body)); err != nil {
			t.Errorf("SilenceID(%s) = %v", body, err)
		}
	}
	for _, body := range []string{
		`null`, `{"id":42}`, `{"ID":"` + testSilenceID + `"}`, `{"id":"../status"}`,
		`{"id":"` + testSilenceID + `","ID":"22222222-2222-4222-8222-222222222222"}`,
	} {
		if _, err := SilenceID([]byte(body)); err == nil {
			t.Errorf("accepted invalid silence body %s", body)
		}
	}
}

func TestMatcherOwnership(t *testing.T) {
	for _, test := range []struct {
		name, stored string
		kind         labels.MatchType
		value        string
		owned        bool
	}{
		{"regex includes equality", `{"value":"prod-west","isRegex":false}`, labels.MatchRegexp, "prod-.*", true},
		{"regex excludes equality", `{"value":"staging","isRegex":false}`, labels.MatchRegexp, "prod-.*", false},
		{"identical regex", `{"value":"prod-.*","isRegex":true}`, labels.MatchRegexp, "prod-.*", true},
		{"broader regex", `{"value":".*","isRegex":true}`, labels.MatchRegexp, "prod-.*", false},
		{"negative includes equality", `{"value":"prod","isRegex":false}`, labels.MatchNotEqual, "staging", true},
		{"negative excludes equality", `{"value":"staging","isRegex":false}`, labels.MatchNotEqual, "staging", false},
		{"identical negative", `{"value":"staging","isRegex":false,"isEqual":false}`, labels.MatchNotEqual, "staging", true},
		{"identical negative regex", `{"value":"test.*","isRegex":true,"isEqual":false}`, labels.MatchNotRegexp, "test.*", true},
		{"broader negative", `{"value":"other","isRegex":false,"isEqual":false}`, labels.MatchNotEqual, "staging", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				matcher := strings.Replace(test.stored, "{", `{"name":"tenant",`, 1)
				_, _ = fmt.Fprintf(w, `{"id":%q,"matchers":[%s]}`, testSilenceID, matcher)
			}))
			t.Cleanup(upstream.Close)
			client, err := NewSilenceClient(upstream.URL, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			required := []*labels.Matcher{labels.MustNewMatcher(test.kind, "tenant", test.value)}
			err = client.Check(t.Context(), testSilenceID, required)
			if test.owned && err != nil || !test.owned && !errors.Is(err, ErrForeignSilence) {
				t.Fatalf("ownership error = %v, owned = %t", err, test.owned)
			}
		})
	}
}
