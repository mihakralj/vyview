package cloudflare

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	// non-cryptographic speedtest payload/jitter
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/netutil"
)

const maxUploadResponseBytes uint64 = 64 << 10

var errLocalByteBudget = errors.New("local byte reservation budget exhausted")

type HTTPError struct {
	Status     int
	RetryAfter string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("measurement endpoint returned HTTP %d", e.Status)
}

// RetryAfterUntil returns the server's valid Retry-After deadline.
func (e *HTTPError) RetryAfterUntil(now time.Time) (time.Time, bool) {
	if e == nil || e.Status != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	return parseRetryAfterUntil(e.RetryAfter, now)
}

type BodyError struct {
	Kind     string
	Expected uint64
	Observed uint64
	Upload   bool
	Response bool
}

func (e *BodyError) Error() string {
	if e.Upload && e.Response {
		return fmt.Sprintf("upload response body %s: limit %d bytes, observed %d", e.Kind, e.Expected, e.Observed)
	}
	direction := "download"
	if e.Upload {
		direction = "upload request"
	}
	return fmt.Sprintf("%s body %s: expected exactly %d bytes, observed %d", direction, e.Kind, e.Expected, e.Observed)
}

type ledger struct {
	mu        sync.Mutex
	max       uint64
	attempted uint64
}

func (l *ledger) reserve(bytes uint64, parallel int) error {
	if parallel < 1 {
		return errors.New("parallel reservation must be positive")
	}
	if bytes != 0 && uint64(parallel) > math.MaxUint64/bytes {
		return errLocalByteBudget
	}
	reservation := bytes * uint64(parallel)
	l.mu.Lock()
	defer l.mu.Unlock()
	if reservation > l.max-l.attempted {
		return errLocalByteBudget
	}
	l.attempted += reservation
	return nil
}

func (l *ledger) snapshot() (attempted, remaining uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempted, l.max - l.attempted
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type countingReader struct {
	reader   io.Reader
	consumed atomic.Uint64
}

func (r *countingReader) Read(p []byte) (int, error) {
	count, err := r.reader.Read(p)
	if count > 0 {
		r.consumed.Add(uint64(count))
	}
	return count, err
}

type trace struct {
	mu               sync.Mutex
	fetchStart       time.Time
	requestStart     time.Time
	responseStart    time.Time
	finalHeaders     time.Time
	responseEnd      time.Time
	wroteRequest     time.Time
	connectionReused bool
	dnsStart         time.Time
	connectStarts    map[string]time.Time
	tlsStarts        []time.Time
	events           []TraceEvent
}

func newTrace(start time.Time) *trace {
	return &trace{fetchStart: start, connectStarts: make(map[string]time.Time), events: make([]TraceEvent, 0, 12)}
}

func (t *trace) add(name string, at time.Time) {
	t.mu.Lock()
	t.events = append(t.events, TraceEvent{Name: name, At: at})
	t.mu.Unlock()
}

func (t *trace) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			t.mu.Lock()
			t.dnsStart = time.Now().UTC()
			t.events = append(t.events, TraceEvent{Name: "dns_start", At: t.dnsStart})
			t.mu.Unlock()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			t.mu.Lock()
			now := time.Now().UTC()
			duration := milliseconds(now.Sub(t.dnsStart))
			t.events = append(t.events, TraceEvent{Name: "dns_done", At: now, DurationMS: &duration})
			t.mu.Unlock()
		},
		ConnectStart: func(network, address string) {
			t.mu.Lock()
			now := time.Now().UTC()
			t.connectStarts[network+"\x00"+address] = now
			t.events = append(t.events, TraceEvent{Name: "connect_start", At: now})
			t.mu.Unlock()
		},
		ConnectDone: func(network, address string, _ error) {
			t.mu.Lock()
			now := time.Now().UTC()
			key := network + "\x00" + address
			duration := milliseconds(now.Sub(t.connectStarts[key]))
			delete(t.connectStarts, key)
			t.events = append(t.events, TraceEvent{Name: "connect_done", At: now, DurationMS: &duration})
			t.mu.Unlock()
		},
		TLSHandshakeStart: func() {
			t.mu.Lock()
			now := time.Now().UTC()
			t.tlsStarts = append(t.tlsStarts, now)
			t.events = append(t.events, TraceEvent{Name: "tls_handshake_start", At: now})
			t.mu.Unlock()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			t.mu.Lock()
			now := time.Now().UTC()
			var started time.Time
			if len(t.tlsStarts) > 0 {
				started = t.tlsStarts[0]
				t.tlsStarts = t.tlsStarts[1:]
			}
			duration := milliseconds(now.Sub(started))
			t.events = append(t.events, TraceEvent{Name: "tls_handshake_done", At: now, DurationMS: &duration})
			t.mu.Unlock()
		},
		GetConn: func(string) { t.add("get_conn", time.Now().UTC()) },
		GotConn: func(info httptrace.GotConnInfo) {
			t.mu.Lock()
			t.connectionReused = info.Reused
			t.events = append(t.events, TraceEvent{Name: "got_conn", At: time.Now().UTC(), Reused: info.Reused, WasIdle: info.WasIdle})
			t.mu.Unlock()
		},
		WroteHeaders: func() {
			t.mu.Lock()
			t.requestStart = time.Now().UTC()
			t.events = append(t.events, TraceEvent{Name: "wrote_headers", At: t.requestStart})
			t.mu.Unlock()
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			t.mu.Lock()
			t.wroteRequest = time.Now().UTC()
			t.events = append(t.events, TraceEvent{Name: "wrote_request", At: t.wroteRequest})
			t.mu.Unlock()
		},
		GotFirstResponseByte: func() {
			t.mu.Lock()
			t.responseStart = time.Now().UTC()
			t.events = append(t.events, TraceEvent{Name: "got_first_response_byte", At: t.responseStart})
			t.mu.Unlock()
		},
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			t.mu.Lock()
			t.events = append(t.events, TraceEvent{Name: "got_1xx_response", At: time.Now().UTC(), Code: code})
			t.mu.Unlock()
			return nil
		},
	}
}

