package fast

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type httpTransport struct {
	client        *http.Client
	clientVersion string
	overall       time.Duration
	noProgress    time.Duration
}

func newHTTPTransport(cfg options) (*httpTransport, error) {
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		return nil, errors.New("load system TLS roots failed")
	}
	if cfg.CACertificate != "" {
		pem, err := readCACertificate(cfg.CACertificate)
		if err != nil {
			return nil, err
		}
		if ok := roots.AppendCertsFromPEM(pem); !ok {
			return nil, errors.New("CA certificate contains no valid PEM certificates")
		}
	}

	var sourceIP net.IP
	if cfg.SourceIP != "" {
		sourceIP = net.ParseIP(cfg.SourceIP)
	}
	dialer := &net.Dialer{Timeout: cfg.Timeout, KeepAlive: 30 * time.Second}
	if sourceIP != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: sourceIP}
	}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if cfg.UseEnvProxy {
		proxyFunc = http.ProxyFromEnvironment
	}
	transport := &http.Transport{
		Proxy:                  proxyFunc,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           cfg.MaxConnections*2 + 8,
		MaxIdleConnsPerHost:    cfg.MaxConnections + 2,
		MaxConnsPerHost:        cfg.MaxConnections*2 + 8,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    minDuration(cfg.Timeout, 10*time.Second),
		ExpectContinueTimeout:  time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig: &tls.Config{
			RootCAs:    roots,
			MinVersion: tls.VersionTLS12,
		},
	}
	transport.DialContext = func(ctx context.Context, _, address string) (net.Conn, error) {
		host, portText, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("invalid dial address")
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid dial port")
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("name resolution failed")
		}
		var lastError error
		for _, candidate := range addresses {
			ip := candidate.IP
			if !allowedAddress(ip, cfg.IPVersion, cfg.allowPrivate) {
				continue
			}
			network := "tcp6"
			if ip.To4() != nil {
				network = "tcp4"
			}
			connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), portText))
			if err == nil {
				return connection, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastError = err
		}
		if lastError != nil {
			return nil, lastError
		}
		return nil, errors.New("no address permitted by IP family and target policy")
	}
	return &httpTransport{
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("redirects are disabled")
			},
		},
		clientVersion: cfg.ClientVersion,
		overall:       cfg.Timeout,
		noProgress:    cfg.noProgress,
	}, nil
}

func (t *httpTransport) userAgent() string {
	return "vyview/" + t.clientVersion + " (unofficial Fast.com-compatible provider)"
}

