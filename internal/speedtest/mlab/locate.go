package mlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	v2 "github.com/m-lab/locate/api/v2"
	"github.com/m-lab/ndt7-client-go"
	"github.com/mihakralj/vyview/internal/speedtest/netutil"
)

const maxLocateResponseBytes = 1 << 19

// LocateSchedule carries scheduling hints without retaining a signed follow-up URL.
type LocateSchedule struct {
	NotBefore  *time.Time `json:"nbf,omitempty"`
	Expires    *time.Time `json:"exp,omitempty"`
	URL        string     `json:"url,omitempty"`
	RetryAfter string     `json:"retry_after,omitempty"`
}

// LocateError exposes a sanitized status while retaining retry metadata separately.
type LocateError struct {
	Code     string
	Status   int
	Detail   string
	Schedule *LocateSchedule
	cause    error
}

func (e *LocateError) Error() string {
	message := "Locate"
	if e.Status != 0 {
		message = fmt.Sprintf("Locate HTTP %d", e.Status)
	}
	if e.Detail != "" {
		message += ": " + Redact(e.Detail)
	}
	return message
}

func (e *LocateError) Unwrap() error { return e.cause }

type locatorOptions struct {
	priorityToken string
	filters       Filters
	ipVersion     string
	sourceIP      netip.Addr
	version       string
}

type httpLocator struct {
	baseURL       *url.URL
	userAgent     string
	authorization string
	httpClient    *http.Client
	mu            sync.Mutex
	schedule      *LocateSchedule
}

func dialNetwork(ipVersion string, sourceIP netip.Addr, network string) string {
	switch ipVersion {
	case "4":
		return "tcp4"
	case "6":
		return "tcp6"
	default:
		if sourceIP.IsValid() {
			if sourceIP.Unmap().Is4() {
				return "tcp4"
			}
			return "tcp6"
		}
		return network
	}
}

func newLocateHTTPTransport(ipVersion string, sourceIP netip.Addr) *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 64 << 10
	transport.ResponseHeaderTimeout = 15 * time.Second
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	if sourceIP.IsValid() {
		dialer.LocalAddr = &net.TCPAddr{IP: net.IP(sourceIP.Unmap().AsSlice())}
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return netutil.SafeDialContext(dialer, dialNetwork(ipVersion, sourceIP, network))(ctx, network, address)
	}
	return transport
}

// newOfficialLocator configures discovery for the official NDT7 client. Only
// discovery is implemented here; measurement remains in ndt7-client-go.
func newOfficialLocator(options locatorOptions) (ndt7.Locator, error) {
	base, err := url.Parse("https://locate.measurementlab.net/v2/nearest/")
	if err != nil {
		return nil, fmt.Errorf("shared Locate configuration: %w", err)
	}
	if options.priorityToken != "" {
		base, err = url.Parse(priorityLocateBase)
		if err != nil {
			return nil, fmt.Errorf("priority Locate configuration: %w", err)
		}
	}
	query := base.Query()
	if options.filters.Country != "" {
		query.Set("country", strings.ToUpper(options.filters.Country))
	}
	if options.filters.Region != "" {
		query.Set("region", strings.ToUpper(options.filters.Region))
	}
	for _, site := range options.filters.Sites {
		query.Add("site", site)
	}
	if options.filters.Org != "" {
		query.Set("org", options.filters.Org)
	}
	if options.filters.MachineType != "" {
		query.Set("machine-type", options.filters.MachineType)
	}
	base.RawQuery = query.Encode()
	transport := newLocateHTTPTransport(options.ipVersion, options.sourceIP)
	return &httpLocator{
		baseURL:       base,
		userAgent:     ndt7.MakeUserAgent(applicationName, options.version),
		authorization: options.priorityToken,
		httpClient:    &http.Client{Transport: locateTransport{base: transport}, CheckRedirect: secureLocateRedirect},
	}, nil
}

func (l *httpLocator) Nearest(ctx context.Context, service string) ([]v2.Target, error) {
	defer l.CloseIdleConnections()
	l.setSchedule(nil)
	requestURL := *l.baseURL
	requestURL.Path = path.Join(requestURL.Path, service)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return nil, &LocateError{Code: "request_failed", Detail: Redact(err.Error()), cause: err}
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", l.userAgent)
	if l.authorization != "" {
		request.Header.Set("Authorization", "Bearer "+l.authorization)
	}
	response, err := l.httpClient.Do(request)
	if err != nil {
		return nil, &LocateError{Code: "request_failed", Detail: Redact(err.Error()), cause: err}
	}
	if response.Body == nil {
		response.Body = http.NoBody
	}
	defer func() { _ = response.Body.Close() }()

	schedule := &LocateSchedule{}
	if retryAfter := cleanMetadata(response.Header.Get("Retry-After")); retryAfter != "" {
		schedule.RetryAfter = retryAfter
	}
	body, err := readBoundedLocateBody(response.Body)
	if err != nil {
		return nil, l.failure(&LocateError{Code: "read_failed", Status: response.StatusCode, Detail: "could not read Locate response", Schedule: schedule, cause: err})
	}
	if len(body) > maxLocateResponseBytes {
		return nil, l.failure(&LocateError{Code: "response_too_large", Status: response.StatusCode, Detail: "Locate response exceeds 512 KiB", Schedule: schedule})
	}

	if response.StatusCode == http.StatusNoContent {
		return nil, l.failure(&LocateError{Code: "no_capacity", Status: response.StatusCode, Detail: "no NDT7 capacity available", Schedule: schedule})
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, l.failure(&LocateError{Code: httpErrorCode(response.StatusCode), Status: response.StatusCode, Detail: "empty response", Schedule: schedule})
	}

	var reply v2.NearestResult
	if err := json.Unmarshal(body, &reply); err != nil {
		// Never include an unstructured body: it can contain URLs or credentials.
		detail := "malformed JSON response"
		if response.StatusCode != http.StatusOK {
			detail = "unstructured error response"
		}
		return nil, l.failure(&LocateError{Code: httpErrorCode(response.StatusCode), Status: response.StatusCode, Detail: detail, Schedule: schedule, cause: err})
	}
	schedule = mergeLocateSchedule(schedule, reply.NextRequest)
	l.setSchedule(schedule)

	if response.StatusCode != http.StatusOK {
		detail := "request rejected"
		if reply.Error != nil {
			detail = structuredLocateDetail(reply.Error)
		}
		return nil, l.failure(&LocateError{Code: httpErrorCode(response.StatusCode), Status: response.StatusCode, Detail: detail, Schedule: schedule})
	}
	if len(reply.Results) == 0 {
		detail := "no NDT7 targets available"
		if reply.Error != nil {
			detail = structuredLocateDetail(reply.Error)
		}
		return nil, l.failure(&LocateError{Code: "no_capacity", Status: response.StatusCode, Detail: detail, Schedule: schedule})
	}
	return reply.Results, nil
}