func (t *trace) snapshot() (requestStart, responseStart, finalHeaders, responseEnd *time.Time, reused bool, events []TraceEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	requestStart = timePointer(t.requestStart)
	responseStart = timePointer(t.responseStart)
	finalHeaders = timePointer(t.finalHeaders)
	responseEnd = timePointer(t.responseEnd)
	return requestStart, responseStart, finalHeaders, responseEnd, t.connectionReused, append([]TraceEvent(nil), t.events...)
}

func timePointer(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	copy := value
	return &copy
}

type transport struct {
	cfg     Config
	client  *http.Client
	targets []string
	ledger  ledger

	targetMu sync.Mutex
	targetIx map[Direction]int
}

func newTransport(cfg Config) (*transport, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	client := cfg.Client
	if client == nil {
		var err error
		client, err = newHTTPClient(cfg)
		if err != nil {
			return nil, err
		}
	}
	// Never follow measurement redirects: bearer tokens must not cross origins
	// or reach plaintext, and redirects are not part of the endpoint contract.
	safeClient := *client
	safeClient.CheckRedirect = rejectRedirect
	client = &safeClient
	return &transport{
		cfg:     cfg,
		client:  client,
		targets: append([]string(nil), cfg.Targets...),
		ledger:  ledger{max: cfg.MaxTotalBytes},
		targetIx: map[Direction]int{
			Latency:  rand.IntN(len(cfg.Targets)), //nolint:gosec // G404: non-cryptographic target rotation offset
			Download: rand.IntN(len(cfg.Targets)), //nolint:gosec // G404: non-cryptographic target rotation offset
			Upload:   rand.IntN(len(cfg.Targets)), //nolint:gosec // G404: non-cryptographic target rotation offset
		},
	}, nil
}

func rejectRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func (t *transport) nextTarget(direction Direction) (int, string) {
	t.targetMu.Lock()
	defer t.targetMu.Unlock()
	index := t.targetIx[direction]
	target := t.targets[index]
	t.targetIx[direction] = (index + 1) % len(t.targets)
	return index, target
}

func readExactBody(body io.Reader, expected uint64) (uint64, error) {
	if expected >= math.MaxInt64 {
		return 0, errors.New("requested body is too large for exact streaming validation")
	}
	count, err := io.CopyN(io.Discard, body, int64(expected)+1)
	observed := uint64(max(count, 0))
	if count > int64(expected) {
		return observed, &BodyError{Kind: "overlong", Expected: expected, Observed: observed}
	}
	if errors.Is(err, io.EOF) && count == int64(expected) {
		return observed, nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return observed, err
	}
	return observed, &BodyError{Kind: "short", Expected: expected, Observed: observed}
}

