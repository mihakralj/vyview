package fast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

type location struct {
	City    string `json:"city,omitempty"`
	Country string `json:"country,omitempty"`
}

// Target contains the original signed URL for transport use. Its fields are
// deliberately not JSON-tagged; only SanitizedTarget is safe to serialize.
type Target struct {
	ID       int
	URL      string
	Host     string
	Location location
}

type SanitizedTarget struct {
	ID       int      `json:"id"`
	Host     string   `json:"host"`
	Location location `json:"location"`
}

type clientMetadata struct {
	IP       string   `json:"ip"`
	ASN      asnValue `json:"asn"`
	Location location `json:"location"`
	ISP      string   `json:"isp,omitempty"`
}

type asnValue struct {
	String string
}

func (a *asnValue) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil
	}
	if data[0] == '"' {
		return json.Unmarshal(data, &a.String)
	}
	for _, character := range data {
		if character < '0' || character > '9' {
			return errors.New("ASN must be a string or nonnegative integer")
		}
	}
	a.String = string(data)
	return nil
}

type discovery struct {
	Targets          []Target
	EncodingFallback string
	ResponseBytes    int64
}

type discoveryWire struct {
	Client  json.RawMessage `json:"client"`
	Targets json.RawMessage `json:"targets"`
}

type targetWire struct {
	Name     string   `json:"name"`
	URL      string   `json:"url"`
	Location location `json:"location"`
}

type tokenRefresher interface {
	RefreshToken(context.Context, string) (string, error)
}

type discoverer struct {
	transport *httpTransport
	endpoint  string
	token     string
	refresher tokenRefresher

	mu    sync.Mutex
	cache *discovery
}

func (d *discoverer) discover(ctx context.Context) (*discovery, error) {
	result, status, err := d.request(ctx, d.token)
	if err == nil {
		return result, nil
	}
	if status != http.StatusUnauthorized && status != http.StatusForbidden || d.refresher == nil {
		return nil, err
	}
	// Exactly one authorized refresh and one retry are permitted. No homepage
	// or JavaScript scraping is performed.
	refreshed, refreshErr := d.refresher.RefreshToken(ctx, d.token)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if refreshErr != nil && (errors.Is(refreshErr, context.Canceled) || errors.Is(refreshErr, context.DeadlineExceeded)) {
		return nil, refreshErr
	}
	if refreshErr != nil || refreshed == "" || refreshed == d.token {
		return nil, errors.New("discovery token refresh failed or returned an unchanged token")
	}
	result, _, retryErr := d.request(ctx, refreshed)
	if retryErr != nil {
		return nil, retryErr
	}
	d.token = refreshed
	return result, nil
}

func (d *discoverer) request(ctx context.Context, token string) (*discovery, int, error) {
	endpoint, err := discoveryURL(d.endpoint, token)
	if err != nil {
		return nil, 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, errors.New("construct discovery request failed")
	}
	request.Header.Set("User-Agent", d.transport.userAgent())
	response, err := d.transport.do(ctx, request)
	if err != nil {
		return nil, 0, fmt.Errorf("discovery request failed: %w", err)
	}
	defer response.close()
	status := response.StatusCode
	if status != http.StatusOK && status != http.StatusNotModified {
		_, _ = drainResponse(response)
		if status == http.StatusTooManyRequests {
			return nil, status, errors.New("discovery refused by rate limiting (429)")
		}
		return nil, status, fmt.Errorf("discovery returned HTTP %d", status)
	}
	if status == http.StatusNotModified {
		defer func() { _ = response.Body.Close() }()
		d.mu.Lock()
		cached := d.cache
		d.mu.Unlock()
		if cached == nil {
			return nil, status, errors.New("discovery returned 304 without a validated cache")
		}
		cachedResult := *cached
		cachedResult.ResponseBytes = 0
		return &cachedResult, status, nil
	}
	body, err := readBounded(response, maxDiscoveryBytes)
	if err != nil {
		return nil, status, fmt.Errorf("discovery response invalid: %w", err)
	}
	parsed, err := decodeDiscovery(body)
	if err != nil {
		return nil, status, err
	}
	parsed.ResponseBytes = int64(len(body))
	d.mu.Lock()
	d.cache = parsed
	d.mu.Unlock()
	return parsed, status, nil
}

