// Package apple measures capacity and responsiveness with Apple's
// networkQuality service, following "Responsiveness under Working Conditions"
// (draft-ietf-ippm-responsiveness-07, section 5): parallel HTTP/2
// load-generating connections, one more each interval until goodput is
// stable, while foreign and self probes measure round trips under load.
// Download and upload run one after the other, as networkQuality -s does, so
// each direction reports its own capacity and responsiveness.
package apple

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	// non-cryptographic speedtest payload/jitter
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/netutil"
	"github.com/mihakralj/vyview/internal/speedtest/output"
)

// DefaultConfigURL is the test configuration networkQuality fetches.
const DefaultConfigURL = "https://mensura.cdn-apple.com/api/v1/gm/config"

// Test parameters from section 5.2. probeRate stays well under MPS (100
// probe pairs a second) to limit load on the service and the router's CPU.
const (
	mad            = 4    // moving average distance, in intervals
	sdt            = 0.05 // standard deviation tolerance
	trimKeep       = 0.95 // single-sided trimmed mean
	maxConns       = 16   // MNP
	probeRate      = 10   // probe pairs per interval
	ptc            = 0.05 // share of capacity probes may use
	probePairBytes = 6000 // foreign about 5000 bytes, self about 1000
	maxConfigBytes = 64 << 10
)

// StopNotStable marks a direction that reached its time limit before goodput
// and responsiveness were both stable; its values are the latest ones.
const StopNotStable = "not_stable"

// Options bounds one measurement. Zero values keep the defaults.
type Options struct {
	ConfigURL     string
	ClientVersion string
	// MaxDirection bounds each direction; zero is 15 s.
	MaxDirection time.Duration
	// TLSConfig overrides the TLS settings, for tests.
	TLSConfig *tls.Config

	interval time.Duration // ID; zero is 1 s
}

type urls struct {
	Small  string `json:"small_https_download_url"`
	Large  string `json:"large_https_download_url"`
	Upload string `json:"https_upload_url"`
}

type session struct {
	opts Options
	urls urls
	ua   string
}

// Measure fetches the configuration, measures idle latency, then each
// direction under working conditions, and reports snapshots to sink.
func Measure(ctx context.Context, opts Options, sink output.Sink) error {
	if opts.ConfigURL == "" {
		opts.ConfigURL = DefaultConfigURL
	}
	if opts.MaxDirection <= 0 {
		opts.MaxDirection = 15 * time.Second
	}
	if opts.interval <= 0 {
		opts.interval = time.Second
	}
	s := &session{opts: opts, ua: "vyview"}
	if opts.ClientVersion != "" {
		s.ua += "/" + opts.ClientVersion
	}
	snap := output.Instrumentation{Phase: output.PhaseDiscovery, Status: output.StatusRunning}
	sink.Snapshot(snap)
	fail := func(err error) error {
		snap.Phase, snap.Status, snap.StopReason = output.PhaseError, output.StatusError, output.StopReasonMeasurementError
		if ctx.Err() != nil {
			snap.StopReason = output.StopReasonCanceled
		}
		sink.Snapshot(snap)
		return err
	}
	if err := s.discover(ctx); err != nil {
		return fail(fmt.Errorf("config: %w", err))
	}
	snap.Phase = output.PhaseLatency
	sink.Snapshot(snap)
	idle, err := s.idleLatency(ctx)
	if err != nil {
		return fail(fmt.Errorf("idle latency: %w", err))
	}
	snap.LatencyMS = &idle
	stable := true
	for _, up := range []bool{false, true} {
		snap.Phase = output.PhaseDownload
		if up {
			snap.Phase = output.PhaseUpload
		}
		sink.Snapshot(snap)
		res, err := s.direction(ctx, up, func(bps float64, conns int, bytes uint64) {
			p := snap
			p.Workers = &conns
			if up {
				p.UploadBPS, p.UploadBytes = &bps, &bytes
			} else {
				p.DownloadBPS, p.DownloadBytes = &bps, &bytes
			}
			sink.Snapshot(p)
		})
		if err != nil {
			return fail(fmt.Errorf("%s: %w", snap.Phase, err))
		}
		if up {
			snap.UploadBPS, snap.UploadBytes, snap.UploadRPM = &res.bps, &res.bytes, res.rpm
		} else {
			snap.DownloadBPS, snap.DownloadBytes, snap.DownloadRPM = &res.bps, &res.bytes, res.rpm
		}
		snap.Workers = &res.conns
		stable = stable && res.stable
	}
	snap.Phase, snap.Status = output.PhaseComplete, output.StatusComplete
	if !stable {
		snap.Status, snap.StopReason = output.StatusPartial, StopNotStable
	}
	sink.Snapshot(snap)
	return nil
}