type attemptResult struct {
	sample Sample
	err    error
}

func (t *transport) single(ctx context.Context, direction Direction, bytes uint64, during string) (Sample, error) {
	// doSingle is split from the typed error path by performSingle so Sample
	// never contains an error string that could accidentally expose credentials.
	return t.performSingle(ctx, direction, bytes, during, -1)
}

func (t *transport) performSingle(ctx context.Context, direction Direction, bytes uint64, during string, requestIndex int) (Sample, error) {
	var captured error
	// The status/body error is attached by doSingleWithError; keeping this
	// wrapper small makes every request use the same construction path.
	sample := t.doSingleWithError(ctx, direction, bytes, during, requestIndex, &captured)
	return sample, captured
}

func (t *transport) doSingleWithError(ctx context.Context, direction Direction, bytes uint64, during string, requestIndex int, captured *error) Sample {
	start := time.Now().UTC()
	sample := Sample{Direction: direction, Bytes: bytes, Parallel: 1, MeasTime: start, ServerTimeMS: -1, During: during}
	targetIndex, target := t.nextTarget(direction)
	sample.TargetIndex = targetIndex
	u, _ := url.Parse(target)
	if direction == Upload && during == "" {
		u.Path = "/__up"
	} else {
		u.Path = "/__down"
	}
	query := make(url.Values)
	query.Set("bytes", strconv.FormatUint(bytes, 10))
	if during != "" {
		query.Set("during", during)
	}
	if requestIndex >= 0 {
		query.Set("req", strconv.Itoa(requestIndex))
	}
	u.RawQuery = query.Encode()
	tr := newTrace(start)
	requestContext, requestCancel := context.WithCancel(httptrace.WithClientTrace(ctx, tr.clientTrace()))
	defer requestCancel()
	if t.cfg.RequestTimeout > 0 {
		var cancel context.CancelFunc
		requestContext, cancel = context.WithTimeout(requestContext, t.cfg.RequestTimeout)
		defer cancel()
	}
	method := http.MethodGet
	var body io.Reader
	var uploadBody *countingReader
	if direction == Upload && during == "" {
		if bytes > math.MaxInt64 {
			sample.DiscardReason = "request_construction"
			*captured = errors.New("upload size exceeds limit")
			return sample
		}
		method = http.MethodPost
		uploadBody = &countingReader{reader: io.LimitReader(zeroReader{}, int64(bytes))}
		body = uploadBody
	}
	req, err := http.NewRequestWithContext(requestContext, method, u.String(), body)
	if err != nil {
		sample.DiscardReason = "request_construction"
		*captured = err
		return sample
	}
	req.Header.Set("Accept-Encoding", "identity")
	if direction == Upload && during == "" {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = int64(bytes) //nolint:gosec // G115: bytes <= math.MaxInt64 verified above
	}
	if t.cfg.Mode == "provisioned" {
		req.Header.Set("Authorization", "Bearer "+t.cfg.Token)
	}
	resp, err := t.client.Do(req)
	tr.mu.Lock()
	tr.finalHeaders = time.Now().UTC()
	tr.events = append(tr.events, TraceEvent{Name: "client_do_return", At: tr.finalHeaders})
	tr.mu.Unlock()
	if err != nil {
		if uploadBody != nil {
			sample.ObservedBytes = uploadBody.consumed.Load()
		}
		err = preserveContextError(ctx, requestContext, err)
		sample.DiscardReason = classifyRequestError(err)
		sample.RequestStart, sample.ResponseStart, sample.FinalHeaders, sample.ResponseEnd, sample.ConnectionReused, sample.TraceEvents = tr.snapshot()
		*captured = err
		return sample
	}
	sample.Protocol = resp.Proto
	sample.ServerTimeMS = parseServerTiming(resp.Header.Values("Server-Timing"))
	var observed uint64
	if uploadBody != nil {
		observed = uploadBody.consumed.Load()
	}
	if resp.StatusCode == http.StatusOK {
		if uploadBody != nil {
			if observed != bytes {
				err = &BodyError{Kind: "short", Expected: bytes, Observed: observed, Upload: true}
				requestCancel()
			}
			drained, responseErr := io.CopyN(io.Discard, resp.Body, int64(maxUploadResponseBytes+1))
			if errors.Is(responseErr, io.EOF) {
				responseErr = nil
			} else if responseErr == nil && drained > int64(maxUploadResponseBytes) {
				responseErr = &BodyError{Kind: "overlong", Expected: maxUploadResponseBytes, Observed: uint64(max(drained, 0)), Upload: true, Response: true}
				requestCancel()
			}
			if err == nil {
				err = responseErr
			}
		} else if bytes > 0 {
			mediaType, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if parseErr != nil || mediaType != "application/octet-stream" {
				err = errors.New("download response Content-Type must be application/octet-stream")
			} else {
				observed, err = readExactBody(resp.Body, bytes)
			}
		} else {
			observed, err = readExactBody(resp.Body, 0)
		}
	} else {
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
	}
	closeErr := resp.Body.Close()
	if uploadBody != nil {
		observed = uploadBody.consumed.Load()
	}
	tr.mu.Lock()
	tr.responseEnd = time.Now().UTC()
	tr.events = append(tr.events, TraceEvent{Name: "body_eof_and_close", At: tr.responseEnd})
	tr.mu.Unlock()
	sample.ObservedBytes = observed
	sample.RequestStart, sample.ResponseStart, sample.FinalHeaders, sample.ResponseEnd, sample.ConnectionReused, sample.TraceEvents = tr.snapshot()
	if resp.StatusCode != http.StatusOK {
		sample.DiscardReason = "http_status"
		*captured = &HTTPError{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
		return sample
	}
	if err == nil {
		err = closeErr
	}
	if err != nil {
		err = preserveContextError(ctx, requestContext, err)
		sample.DiscardReason = classifyRequestError(err)
		*captured = err
	}
	return sample
}

func (t *transport) batch(ctx context.Context, direction Direction, bytes uint64, parallel int) (Sample, error) {
	if parallel < 1 || parallel > MaxParallel {
		return Sample{Direction: direction, Bytes: bytes, ServerTimeMS: -1, DiscardReason: "invalid_parallelism"}, fmt.Errorf("parallel must be between 1 and %d", MaxParallel)
	}
	if parallel == 1 {
		return t.single(ctx, direction, bytes, "")
	}
	batchContext, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan attemptResult, parallel)
	for index := 0; index < parallel; index++ {
		go func(index int) {
			sample, err := t.performSingle(batchContext, direction, bytes, "", index)
			results <- attemptResult{sample: sample, err: err}
		}(index)
	}
	samples := make([]Sample, 0, parallel)
	var firstErr error
	for range parallel {
		result := <-results
		samples = append(samples, result.sample)
		if result.err != nil {
			if firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(result.err, context.Canceled)) {
				firstErr = result.err
			}
			cancel()
		}
	}
	if firstErr != nil {
		failed := Sample{Direction: direction, Bytes: bytes * uint64(parallel), Parallel: parallel, ServerTimeMS: -1, DiscardReason: "parallel_member_failed"}
		for _, sample := range samples {
			failed.ObservedBytes += sample.ObservedBytes
			failed.TargetIndices = append(failed.TargetIndices, sample.TargetIndex)
			if !sample.MeasTime.IsZero() && (failed.MeasTime.IsZero() || sample.MeasTime.Before(failed.MeasTime)) {
				failed.MeasTime = sample.MeasTime
			}
		}
		if failed.MeasTime.IsZero() {
			failed.MeasTime = time.Now().UTC()
		}
		return failed, firstErr
	}
	return aggregateBatch(direction, bytes, samples, t.cfg.EstimatedServer, 0)
}

