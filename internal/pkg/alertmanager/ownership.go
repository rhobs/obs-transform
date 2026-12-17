package alertmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-openapi/runtime"
	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	silenceapi "github.com/prometheus/alertmanager/api/v2/client/silence"
	"github.com/prometheus/prometheus/model/labels"
)

var (
	ErrInvalidSilenceID = errors.New("invalid silence ID")
	ErrSilenceNotFound  = errors.New("silence not found")
	ErrForeignSilence   = errors.New("silence belongs to another scope")
	ErrLookupFailed     = errors.New("silence lookup failed")
	ErrLookupTimeout    = errors.New("silence lookup timed out")
	silenceIDPattern    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

const maxLookupBytes = 1 << 20

// SilenceClient checks ownership against a configured Alertmanager backend.
type SilenceClient struct {
	api        silenceapi.ClientService
	httpClient *http.Client
}

// NewSilenceClient uses no caller credentials, proxy settings, or redirects.
func NewSilenceClient(endpoint string, timeout time.Duration) (*SilenceClient, error) {
	base, err := url.Parse(endpoint)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || base.Opaque != "" {
		return nil, errors.New("upstream must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	if timeout <= 0 {
		return nil, errors.New("lookup timeout must be positive")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	httpClient := &http.Client{
		Timeout: timeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// The runtime parses the base path twice.
	apiPath := &url.URL{Path: base.JoinPath("api/v2").EscapedPath()}
	apiTransport := httptransport.NewWithClient(base.Host, apiPath.String(), []string{base.Scheme}, httpClient)
	apiTransport.Debug = false
	apiTransport.Consumers = map[string]runtime.Consumer{
		runtime.JSONMime: runtime.ConsumerFunc(consumeLookupJSON),
	}
	return &SilenceClient{
		api:        silenceapi.New(apiTransport, strfmt.Default),
		httpClient: httpClient,
	}, nil
}

func (c *SilenceClient) CloseIdleConnections() { c.httpClient.CloseIdleConnections() }

func consumeLookupJSON(reader io.Reader, value any) error {
	body, err := io.ReadAll(io.LimitReader(reader, maxLookupBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxLookupBytes || !utf8.Valid(body) || !json.Valid(body) {
		return ErrLookupFailed
	}
	return runtime.JSONConsumer().Consume(bytes.NewReader(body), value)
}

// Check requires each policy matcher to be implied by the existing silence.
func (c *SilenceClient) Check(ctx context.Context, id string, required []*labels.Matcher) error {
	if !silenceIDPattern.MatchString(id) {
		return ErrInvalidSilenceID
	}
	params := silenceapi.NewGetSilenceParamsWithContext(ctx).WithSilenceID(strfmt.UUID(id))
	response, err := c.api.GetSilence(params)
	if err != nil {
		var notFound *silenceapi.GetSilenceNotFound
		if errors.As(err, &notFound) {
			return ErrSilenceNotFound
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return ErrLookupTimeout
		}
		return ErrLookupFailed
	}
	if response == nil || response.Payload == nil || response.Payload.ID == nil || !strings.EqualFold(*response.Payload.ID, id) {
		return ErrLookupFailed
	}
	if len(required) == 0 {
		return ErrForeignSilence
	}
	for _, required := range required {
		found := false
		for _, matcher := range response.Payload.Matchers {
			if matcher == nil || matcher.Name == nil || *matcher.Name != required.Name ||
				matcher.Value == nil || matcher.IsRegex == nil {
				continue
			}
			equal := matcher.IsEqual == nil || *matcher.IsEqual
			kind := labels.MatchEqual
			if *matcher.IsRegex {
				kind = labels.MatchRegexp
			}
			if !equal {
				if *matcher.IsRegex {
					kind = labels.MatchNotRegexp
				} else {
					kind = labels.MatchNotEqual
				}
			}
			if (kind == required.Type && *matcher.Value == required.Value) ||
				(kind == labels.MatchEqual && required.Matches(*matcher.Value)) {
				found = true
				break
			}
		}
		if !found {
			return ErrForeignSilence
		}
	}
	return nil
}

// SilenceID distinguishes creation from updates without accepting field aliases.
func SilenceID(body []byte) (string, error) {
	object, err := jsonObject(body)
	if err != nil {
		return "", err
	}
	if err := canonicalField(object, "id"); err != nil {
		return "", err
	}
	value, exists := object["id"]
	if !exists || string(value) == "null" {
		return "", nil
	}
	var id string
	if json.Unmarshal(value, &id) != nil || (id != "" && !silenceIDPattern.MatchString(id)) {
		return "", ErrInvalidSilenceID
	}
	return id, nil
}
