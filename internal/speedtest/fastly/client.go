package fastly

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxMetadataBytes = 64 << 10
	maxAckBytes      = 128
	maxReportBytes   = 64 << 10
)

type httpStatusError struct {
	Status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("unexpected HTTP status %d", e.Status)
}

func refusalStatus(err error) *httpStatusError {
	var status *httpStatusError
	if errors.As(err, &status) && (status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden || status.Status == http.StatusTooManyRequests) {
		return status
	}
	return nil
}

type protocolClient struct {
	baseURL string
	client  *http.Client
	timeout time.Duration
	version string
}

func newProtocolClient(cfg Config, version string) (*protocolClient, error) {
	client := cfg.Client
	if client == nil {
		transport, err := newTransport(cfg)
		if err != nil {
			return nil, err
		}
		client = &http.Client{Transport: transport}
	}
	clone := *client
	clone.Timeout = 0
	clone.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &protocolClient{
		baseURL: cfg.BaseURL,
		client:  &clone,
		timeout: cfg.Timeout,
		version: version,
	}, nil
}

func newTransport(cfg Config) (http.RoundTripper, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if cfg.SourceIP != "" {
		sourceIP := net.ParseIP(cfg.SourceIP)
		if sourceIP == nil {
			return nil, fmt.Errorf("--source-ip must be a literal IP address")
		}
		dialer.LocalAddr = &net.TCPAddr{IP: sourceIP}
	}
	if cfg.Interface != "" {
		if _, err := net.InterfaceByName(cfg.Interface); err != nil {
			return nil, fmt.Errorf("interface %q is unavailable", cfg.Interface)
		}
		control, err := interfaceControl(cfg.Interface)
		if err != nil {
			return nil, err
		}
		dialer.Control = control
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	protocols := new(http.Protocols)
	switch cfg.HTTPVersion {
	case "1":
		protocols.SetHTTP1(true)
		tlsConfig.NextProtos = []string{"http/1.1"}
	case "2":
		protocols.SetHTTP2(true)
		tlsConfig.VerifyConnection = func(cs tls.ConnectionState) error {
			if cs.NegotiatedProtocol != "h2" {
				return fmt.Errorf("server did not negotiate HTTP/2")
			}
			return nil
		}
	default:
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            safeDialContext(cfg, dialer),
		DisableCompression:     true,
		MaxIdleConns:           16,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ExpectContinueTimeout:  time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig:        tlsConfig,
		Protocols:              protocols,
		// The default 4 MiB stream window caps a serial download near
		// 1.3 Gbit/s at 25 ms RTT. Allow a 10 Gbit/s bandwidth-delay
		// product without changing the HowFastly payloads or concurrency,
		// and bound aggregate buffered data across the loaded ping stream.
		HTTP2: &http.HTTP2Config{
			MaxReceiveBufferPerStream:     32 << 20,
			MaxReceiveBufferPerConnection: 32 << 20,
		},
	}
	return transport, nil
}

func effectiveIPVersion(cfg Config) string {
	if cfg.IPVersion == "4" || cfg.IPVersion == "6" {
		return cfg.IPVersion
	}
	if cfg.SourceIP != "" {
		if ip := net.ParseIP(cfg.SourceIP); ip != nil {
			if ip.To4() != nil {
				return "4"
			}
			if ip.To16() != nil {
				return "6"
			}
		}
	}
	return "auto"
}

func safeDialContext(cfg Config, dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	ipVersion := effectiveIPVersion(cfg)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("invalid dial address")
		}
		if ipVersion == "4" {
			network = "tcp4"
		} else if ipVersion == "6" {
			network = "tcp6"
		}
		var candidates []net.IP
		if ip := net.ParseIP(host); ip != nil {
			candidates = []net.IP{ip}
		} else {
			resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("name resolution failed")
			}
			for _, entry := range resolved {
				candidates = append(candidates, entry.IP)
			}
		}
		var lastErr error
		for _, ip := range candidates {
			if !allowedRemoteIP(ip) || !matchingFamily(ip, ipVersion) {
				continue
			}
			connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return connection, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("no permitted address for target")
	}
}

var specialUseNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func allowedRemoteIP(ip net.IP) bool {
	address, err := netip.ParseAddr(ip.String())
	if err != nil {
		return false
	}
	address = address.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, network := range specialUseNetworks {
		if network.Contains(address) {
			return false
		}
	}
	return true
}

func matchingFamily(ip net.IP, version string) bool {
	switch version {
	case "4":
		return ip.To4() != nil
	case "6":
		return ip.To4() == nil && ip.To16() != nil
	default:
		return true
	}
}

func (c *protocolClient) newRequest(ctx context.Context, method, route string, body io.Reader) (*http.Request, context.CancelFunc, error) {
	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	request, err := http.NewRequestWithContext(requestCtx, method, c.baseURL+route, body)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("construct request")
	}
	request.Header.Set("User-Agent", "vyview/"+c.version)
	return request, cancel, nil
}

func (c *protocolClient) ping(ctx context.Context) (elapsed time.Duration, appMS float64, value float64, err error) {
	request, cancel, err := c.newRequest(ctx, http.MethodGet, "/ping", nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer cancel()
	started := time.Now()
	response, err := c.client.Do(request)
	elapsed = time.Since(started)
	if err != nil {
		return elapsed, 0, 0, err
	}
	defer func() { _ = response.Body.Close() }()
	appMS = serverTimingAppMS(strings.Join(response.Header.Values("Server-Timing"), ","))
	if response.StatusCode != http.StatusNoContent {
		return elapsed, appMS, 0, &httpStatusError{Status: response.StatusCode}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	value = correctedLatency(elapsed, appMS)
	return elapsed, appMS, value, nil
}

func (c *protocolClient) download(ctx context.Context, bytes uint64) TransferSample {
	sample := TransferSample{Bytes: bytes, Status: "failed"}
	request, cancel, err := c.newRequest(ctx, http.MethodGet, "/down?bytes="+strconv.FormatUint(bytes, 10), nil)
	if err != nil {
		sample.Error = &ResultError{Phase: "transfer", Operation: "download", Kind: "request", Message: "could not construct request"}
		return sample
	}
	defer cancel()
	started := time.Now()
	response, err := c.client.Do(request)
	elapsed := time.Since(started)
	if err != nil {
		sample.ElapsedMS = durationMS(elapsed)
		sample.Error = transferNetworkError(request, err, "download")
		return sample
	}
	defer func() { _ = response.Body.Close() }()
	sample.AppMS = serverTimingAppMS(strings.Join(response.Header.Values("Server-Timing"), ","))
	if response.StatusCode != http.StatusOK {
		sample.ElapsedMS = durationMS(elapsed)
		sample.cause = &httpStatusError{Status: response.StatusCode}
		sample.Error = &ResultError{Phase: "transfer", Operation: "download", Kind: "http_status", Message: sample.cause.Error()}
		return sample
	}

	if bytes >= math.MaxInt64 {
		sample.Error = &ResultError{Phase: "transfer", Operation: "download", Kind: "request", Message: "requested download size exceeds limit"}
		return sample
	}
	buffer := make([]byte, 64<<10)
	limited := &io.LimitedReader{R: response.Body, N: int64(bytes) + 1}
	for {
		count, readErr := limited.Read(buffer)
		if count > 0 {
			sample.ActualBytes += uint64(count)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			sample.ElapsedMS = durationMS(time.Since(started))
			sample.Error = transferBodyError(request, readErr, "download", "read", "download body read failed")
			return sample
		}
	}
	totalElapsed := time.Since(started)
	sample.ElapsedMS = durationMS(totalElapsed)
	if sample.ActualBytes != bytes {
		sample.Error = &ResultError{Phase: "transfer", Operation: "download", Kind: "length", Message: fmt.Sprintf("download length mismatch: got %d, want %d", sample.ActualBytes, bytes)}
		return sample
	}
	rate := throughputMbps(bytes, totalElapsed, sample.AppMS)
	sample.Mbps = floatPointer(rate)
	sample.Status = "succeeded"
	return sample
}

type zeroReader struct{}

func (zeroReader) Read(buffer []byte) (int, error) {
	clear(buffer)
	return len(buffer), nil
}

type countingReader struct {
	reader io.Reader
	count  atomic.Uint64
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	count, err := r.reader.Read(buffer)
	if count > 0 {
		r.count.Add(uint64(count))
	}
	return count, err
}

func (c *protocolClient) upload(ctx context.Context, bytes uint64) TransferSample {
	sample := TransferSample{Bytes: bytes, Status: "failed"}
	if bytes > math.MaxInt64 {
		sample.Error = &ResultError{Phase: "transfer", Operation: "upload", Kind: "request", Message: "requested upload size exceeds limit"}
		return sample
	}
	counter := &countingReader{reader: io.LimitReader(zeroReader{}, int64(bytes))}
	request, cancel, err := c.newRequest(ctx, http.MethodPost, "/up", counter)
	if err != nil {
		sample.Error = &ResultError{Phase: "transfer", Operation: "upload", Kind: "request", Message: "could not construct request"}
		return sample
	}
	defer cancel()
	request.ContentLength = int64(bytes)
	started := time.Now()
	response, err := c.client.Do(request)
	elapsed := time.Since(started)
	sample.ElapsedMS = durationMS(elapsed)
	sample.ActualBytes = counter.count.Load()
	if err != nil {
		sample.Error = transferNetworkError(request, err, "upload")
		return sample
	}
	defer func() { _ = response.Body.Close() }()
	sample.AppMS = serverTimingAppMS(strings.Join(response.Header.Values("Server-Timing"), ","))
	if response.StatusCode != http.StatusOK {
		sample.cause = &httpStatusError{Status: response.StatusCode}
		sample.Error = &ResultError{Phase: "transfer", Operation: "upload", Kind: "http_status", Message: sample.cause.Error()}
		return sample
	}
	acknowledgment, err := readBounded(response.Body, maxAckBytes)
	if err != nil {
		sample.Error = transferBodyError(request, err, "upload", "acknowledgment", "invalid upload acknowledgment")
		return sample
	}
	acknowledged, err := strconv.ParseUint(string(acknowledgment), 10, 64)
	if err != nil || acknowledged != bytes || sample.ActualBytes != bytes {
		sample.Error = &ResultError{Phase: "transfer", Operation: "upload", Kind: "acknowledgment", Message: fmt.Sprintf("upload acknowledgment mismatch: want %d", bytes)}
		return sample
	}
	rate := throughputMbps(bytes, elapsed, sample.AppMS)
	sample.Mbps = floatPointer(rate)
	sample.Status = "succeeded"
	return sample
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}

type rawCoordinates struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type rawPOP struct {
	Code        *string         `json:"code"`
	Name        *string         `json:"name"`
	Group       *string         `json:"group"`
	Coordinates json.RawMessage `json:"coordinates"`
}

type rawMeta struct {
	IP          *string         `json:"ip"`
	ASN         *uint32         `json:"asn"`
	Org         *string         `json:"org"`
	City        *string         `json:"city"`
	Country     *string         `json:"country"`
	Coordinates json.RawMessage `json:"coordinates"`
	POP         *rawPOP         `json:"pop"`
	Protocol    *string         `json:"protocol"`
	Version     *string         `json:"version"`
	Cargo       *string         `json:"cargo"`
	Store       *string         `json:"store"`
}

func decodeCoordinates(raw json.RawMessage) (*Coordinates, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("missing coordinates")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var decoded rawCoordinates
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Latitude == nil || decoded.Longitude == nil {
		return nil, fmt.Errorf("invalid coordinates")
	}
	latitude, longitude := *decoded.Latitude, *decoded.Longitude
	if math.IsNaN(latitude) || math.IsInf(latitude, 0) || latitude < -90 || latitude > 90 ||
		math.IsNaN(longitude) || math.IsInf(longitude, 0) || longitude < -180 || longitude > 180 {
		return nil, fmt.Errorf("coordinates out of range")
	}
	return &Coordinates{Latitude: latitude, Longitude: longitude}, nil
}

func decodeMeta(body []byte) (MetaResponse, error) {
	var result MetaResponse
	decoder := json.NewDecoder(bytes.NewReader(body))
	var raw rawMeta
	if err := decoder.Decode(&raw); err != nil {
		return result, fmt.Errorf("invalid metadata JSON")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return result, fmt.Errorf("trailing metadata JSON")
	}
	if raw.IP == nil || raw.ASN == nil || raw.Org == nil || raw.City == nil || raw.Country == nil ||
		raw.POP == nil || raw.Protocol == nil || raw.Version == nil || raw.Cargo == nil ||
		raw.POP.Code == nil || raw.POP.Name == nil || raw.POP.Group == nil {
		return result, fmt.Errorf("metadata is missing required fields")
	}
	switch *raw.Protocol {
	case "", "HTTP/0.9", "HTTP/1.0", "HTTP/1.1", "HTTP/2", "HTTP/3":
	default:
		return result, fmt.Errorf("invalid metadata protocol")
	}
	coordinates, err := decodeCoordinates(raw.Coordinates)
	if err != nil {
		return result, err
	}
	popCoordinates, err := decodeCoordinates(raw.POP.Coordinates)
	if err != nil {
		return result, err
	}
	result = MetaResponse{
		IP: *raw.IP, ASN: *raw.ASN, Org: *raw.Org, City: *raw.City, Country: *raw.Country,
		Coordinates: coordinates,
		POP:         POP{Code: *raw.POP.Code, Name: *raw.POP.Name, Group: *raw.POP.Group, Coordinates: popCoordinates},
		Protocol:    *raw.Protocol, Version: *raw.Version, Cargo: *raw.Cargo,
	}
	if raw.Store != nil {
		result.Store = *raw.Store
	}
	return result, nil
}

func (c *protocolClient) meta(ctx context.Context) (MetaResponse, error) {
	var result MetaResponse
	request, cancel, err := c.newRequest(ctx, http.MethodGet, "/meta", nil)
	if err != nil {
		return result, err
	}
	defer cancel()
	response, err := c.client.Do(request)
	if err != nil {
		return result, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return result, &httpStatusError{Status: response.StatusCode}
	}
	body, err := readBounded(response.Body, maxMetadataBytes)
	if err != nil {
		return result, err
	}
	return decodeMeta(body)
}

func durationMS(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

func transferNetworkError(request *http.Request, err error, operation string) *ResultError {
	var ctxErr error
	if request != nil {
		ctxErr = request.Context().Err()
	}
	kind := "network"
	message := operation + " request failed"
	if errors.Is(err, context.Canceled) || errors.Is(ctxErr, context.Canceled) {
		kind, message = "canceled", "request canceled"
	} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctxErr, context.DeadlineExceeded) {
		kind, message = "timeout", "request timed out"
	}
	return &ResultError{Phase: "transfer", Operation: operation, Kind: kind, Message: message}
}

func transferBodyError(request *http.Request, err error, operation, kind, message string) *ResultError {
	if errors.Is(err, context.Canceled) || errors.Is(request.Context().Err(), context.Canceled) {
		return &ResultError{Phase: "transfer", Operation: operation, Kind: "canceled", Message: "request canceled"}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(request.Context().Err(), context.DeadlineExceeded) {
		return &ResultError{Phase: "transfer", Operation: operation, Kind: "timeout", Message: "request timed out"}
	}
	return &ResultError{Phase: "transfer", Operation: operation, Kind: kind, Message: message}
}