// transport opens its own HTTP/2 connection, so each load-generating
// connection is a separate TCP connection rather than a multiplexed stream.
func (s *session) transport() *http.Transport {
	tlsConfig := s.opts.TLSConfig.Clone()
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	} else {
		tlsConfig.MinVersion = tls.VersionTLS13
	}
	t := &http.Transport{
		Proxy:                  nil,
		DialContext:            netutil.SafeDialContext(&net.Dialer{Timeout: 10 * time.Second}, ""),
		TLSClientConfig:        tlsConfig,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  15 * time.Second,
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
		HTTP2:                  &http.HTTP2Config{MaxReceiveBufferPerConnection: 4 << 20, MaxReceiveBufferPerStream: 2 << 20},
		Protocols:              new(http.Protocols),
	}
	t.Protocols.SetHTTP2(true)
	return t
}

func (s *session) client(t *http.Transport) *http.Client {
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func (s *session) request(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.ua)
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	return req, nil
}

func (s *session) discover(ctx context.Context) error {
	t := s.transport()
	defer t.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := s.request(ctx, http.MethodGet, s.opts.ConfigURL, nil)
	if err != nil {
		return err
	}
	resp, err := s.client(t).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var cfg struct{ URLs urls }
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConfigBytes)).Decode(&cfg); err != nil {
		return err
	}
	for _, raw := range []string{cfg.URLs.Small, cfg.URLs.Large, cfg.URLs.Upload} {
		if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("invalid test URL %q", raw)
		}
	}
	s.urls = cfg.URLs
	return nil
}

// small fetches the 1-byte object and returns how long the full response took.
func (s *session) small(ctx context.Context, c *http.Client) (time.Duration, error) {
	req, err := s.request(ctx, http.MethodGet, s.urls.Small, nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ProtoMajor != 2 || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
		return 0, errors.New("latency response must use HTTP/2 without content encoding")
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 2)); err != nil {
		return 0, err
	} else if n != 1 {
		return 0, errors.New("latency response must contain exactly one byte")
	}
	return time.Since(start), nil
}

// idleLatency is the median of round trips on a warm, otherwise idle connection.
func (s *session) idleLatency(ctx context.Context) (float64, error) {
	t := s.transport()
	defer t.CloseIdleConnections()
	c := s.client(t)
	c.Timeout = 10 * time.Second
	var rtts []float64
	for i := range 6 {
		d, err := s.small(ctx, c)
		if err != nil {
			return 0, err
		}
		if i > 0 {
			rtts = append(rtts, ms(d))
		}
	}
	slices.Sort(rtts)
	return rtts[len(rtts)/2], nil
}

type dirResult struct {
	bps    float64
	rpm    *float64
	bytes  uint64
	conns  int
	stable bool
}