func discoveryURL(endpoint, token string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", errors.New("discovery endpoint must be an absolute HTTPS URL without userinfo or fragment")
	}
	if parsed.RawQuery != "" {
		return "", errors.New("discovery endpoint must not contain a query")
	}
	query := "https=true&token=" + url.QueryEscape(token) + "&urlCount=5"
	copy := *parsed
	copy.RawQuery = query
	return copy.String(), nil
}

func decodeDiscovery(body []byte) (*discovery, error) {
	// RawMessage retains the original URL string bytes even when another
	// display-only string contains Latin-1. Such a URL is rejected before the
	// Latin-1 fallback can transform it.
	var original discoveryWire
	if err := json.Unmarshal(body, &original); err != nil {
		return nil, errors.New("discovery response is not exactly one valid JSON object")
	}
	if len(original.Client) == 0 || bytes.Equal(original.Client, []byte("null")) || len(original.Targets) == 0 || bytes.Equal(original.Targets, []byte("null")) {
		return nil, errors.New("discovery response requires client and targets")
	}
	var originalTargets []json.RawMessage
	if err := json.Unmarshal(original.Targets, &originalTargets); err != nil {
		return nil, errors.New("discovery targets must be an array")
	}
	invalidURLs := make(map[int]bool)
	for index, rawTarget := range originalTargets {
		var fields map[string]json.RawMessage
		if json.Unmarshal(rawTarget, &fields) == nil {
			if rawURL, ok := fields["url"]; ok && !utf8.Valid(rawURL) {
				invalidURLs[index] = true
			}
		}
	}

	fallback := ""
	decodedBody := body
	if !utf8.Valid(body) {
		decodedBody = latin1ToUTF8(body)
		fallback = "latin-1"
	}
	var wire discoveryWire
	if err := json.Unmarshal(decodedBody, &wire); err != nil {
		return nil, errors.New("discovery response decode failed")
	}
	var client clientMetadata
	if err := json.Unmarshal(wire.Client, &client); err != nil {
		return nil, errors.New("discovery client metadata is invalid")
	}
	var rawTargets []targetWire
	if err := json.Unmarshal(wire.Targets, &rawTargets); err != nil {
		return nil, errors.New("discovery target metadata is invalid")
	}
	targets := make([]Target, 0, len(rawTargets))
	for index, raw := range rawTargets {
		if invalidURLs[index] {
			continue
		}
		parsed, err := validateTargetURL(raw.URL)
		if err != nil {
			continue
		}
		targets = append(targets, Target{
			ID:       len(targets),
			URL:      raw.URL,
			Host:     parsed.Hostname(),
			Location: raw.Location,
		})
	}
	if len(targets) == 0 {
		return nil, errors.New("discovery returned no valid HTTPS speedtest targets")
	}
	return &discovery{Targets: targets, EncodingFallback: fallback}, nil
}

func latin1ToUTF8(input []byte) []byte {
	output := make([]byte, 0, len(input)*2)
	for _, value := range input {
		output = append(output, []byte(string(rune(value)))...)
	}
	return output
}

func validateTargetURL(raw string) (*url.URL, error) {
	if raw == "" || !utf8.ValidString(raw) || !isASCII(raw) {
		return nil, errors.New("target URL must be valid ASCII")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Path != "/speedtest" || parsed.RawPath != "" {
		return nil, errors.New("target must be an absolute HTTPS /speedtest URL")
	}
	return parsed, nil
}

func isASCII(value string) bool {
	for _, character := range value {
		if character > 127 {
			return false
		}
	}
	return true
}

func rangeURL(target Target, upperInclusive int64) (string, error) {
	if upperInclusive < 0 || upperInclusive >= maxObjectSize {
		return "", errors.New("inclusive range upper bound is outside the 25 MiB object")
	}
	parsed, err := validateTargetURL(target.URL)
	if err != nil {
		return "", err
	}
	copy := *parsed
	copy.Path = "/speedtest/range/0-" + strconv.FormatInt(upperInclusive, 10)
	copy.RawPath = ""
	return copy.String(), nil
}

func wholeURL(target Target) (string, error) {
	if _, err := validateTargetURL(target.URL); err != nil {
		return "", err
	}
	return target.URL, nil
}

func sanitizeTargets(targets []Target) []SanitizedTarget {
	result := make([]SanitizedTarget, 0, len(targets))
	for _, target := range targets {
		result = append(result, SanitizedTarget{ID: target.ID, Host: target.Host, Location: target.Location})
	}
	return result
}

func safeTargetName(target Target) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "target %d (%s)", target.ID, target.Host)
	return builder.String()
}