func readCACertificate(path string) ([]byte, error) {
	file, err := os.Open(path) //nolint:gosec // G304: operator-configured CA bundle path
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("read CA certificate: path is not a regular file")
	}
	pem, err := io.ReadAll(io.LimitReader(file, maxCACertBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	if int64(len(pem)) > maxCACertBytes {
		return nil, errors.New("CA certificate bundle exceeds 1 MiB")
	}
	return pem, nil
}

var deniedSpecialUsePrefixes = []netip.Prefix{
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
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
}

func allowedAddress(ip net.IP, family string, allowPrivate bool) bool {
	if ip == nil {
		return false
	}
	if family == "4" && ip.To4() == nil {
		return false
	}
	if family == "6" && (ip.To4() != nil || ip.To16() == nil) {
		return false
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if !allowPrivate {
		if ip.IsLoopback() || ip.IsPrivate() || !ip.IsGlobalUnicast() {
			return false
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			return false
		}
		addr = addr.Unmap()
		for _, prefix := range deniedSpecialUsePrefixes {
			if prefix.Contains(addr) {
				return false
			}
		}
	}
	return true
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

var errRequestTimeout = errors.New("request exceeded its overall or no-progress timeout")

type requestWatchdog struct {
	cancel   context.CancelFunc
	timer    *time.Timer
	period   time.Duration
	timedOut atomic.Bool
	mu       sync.Mutex
	closed   bool
}

func (w *requestWatchdog) progress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.timer.Reset(w.period)
	}
}

func (w *requestWatchdog) stop() {
	w.mu.Lock()
	w.closed = true
	w.timer.Stop()
	w.mu.Unlock()
	w.cancel()
}

// watchedResponse owns both the HTTP response and its per-request timers.
type watchedResponse struct {
	*http.Response
	watchdog   *requestWatchdog
	cancel     context.CancelFunc
	remoteAddr string
}

func (r *watchedResponse) close() {
	r.watchdog.stop()
	r.cancel()
}

// progressBody is implemented by upload bodies that can reset the request
// watchdog as the transport consumes bytes.
type progressBody interface {
	setWatchdog(*requestWatchdog)
}

func (t *httpTransport) do(ctx context.Context, request *http.Request) (*watchedResponse, error) {
	overall := t.overall
	if overall <= 0 {
		overall = 60 * time.Second
	}
	noProgress := t.noProgress
	if noProgress <= 0 {
		noProgress = 9 * time.Second
	}
	requestContext, cancelOverall := context.WithTimeout(ctx, overall)
	watchdogContext, cancelWatchdog := context.WithCancel(requestContext)
	watchdog := &requestWatchdog{cancel: cancelWatchdog, period: noProgress}
	watchdog.timer = time.AfterFunc(noProgress, func() {
		watchdog.timedOut.Store(true)
		cancelWatchdog()
	})
	if body, ok := request.Body.(progressBody); ok {
		body.setWatchdog(watchdog)
	}
	var remoteAddrMu sync.Mutex
	remoteAddr := ""
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Conn != nil && info.Conn.RemoteAddr() != nil {
			addr := info.Conn.RemoteAddr().String()
			remoteAddrMu.Lock()
			remoteAddr = addr
			remoteAddrMu.Unlock()
		}
	}}
	tracedContext := httptrace.WithClientTrace(watchdogContext, trace)
	response, err := t.client.Do(request.WithContext(tracedContext)) //nolint:bodyclose // caller closes watchedResponse.Body
	if err != nil {
		watchdog.stop()
		cancelOverall()
		if watchdog.timedOut.Load() {
			return nil, errRequestTimeout
		}
		return nil, sanitizedRequestError(ctx, err)
	}
	remoteAddrMu.Lock()
	resolvedRemoteAddr := remoteAddr
	remoteAddrMu.Unlock()
	return &watchedResponse{Response: response, watchdog: watchdog, cancel: cancelOverall, remoteAddr: resolvedRemoteAddr}, nil
}

func sanitizeError(err error) error {
	for err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil && !errors.Is(urlErr.Err, err) {
			err = urlErr.Err
			continue
		}
		if unwrapped := errors.Unwrap(err); unwrapped != nil && !errors.Is(unwrapped, err) {
			err = unwrapped
			continue
		}
		break
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New("HTTPS transport failed")
}

func sanitizedRequestError(parent context.Context, err error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errRequestTimeout
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return errors.New("HTTPS request failed: " + sanitizeError(err).Error())
}

func readBounded(response *watchedResponse, limit int64) ([]byte, error) {
	defer func() { _ = response.Body.Close() }()
	reader := &progressReader{reader: response.Body, progress: response.watchdog.progress}
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		if response.watchdog.timedOut.Load() || errors.Is(err, context.DeadlineExceeded) {
			return nil, errRequestTimeout
		}
		return nil, errors.New("response body read failed")
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}
	return body, nil
}

func drainResponse(response *watchedResponse) (int64, error) {
	return drainResponseLimit(response, maxControlBytes)
}

func drainResponseLimit(response *watchedResponse, limit int64) (int64, error) {
	defer func() { _ = response.Body.Close() }()
	reader := &progressReader{reader: response.Body, progress: response.watchdog.progress}
	count, err := io.Copy(io.Discard, io.LimitReader(reader, limit))
	if err != nil {
		if response.watchdog.timedOut.Load() || errors.Is(err, context.DeadlineExceeded) {
			return count, errRequestTimeout
		}
		return count, errors.New("response drain failed")
	}
	return count, nil
}

type progressReader struct {
	reader   io.Reader
	progress func()
}

func (r *progressReader) Read(buffer []byte) (int, error) {
	count, err := r.reader.Read(buffer)
	if count > 0 && r.progress != nil {
		r.progress()
	}
	return count, err
}