func preserveContextError(parent, requestContext context.Context, err error) error {
	if parentErr := parent.Err(); parentErr != nil {
		return parentErr
	}
	if requestErr := requestContext.Err(); requestErr != nil {
		// A locally canceled early upload must retain its short-body error;
		// actual deadlines and transport-reported cancellation remain canonical.
		if errors.Is(requestErr, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return requestErr
		}
	}
	return err
}

func classifyRequestError(err error) string {
	var httpError *HTTPError
	var bodyError *BodyError
	switch {
	case errors.As(err, &httpError):
		return "http_status"
	case errors.As(err, &bodyError):
		return "body_length"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "request_timeout"
	default:
		return "request_failed"
	}
}

func errorCode(err error, mode string) string {
	var httpError *HTTPError
	if errors.As(err, &httpError) {
		switch httpError.Status {
		case 400:
			return "invalid_measurement_request"
		case 401:
			return "token_invalid_or_expired"
		case 403:
			return "source_ip_not_allowed"
		case 408:
			return "token_grace_period_exceeded"
		case 413:
			return "upload_body_too_large"
		case 429:
			if mode == "provisioned" {
				return "token_byte_budget_exhausted"
			}
			return "rate_limited"
		default:
			return "http_status"
		}
	}
	if errors.Is(err, errLocalByteBudget) {
		return "local_byte_budget"
	}
	return classifyRequestError(err)
}