// CloseIdleConnections releases any idle connections held by the Locate HTTP client.
func (l *httpLocator) CloseIdleConnections() {
	if l != nil && l.httpClient != nil {
		l.httpClient.CloseIdleConnections()
	}
}

// LastSchedule returns a copy of scheduling metadata from the latest response.
func (l *httpLocator) LastSchedule() *LocateSchedule {
	l.mu.Lock()
	defer l.mu.Unlock()
	return copyLocateSchedule(l.schedule)
}

func (l *httpLocator) setSchedule(schedule *LocateSchedule) {
	l.mu.Lock()
	l.schedule = copyLocateSchedule(schedule)
	l.mu.Unlock()
}

func (l *httpLocator) failure(err *LocateError) error {
	l.setSchedule(err.Schedule)
	return err
}

func readBoundedLocateBody(body io.Reader) ([]byte, error) {
	// The extra byte distinguishes an exact 512 KiB response from an oversized
	// valid JSON prefix followed by whitespace or any other data.
	return io.ReadAll(io.LimitReader(body, maxLocateResponseBytes+1))
}

func mergeLocateSchedule(schedule *LocateSchedule, next *v2.NextRequest) *LocateSchedule {
	if next == nil {
		return schedule
	}
	if !next.NotBefore.IsZero() {
		value := next.NotBefore.UTC()
		schedule.NotBefore = &value
	}
	if !next.Expires.IsZero() {
		value := next.Expires.UTC()
		schedule.Expires = &value
	}
	if next.URL != "" {
		schedule.URL = "redacted"
	}
	return schedule
}

func copyLocateSchedule(schedule *LocateSchedule) *LocateSchedule {
	if schedule == nil || (schedule.NotBefore == nil && schedule.Expires == nil && schedule.URL == "" && schedule.RetryAfter == "") {
		return nil
	}
	copyOfSchedule := *schedule
	return &copyOfSchedule
}

func structuredLocateDetail(problem *v2.Error) string {
	parts := []string{}
	if problem.Title != "" {
		parts = append(parts, cleanMetadata(problem.Title))
	}
	if problem.Detail != "" {
		parts = append(parts, cleanMetadata(problem.Detail))
	}
	if len(parts) == 0 {
		return "structured request rejection"
	}
	return Redact(strings.Join(parts, ": "))
}

func httpErrorCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusOK:
		return "invalid_response"
	default:
		return "http_error"
	}
}

type locateTransport struct {
	base http.RoundTripper
}

func (t locateTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" {
		return nil, fmt.Errorf("Locate request to non-HTTPS URL rejected")
	}
	clone := request.Clone(request.Context())
	clone.Header = request.Header.Clone()
	clone.Header.Set("Accept", "application/json")
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func (t locateTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func normalizeHTTPSHost(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || port == "443" {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(host, port)
}

func normalizeLocateURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	normalized := *u
	normalized.Scheme = strings.ToLower(normalized.Scheme)
	if normalized.Scheme == "https" {
		normalized.Host = normalizeHTTPSHost(&normalized)
	} else {
		normalized.Host = strings.ToLower(normalized.Host)
	}
	if normalized.Path == "" {
		normalized.Path = "/"
	}
	normalized.Fragment = ""
	return normalized.String()
}

func secureLocateRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("Locate redirect limit exceeded")
	}
	if request == nil || request.URL == nil || request.URL.Scheme != "https" {
		return fmt.Errorf("Locate redirect to non-HTTPS URL rejected")
	}
	if len(via) == 0 {
		return nil
	}
	target := normalizeLocateURL(request.URL)
	for _, previous := range via {
		if previous == nil || previous.URL == nil || previous.URL.Scheme != "https" {
			return fmt.Errorf("Locate redirect from non-HTTPS URL rejected")
		}
		if normalizeLocateURL(previous.URL) == target {
			return fmt.Errorf("Locate redirect loop detected")
		}
	}
	if normalizeHTTPSHost(via[0].URL) != normalizeHTTPSHost(request.URL) {
		request.Header.Del("Authorization")
	}
	return nil
}