// direction loads one direction, adding a connection every interval, until
// goodput and then responsiveness are stable or MaxDirection passes.
func (s *session) direction(parent context.Context, up bool, progress func(bps float64, conns int, bytes uint64)) (dirResult, error) {
	ctx, cancel := context.WithTimeout(parent, s.opts.MaxDirection)
	var wg sync.WaitGroup
	var transports []*http.Transport
	defer func() {
		cancel()
		wg.Wait()
		for _, t := range transports {
			t.CloseIdleConnections()
		}
	}()
	var total atomic.Uint64
	errs := make(chan error, 1)
	var loads []*http.Client
	addLoad := func() {
		t := s.transport()
		c := s.client(t)
		transports, loads = append(transports, t), append(loads, c)
		wg.Go(func() {
			if err := s.load(ctx, c, up, &total); err != nil && ctx.Err() == nil {
				select {
				case errs <- err:
				default:
				}
			}
		})
	}
	var probes probeLog
	var res dirResult
	interval := s.opts.interval
	addLoad()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	probeTick := time.NewTicker(interval / probeRate)
	defer probeTick.Stop()
	probeSlots := make(chan struct{}, 4)
	var perInterval, durations, averages, rpms []float64
	var last uint64
	lastAt := time.Now()
	saturated := false
	for {
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return res, err
			}
			if res.bps <= 0 {
				return res, errors.New("no goodput within the time limit")
			}
			res.bytes = total.Load()
			return res, nil
		case err := <-errs:
			return res, err
		case <-probeTick.C:
			if res.bps > 0 && probePairBytes*8*probeRate/interval.Seconds() > ptc*res.bps {
				continue
			}
			self := loads[rand.IntN(len(loads))] //nolint:gosec // G404: non-cryptographic load-stream selection
			select {
			case probeSlots <- struct{}{}:
				wg.Go(func() {
					defer func() { <-probeSlots }()
					probes.foreign(ctx, s)
				})
			default:
			}
			select {
			case probeSlots <- struct{}{}:
				wg.Go(func() {
					defer func() { <-probeSlots }()
					probes.self(ctx, s, self)
				})
			default:
			}
		case <-tick.C:
			at := time.Now()
			now := total.Load()
			perInterval = append(perInterval, float64(now-last))
			durations = append(durations, at.Sub(lastAt).Seconds())
			last, lastAt = now, at
			if len(loads) < maxConns {
				addLoad()
			}
			res.conns, res.bytes = len(loads), now
			if len(perInterval) >= mad {
				res.bps = sum(perInterval[len(perInterval)-mad:]) * 8 / sum(durations[len(durations)-mad:])
				averages = append(averages, res.bps)
			}
			saturated = saturated || stable(averages)
			if saturated {
				if rpm, ok := probes.responsiveness(time.Now().Add(-mad * interval)); ok {
					res.rpm = &rpm
					rpms = append(rpms, rpm)
					if stable(rpms) {
						res.stable = true
						return res, nil
					}
				}
			}
			progress(res.bps, res.conns, now)
		}
	}
}

// load keeps one load-generating request running on c: a GET of the large
// object, or a POST of an endless body, counting payload bytes in total.
func (s *session) load(ctx context.Context, c *http.Client, up bool, total *atomic.Uint64) error {
	for ctx.Err() == nil {
		var req *http.Request
		var err error
		if up {
			req, err = s.request(ctx, http.MethodPost, s.urls.Upload, &zeros{total: total})
		} else {
			req, err = s.request(ctx, http.MethodGet, s.urls.Large, nil)
		}
		if err != nil {
			return err
		}
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if resp.ProtoMajor != 2 || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
			_ = resp.Body.Close()
			return errors.New("load response must use HTTP/2 without content encoding")
		}
		if up {
			_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		} else {
			_, err = io.Copy(counter{total}, resp.Body)
		}
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if up && ctx.Err() == nil {
			return errors.New("upload ended before the measurement window completed")
		}
	}
	return nil
}

type counter struct{ total *atomic.Uint64 }

func (c counter) Write(p []byte) (int, error) {
	c.total.Add(uint64(len(p)))
	return len(p), nil
}

// zeros is an endless upload body that counts what the transport reads.
type zeros struct{ total *atomic.Uint64 }

func (z *zeros) Read(p []byte) (int, error) {
	clear(p)
	z.total.Add(uint64(len(p)))
	return len(p), nil
}