func redact(value, token string) string {
	if token != "" {
		value = strings.ReplaceAll(value, token, "[REDACTED]")
		value = strings.ReplaceAll(value, "Bearer "+token, "Bearer [REDACTED]")
	}
	return value
}

func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		// A timer racing a deadline must not permit another reservation.
		return ctx.Err()
	}
}

func retryDelay(header string, now time.Time) time.Duration {
	const fallback = 5 * time.Second
	if strings.TrimSpace(header) == "" {
		return fallback
	}
	if seconds, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) && !math.IsNaN(seconds) {
		nanoseconds := seconds * float64(time.Second)
		if math.IsInf(nanoseconds, 0) || nanoseconds >= float64(math.MaxInt64) {
			return fallback
		}
		return time.Duration(nanoseconds)
	}
	if at, err := http.ParseTime(header); err == nil {
		if !at.After(now) {
			return 0
		}
		return at.Sub(now)
	}
	return fallback
}

const maxCloudflareRetryAfter = 24 * time.Hour

func parseRetryAfterUntil(header string, now time.Time) (time.Time, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return time.Time{}, false
	}
	capAt := now.Add(maxCloudflareRetryAfter)
	if seconds, err := strconv.ParseFloat(header, 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) && !math.IsNaN(seconds) {
		nanoseconds := seconds * float64(time.Second)
		if math.IsInf(nanoseconds, 0) || nanoseconds >= float64(maxCloudflareRetryAfter) {
			return capAt, true
		}
		return now.Add(time.Duration(nanoseconds)), true
	}
	if at, err := http.ParseTime(header); err == nil {
		if at.After(capAt) {
			return capAt, true
		}
		return at, true
	}
	return time.Time{}, false
}

func newHTTPClient(cfg Config) (*http.Client, error) {
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("load system roots: %w", err)
	}
	if roots == nil {
		roots = x509.NewCertPool()
	}
	if cfg.CACertificate != "" {
		contents, err := os.ReadFile(cfg.CACertificate)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}
		if !roots.AppendCertsFromPEM(contents) {
			return nil, errors.New("CA certificate file contained no valid PEM certificates")
		}
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if cfg.SourceIP != "" {
		ip, err := parseSourceIP(cfg.SourceIP, cfg.IPVersion)
		if err != nil {
			return nil, err
		}
		dialer.LocalAddr = &net.TCPAddr{IP: ip}
	}
	if cfg.Interface != "" {
		control, err := interfaceControl(cfg.Interface)
		if err != nil {
			return nil, err
		}
		dialer.Control = control
	}
	protocols := new(http.Protocols)
	tlsConfig := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	switch cfg.HTTPVersion {
	case "1":
		protocols.SetHTTP1(true)
		tlsConfig.NextProtos = []string{"http/1.1"}
	case "2":
		protocols.SetHTTP2(true)
		tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
			if state.NegotiatedProtocol != "h2" {
				return fmt.Errorf("server did not negotiate HTTP/2 (ALPN %q)", state.NegotiatedProtocol)
			}
			return nil
		}
	default:
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
	}
	network := "tcp"
	if cfg.IPVersion == "4" {
		network = "tcp4"
	} else if cfg.IPVersion == "6" {
		network = "tcp6"
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		Protocols:             protocols,
		TLSClientConfig:       tlsConfig,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		// 32 MiB of stream credit covers a 5 Gb/s, 50 ms bandwidth-delay
		// product on Cloudflare's shared HTTP/2 connection.
		HTTP2: &http.HTTP2Config{
			MaxReceiveBufferPerConnection: 64 << 20,
			MaxReceiveBufferPerStream:     32 << 20,
		},
		MaxIdleConns:           max(4, cfg.Parallel+1),
		MaxIdleConnsPerHost:    max(2, cfg.Parallel+1),
		MaxConnsPerHost:        max(2, cfg.Parallel+1),
		MaxResponseHeaderBytes: 64 << 10,
		DialContext:            netutil.SafeDialContext(dialer, network),
	}
	return &http.Client{Transport: transport, CheckRedirect: rejectRedirect}, nil
}