type foreignProbe struct {
	at             time.Time
	tcp, tls, http float64
}

type selfProbe struct {
	at   time.Time
	http float64
}

type probeLog struct {
	mu       sync.Mutex
	foreigns []foreignProbe
	selfs    []selfProbe
}

// foreign times a new connection's TCP handshake, its TLS handshake per round
// trip, and the 1-byte GET on it. Failed probes are dropped.
func (l *probeLog) foreign(ctx context.Context, s *session) {
	t := s.transport()
	defer t.CloseIdleConnections()
	var mu sync.Mutex
	var connStart, connDone, tlsStart, tlsDone, wrote time.Time
	rounds := 1
	mark := func(at *time.Time) { mu.Lock(); *at = time.Now(); mu.Unlock() }
	trace := &httptrace.ClientTrace{
		ConnectStart:      func(string, string) { mark(&connStart) },
		ConnectDone:       func(string, string, error) { mark(&connDone) },
		TLSHandshakeStart: func() { mark(&tlsStart) },
		TLSHandshakeDone: func(st tls.ConnectionState, _ error) {
			mark(&tlsDone)
			if st.Version < tls.VersionTLS13 {
				mu.Lock()
				rounds = 2
				mu.Unlock()
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { mark(&wrote) },
	}
	if _, err := s.small(httptrace.WithClientTrace(ctx, trace), s.client(t)); err != nil {
		return
	}
	end := time.Now()
	mu.Lock()
	defer mu.Unlock()
	if connStart.IsZero() || connDone.IsZero() || tlsStart.IsZero() || tlsDone.IsZero() || wrote.IsZero() {
		return
	}
	p := foreignProbe{at: end, tcp: ms(connDone.Sub(connStart)), tls: ms(tlsDone.Sub(tlsStart)) / float64(rounds), http: ms(end.Sub(wrote))}
	l.mu.Lock()
	l.foreigns = append(l.foreigns, p)
	l.mu.Unlock()
}

// self times the 1-byte GET multiplexed on a load-generating connection.
func (l *probeLog) self(ctx context.Context, s *session, c *http.Client) {
	d, err := s.small(ctx, c)
	if err != nil {
		return
	}
	l.mu.Lock()
	l.selfs = append(l.selfs, selfProbe{at: time.Now(), http: ms(d)})
	l.mu.Unlock()
}

// responsiveness is the RPM of probes completed since (section 5.3.1.1).
func (l *probeLog) responsiveness(since time.Time) (float64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var tcp, tlsRT, httpF, httpL []float64
	for _, p := range l.foreigns {
		if !p.at.Before(since) {
			tcp, tlsRT, httpF = append(tcp, p.tcp), append(tlsRT, p.tls), append(httpF, p.http)
		}
	}
	for _, p := range l.selfs {
		if !p.at.Before(since) {
			httpL = append(httpL, p.http)
		}
	}
	if len(tcp) == 0 || len(httpL) == 0 {
		return 0, false
	}
	foreign := 60000 / ((trimmedMean(tcp) + trimmedMean(tlsRT) + trimmedMean(httpF)) / 3)
	loaded := 60000 / trimmedMean(httpL)
	return (foreign + loaded) / 2, true
}

// stable reports whether the standard deviation of the last mad values is
// within sdt of the newest one.
func stable(v []float64) bool {
	if len(v) < mad {
		return false
	}
	w := v[len(v)-mad:]
	mean := sum(w) / mad
	var sq float64
	for _, x := range w {
		sq += (x - mean) * (x - mean)
	}
	return math.Sqrt(sq/mad) < sdt*w[mad-1] //nolint:gosec // G602: len(w) == mad verified above
}

// trimmedMean drops the highest (1-trimKeep) of v and averages the rest.
func trimmedMean(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	s = s[:max(1, int(math.Ceil(float64(len(s))*trimKeep)))]
	return sum(s) / float64(len(s))
}

func sum(v []float64) float64 {
	var t float64
	for _, x := range v {
		t += x
	}
	return t
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
