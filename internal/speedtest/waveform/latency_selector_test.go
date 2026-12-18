package waveform

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerTimingParser(t *testing.T) {
	tests := []struct {
		header string
		value  float64
		ok     bool
	}{
		{"", 0, false},
		{"metric", 0, false},
		{"metric;dur=0", 0, false},
		{"metric;dur=1.2.3", 0, false},
		{"metric;dur=oops", 0, false},
		{"first;dur=2.5, second;dur=9", 2.5, true},
		{"first;desc=x;dur=7.25", 7.25, true},
	}
	for _, test := range tests {
		got, ok := parseServerTiming(test.header)
		if got != test.value || ok != test.ok {
			t.Errorf("parseServerTiming(%q)=(%v,%v), want (%v,%v)", test.header, got, ok, test.value, test.ok)
		}
	}
}

func TestHTTPProberHeadersSubtractionAndFastlyNoSubtraction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("Cache-Control=%q", req.Header.Get("Cache-Control"))
		}
		w.Header().Add("Server-Timing", "edge")
		w.Header().Add("Server-Timing", "cfReqDur;dur=1000")
		w.Header().Add("CF-Cache-Status", "DYNAMIC")
		w.Header().Add("CF-Cache-Status", "HIT")
		w.Header().Add("X-Cache", "MISS")
		w.Header().Add("X-Cache", "HIT")
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	prober := &httpProber{client: server.Client(), endpoints: localEndpoints(server.URL), requestTimeout: time.Second}
	cloudflare := prober.Probe(context.Background(), sourceCloudflare, 0)
	if !cloudflare.Valid || cloudflare.ValueMS >= 0 {
		t.Fatalf("negative adjusted raw sample must be retained: %+v", cloudflare)
	}
	fastly := prober.Probe(context.Background(), sourceFastly, 0)
	if !fastly.Valid || fastly.ValueMS <= 0 {
		t.Fatalf("Fastly must not subtract Server-Timing: %+v", fastly)
	}
	if cloudflare.ServerTiming != "edge, cfReqDur;dur=1000" || cloudflare.CacheStatus != "DYNAMIC, HIT" || fastly.CacheStatus != "MISS, HIT" {
		t.Fatalf("multi-value headers lost: Cloudflare=%+v Fastly=%+v", cloudflare, fastly)
	}
	if fastly.Trace.Anchor != timingAnchor || fastly.Trace.FirstResponseByte == nil || fastly.Protocol == "" {
		t.Fatalf("missing timing/protocol diagnostics: %+v", fastly)
	}
}

func TestHTTPProberMissingTimingIsInvalid(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {}))
	defer server.Close()
	prober := &httpProber{client: server.Client(), endpoints: localEndpoints(server.URL), requestTimeout: time.Second}
	result := prober.Probe(context.Background(), sourceCloudflare, 0)
	if result.Valid || result.Err != nil {
		t.Fatalf("null timing sample should be omitted without network error: %+v", result)
	}
}

type waveformRoundTripper func(*http.Request) (*http.Response, error)

func (f waveformRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type callbackBody struct {
	io.Reader
	close func()
}

func (b callbackBody) Close() error {
	b.close()
	return nil
}

func TestHTTPProberSnapshotsConcurrentTraceAfterDo(t *testing.T) {
	for _, traced := range []bool{true, false} {
		start, done := make(chan struct{}), make(chan struct{})
		client := &http.Client{Transport: waveformRoundTripper(func(req *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(req.Context())
			if traced {
				trace.GotFirstResponseByte()
			}
			go func() {
				defer close(done)
				<-start
				for i := 0; i < 256; i++ {
					trace.WroteRequest(httptrace.WroteRequestInfo{})
					trace.ConnectDone("tcp", "", nil)
					trace.GotConn(httptrace.GotConnInfo{Reused: i%2 == 0})
				}
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: callbackBody{strings.NewReader("ok"), func() { close(start) }}}, nil
		})}
		prober := &httpProber{client: client, endpoints: localEndpoints("http://example.test"), requestTimeout: time.Second}
		result := prober.Probe(context.Background(), sourceFastly, 0)
		<-done
		if result.Valid != traced || (result.Err == nil) != traced || (result.Trace.FirstResponseByte != nil) != traced || result.Trace.Anchor != timingAnchor {
			t.Fatalf("traced=%t result=%+v", traced, result)
		}
	}
}

func TestHTTPProberRejectsNonSuccessStatus(t *testing.T) {
	for _, status := range []int{http.StatusNotModified, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Server-Timing", "cfReqDur;dur=1")
			w.WriteHeader(status)
		}))
		prober := &httpProber{client: server.Client(), endpoints: localEndpoints(server.URL), requestTimeout: time.Second}
		for _, source := range []latencySource{sourceCloudflare, sourceFastly} {
			result := prober.Probe(context.Background(), source, 0)
			if result.Valid || result.Status != status || !errors.Is(result.Err, latencyStatusError(status)) {
				t.Errorf("%s accepted HTTP %d: %+v", source, status, result)
			}
		}
		server.Close()
	}
}

func TestAutoSelectionRejectsNonSuccessComparison(t *testing.T) {
	var fastlyCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Has("bytes") {
			w.Header().Set("CF-Cache-Status", "HIT")
			w.Header().Add("Server-Timing", "edge")
			w.Header().Add("Server-Timing", "cfReqDur;dur=1")
		} else {
			w.Header().Add("X-Cache", "MISS")
			w.Header().Add("X-Cache", "HIT")
			if fastlyCalls.Add(1) > 6 {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
	}))
	defer server.Close()
	prober := &httpProber{client: server.Client(), endpoints: localEndpoints(server.URL), requestTimeout: time.Second}
	result, err := (&selector{prober: prober}).Select(context.Background(), sourceAuto)
	if !errors.Is(err, latencyStatusError(http.StatusServiceUnavailable)) || result.Selected != "" || !result.Warmup.FastlySuccess || result.Comparison.FastlyMeanMS != nil {
		t.Fatalf("error page entered source comparison: result=%+v err=%v", result, err)
	}
	for _, attempt := range result.Comparison.Attempts {
		if attempt.Status == http.StatusServiceUnavailable {
			if attempt.ValueMS != nil || attempt.Error != "http_status" {
				t.Fatalf("invalid comparison diagnostics: %+v", attempt)
			}
			return
		}
	}
	t.Fatal("missing rejected HTTP response in comparison diagnostics")
}

type probeCall struct {
	source latencySource
	host   int
}

type scriptedProber struct {
	mu      sync.Mutex
	calls   []probeCall
	counts  map[latencySource]map[int]int
	script  func(latencySource, int, int) probeResult
	hook    func(context.Context, latencySource, int, int)
	delay   time.Duration
	active  atomic.Int64
	maximum atomic.Int64
}

func newScriptedProber(script func(latencySource, int, int) probeResult) *scriptedProber {
	return &scriptedProber{counts: map[latencySource]map[int]int{sourceCloudflare: {}, sourceFastly: {}}, script: script}
}

func (p *scriptedProber) Probe(ctx context.Context, source latencySource, host int) probeResult {
	p.mu.Lock()
	if p.counts == nil {
		p.counts = map[latencySource]map[int]int{}
	}
	if p.counts[source] == nil {
		p.counts[source] = map[int]int{}
	}
	p.counts[source][host]++
	call := p.counts[source][host]
	p.calls = append(p.calls, probeCall{source: source, host: host})
	p.mu.Unlock()
	active := p.active.Add(1)
	for {
		maximum := p.maximum.Load()
		if active <= maximum || p.maximum.CompareAndSwap(maximum, active) {
			break
		}
	}
	defer p.active.Add(-1)
	if p.hook != nil {
		p.hook(ctx, source, host, call)
		if ctx.Err() != nil {
			return probeResult{Err: ctx.Err()}
		}
	}
	if p.delay > 0 {
		timer := time.NewTimer(p.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return probeResult{Err: ctx.Err()}
		}
	}
	result := p.script(source, host, call)
	result.RequestStart = time.Now().UTC()
	// Cache-only fake results need not be comparison samples.
	return result
}

func TestFastlyWarmupFourthAttemptAndFailure(t *testing.T) {
	prober := newScriptedProber(func(source latencySource, host, call int) probeResult {
		if source == sourceFastly {
			cache := "MISS"
			if call == 4 {
				cache = "HIT"
			}
			return probeResult{CacheStatus: cache}
		}
		return probeResult{CacheStatus: "DYNAMIC"}
	})
	fastlySelector := &selector{prober: prober}
	attempts := make([]SelectionAttempt, 0)
	if err := fastlySelector.warmFastly(context.Background(), &attempts); err != nil || len(attempts) != 24 {
		t.Fatalf("fourth-attempt HIT must succeed: attempts=%d err=%v", len(attempts), err)
	}
	for host := 0; host < 6; host++ {
		if prober.counts[sourceFastly][host] != 4 {
			t.Errorf("host %d attempts=%d, want 4", host, prober.counts[sourceFastly][host])
		}
	}

	failing := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{CacheStatus: "MISS"} })
	fastlySelector = &selector{prober: failing}
	attempts = make([]SelectionAttempt, 0)
	if err := fastlySelector.warmFastly(context.Background(), &attempts); err == nil || len(attempts) != 24 {
		t.Fatalf("all-MISS warmup must fail after four serial attempts per host: attempts=%d err=%v", len(attempts), err)
	}
}

func TestCloudflareWarmupBatchRules(t *testing.T) {
	prober := newScriptedProber(func(source latencySource, host, call int) probeResult {
		cache := "DYNAMIC"
		if call == 3 && host == 5 {
			cache = "HIT"
		}
		return probeResult{CacheStatus: cache}
	})
	sourceSelector := &selector{prober: prober}
	attempts := make([]SelectionAttempt, 0)
	if !sourceSelector.warmCloudflare(context.Background(), &attempts) || len(attempts) != 18 {
		t.Fatalf("third-batch success mismatch: ok attempts=%d", len(attempts))
	}

	allDynamic := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{CacheStatus: "DYNAMIC"} })
	sourceSelector = &selector{prober: allDynamic}
	allDynamicAttempts := make([]SelectionAttempt, 0)
	if sourceSelector.warmCloudflare(context.Background(), &allDynamicAttempts) || len(allDynamicAttempts) != 18 {
		t.Fatalf("all-DYNAMIC warmup must stop after three batches: attempts=%d", len(allDynamicAttempts))
	}

	failing := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Err: errors.New("synthetic")} })
	sourceSelector = &selector{prober: failing}
	attempts = make([]SelectionAttempt, 0)
	if sourceSelector.warmCloudflare(context.Background(), &attempts) || len(attempts) != 6 {
		t.Fatalf("batch error must stop without retry: attempts=%d", len(attempts))
	}

	missing := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{} })
	sourceSelector = &selector{prober: missing}
	if !sourceSelector.warmCloudflare(context.Background(), &makeAttempts) {
		t.Fatal("literal missing CF-Cache-Status is non-DYNAMIC")
	}
}

var makeAttempts = make([]SelectionAttempt, 0)

func TestAutoSelectionTieAndSchedule(t *testing.T) {
	prober := newScriptedProber(func(source latencySource, host, call int) probeResult {
		if call == 1 {
			return probeResult{CacheStatus: "HIT"}
		}
		return probeResult{Valid: true, ValueMS: 20, CacheStatus: "HIT"}
	})
	var warmupArrived, round1Arrived atomic.Int64
	warmupRelease := make(chan struct{})
	round1Release := make(chan struct{})
	var warmupOnce, round1Once sync.Once
	prober.hook = func(ctx context.Context, _ latencySource, _ int, call int) {
		var arrived *atomic.Int64
		var release chan struct{}
		var once *sync.Once
		switch call {
		case 1:
			arrived, release, once = &warmupArrived, warmupRelease, &warmupOnce
		case 2:
			arrived, release, once = &round1Arrived, round1Release, &round1Once
		default:
			return
		}
		if arrived.Add(1) == 12 {
			once.Do(func() { close(release) })
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	selector := &selector{prober: prober}
	result, err := selector.Select(ctx, sourceAuto)
	if err != nil {
		t.Fatal(err)
	}
	if result.Selected != sourceFastly || *result.Comparison.CloudflareMeanMS != 20 || *result.Comparison.FastlyMeanMS != 20 {
		t.Fatalf("tie must select Fastly: %+v", result)
	}
	if len(result.Comparison.Attempts) != 24 || len(result.Warmup.Attempts) != 12 {
		t.Fatalf("selection schedule comparison=%d warmup=%d", len(result.Comparison.Attempts), len(result.Warmup.Attempts))
	}
	if prober.maximum.Load() != 12 {
		t.Fatalf("source warmups/comparisons were not concurrent across sources: maximum=%d", prober.maximum.Load())
	}
	if chooseLatencySource(19.999, 20) != sourceCloudflare || chooseLatencySource(20, 20) != sourceFastly || chooseLatencySource(21, 20) != sourceFastly {
		t.Fatal("strict source comparison rule failed")
	}
}

func TestComparisonRoundsAreSixConcurrentAndSequential(t *testing.T) {
	prober := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 10} })
	prober.delay = 10 * time.Millisecond
	selector := &selector{prober: prober}
	attempts := make([]SelectionAttempt, 0)
	value, err := selector.compareSource(context.Background(), sourceFastly, &attempts)
	if err != nil || value != 10 || len(attempts) != 12 {
		t.Fatalf("comparison mean=%v attempts=%d err=%v", value, len(attempts), err)
	}
	if prober.maximum.Load() > 6 {
		t.Fatalf("rounds overlapped: maximum=%d", prober.maximum.Load())
	}
	rounds := map[int]int{}
	for _, attempt := range attempts {
		rounds[attempt.Round]++
	}
	if rounds[1] != 6 || rounds[2] != 6 {
		t.Fatalf("round sizes=%v", rounds)
	}
}

func TestForcedSelectionBypassesAllProbes(t *testing.T) {
	prober := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{} })
	result, err := (&selector{prober: prober}).Select(context.Background(), sourceCloudflare)
	if err != nil || result.SelectionMode != "forced" || result.Parity != "nonparity_forced_source" || len(prober.calls) != 0 {
		t.Fatalf("forced selection result=%+v calls=%d err=%v", result, len(prober.calls), err)
	}
}

func TestLatencyLoopOverlapSteadyRotationAndFirstValidTimer(t *testing.T) {
	prober := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 5} })
	var entered atomic.Int64
	overlapReady := make(chan struct{})
	var overlapOnce sync.Once
	prober.hook = func(ctx context.Context, _ latencySource, _ int, _ int) {
		n := entered.Add(1)
		if n >= 2 {
			overlapOnce.Do(func() { close(overlapReady) })
			return
		}
		select {
		case <-overlapReady:
		case <-ctx.Done():
		}
	}
	writer := mustTestWriter(t, "json")
	runner := &runner{config: defaultConfig(), prober: prober, sink: newEventSink(writer, false)}
	runner.errors = newErrorLog(runner.sink)
	runner.budget = newByteBudget(1000)
	runner.engine = &transferEngine{}
	runner.config.timings.latencyInterval = 3 * time.Millisecond
	runner.config.noProgress = time.Second
	var issuedHosts []int
	runner.onLatencyIssue = func(_ latencySource, host int) {
		issuedHosts = append(issuedHosts, host)
	}
	phase := newPhase("unloaded")
	runner.sampleLatency(context.Background(), sourceFastly, phase, 30*time.Millisecond, true)
	if phase.Status != "complete" || len(phase.LatencyPairs) == 0 {
		t.Fatalf("phase=%+v", phase)
	}
	if prober.maximum.Load() < 2 {
		t.Fatal("latency probes did not overlap")
	}
	if len(issuedHosts) < 6 {
		t.Fatalf("too few steady probes issued: %v", issuedHosts)
	}
	if issuedHosts[0] != 1 {
		t.Fatalf("first steady host=%d", issuedHosts[0])
	}
	for _, host := range issuedHosts {
		if host == 0 {
			t.Fatal("host zero entered steady samples")
		}
	}
	for _, call := range prober.calls {
		if call.host == 0 {
			t.Fatal("host zero entered steady probe calls")
		}
	}
	for i := 1; i < len(issuedHosts); i++ {
		want := issuedHosts[i-1] + 1
		if want > 5 {
			want = 1
		}
		if issuedHosts[i] != want {
			t.Fatalf("host rotation at %d: %d after %d (all=%v)", i, issuedHosts[i], issuedHosts[i-1], issuedHosts)
		}
	}
	if phase.MeasurementStartedAt == nil || phase.ElapsedMS < 30 {
		t.Fatalf("first-valid timer not exposed: %+v", phase)
	}
}

func TestLatencyLoopNoProgressAndCancellation(t *testing.T) {
	invalid := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{} })
	writer := mustTestWriter(t, "json")
	runner := &runner{config: defaultConfig(), prober: invalid, sink: newEventSink(writer, false)}
	runner.errors = newErrorLog(runner.sink)
	runner.budget = newByteBudget(1000)
	runner.engine = &transferEngine{}
	runner.config.noProgress = 15 * time.Millisecond
	phase := newPhase("unloaded")
	runner.sampleLatency(context.Background(), sourceFastly, phase, time.Second, true)
	if phase.StopReason != "no_progress" || phase.Status != "partial" {
		t.Fatalf("no-progress phase=%+v", phase)
	}

	blocking := newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{} })
	blocking.delay = time.Second
	runner.prober = blocking
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	phase = newPhase("unloaded")
	go func() { runner.sampleLatency(ctx, sourceFastly, phase, time.Second, true); close(done) }()
	time.Sleep(5 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("latency cancellation did not join")
	}
	if phase.StopReason != "cancelled" || len(phase.LatencyPairs) != 0 {
		t.Fatalf("cancelled phase=%+v", phase)
	}
}

func TestFastlyWarmupWrapsLastTransportError(t *testing.T) {
	firstErr := errors.New("dial timeout attempt 1")
	lastErr := errors.New("connection reset attempt 4")
	prober := newScriptedProber(func(_ latencySource, _ int, call int) probeResult {
		if call == 4 {
			return probeResult{Err: lastErr}
		}
		return probeResult{Err: firstErr}
	})
	attempts := make([]SelectionAttempt, 0)
	err := (&selector{prober: prober}).warmFastly(context.Background(), &attempts)
	if !errors.Is(err, lastErr) {
		t.Fatalf("warmFastly err=%v, want wrapped %v", err, lastErr)
	}
	if len(attempts) != 24 {
		t.Fatalf("attempts=%d, want 24", len(attempts))
	}
}

func TestHTTPProberTimestampsAreUTC(t *testing.T) {
	// In Go, time.Now().Location() is always time.Local (pointer-distinct from
	// time.UTC even on UTC hosts), so checking Location() == time.UTC proves
	// .UTC() was called without mutating process-global time.Local.
	client := &http.Client{Transport: waveformRoundTripper(func(req *http.Request) (*http.Response, error) {
		trace := httptrace.ContextClientTrace(req.Context())
		trace.GetConn("example.test:443")
		trace.DNSStart(httptrace.DNSStartInfo{Host: "example.test"})
		trace.DNSDone(httptrace.DNSDoneInfo{})
		trace.ConnectStart("tcp", "192.0.2.1:443")
		trace.ConnectDone("tcp", "192.0.2.1:443", nil)
		trace.TLSHandshakeStart()
		trace.TLSHandshakeDone(tls.ConnectionState{}, nil)
		trace.GotConn(httptrace.GotConnInfo{Reused: false})
		trace.WroteRequest(httptrace.WroteRequestInfo{})
		trace.GotFirstResponseByte()
		return &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/2.0", Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})}
	prober := &httpProber{client: client, endpoints: localEndpoints("https://example.test"), requestTimeout: time.Second}
	result := prober.Probe(context.Background(), sourceFastly, 0)
	if !result.Valid || result.Err != nil {
		t.Fatalf("probe failed: %+v", result)
	}
	if result.RequestStart.Location() != time.UTC {
		t.Fatalf("RequestStart location=%v, want UTC", result.RequestStart.Location())
	}
	for name, ts := range map[string]*time.Time{
		"GetConn":           result.Trace.GetConn,
		"DNSStart":          result.Trace.DNSStart,
		"DNSDone":           result.Trace.DNSDone,
		"ConnectStart":      result.Trace.ConnectStart,
		"ConnectDone":       result.Trace.ConnectDone,
		"TLSStart":          result.Trace.TLSStart,
		"TLSDone":           result.Trace.TLSDone,
		"WroteRequest":      result.Trace.WroteRequest,
		"FirstResponseByte": result.Trace.FirstResponseByte,
	} {
		if ts == nil {
			t.Fatalf("trace %s is nil", name)
		}
		if ts.Location() != time.UTC {
			t.Errorf("trace %s location=%v, want UTC", name, ts.Location())
		}
	}
}

func TestHTTPProberRejectsLatencyBodyOver1MiB(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, (1<<20)+1))
	}))
	defer server.Close()
	prober := &httpProber{client: server.Client(), endpoints: localEndpoints(server.URL), requestTimeout: time.Second}
	result := prober.Probe(context.Background(), sourceFastly, 0)
	if result.Valid || result.Err == nil || !strings.Contains(result.Err.Error(), "1 MiB") {
		t.Fatalf("oversized latency body accepted: %+v", result)
	}
}

func TestLatencyLoopIgnoresCompletionsAfterCancel(t *testing.T) {
	t.Run("pre-cancelled context issues no probes", func(t *testing.T) {
		prober := newScriptedProber(func(latencySource, int, int) probeResult {
			return probeResult{Valid: true, ValueMS: 5}
		})
		writer := mustTestWriter(t, "json")
		r := &runner{config: defaultConfig(), prober: prober, sink: newEventSink(writer, false)}
		r.errors = newErrorLog(r.sink)
		r.budget = newByteBudget(1000)
		r.engine = &transferEngine{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		phase := newPhase("unloaded")
		r.sampleLatency(ctx, sourceFastly, phase, time.Second, true)
		if phase.StopReason != "cancelled" || len(phase.LatencyPairs) != 0 || len(phase.LatencyRequests) != 0 || len(r.errors.Records()) != 0 || len(prober.calls) != 0 {
			t.Fatalf("pre-cancelled loop recorded probes/errors: phase=%+v calls=%d errs=%+v", phase, len(prober.calls), r.errors.Records())
		}
	})

	t.Run("mid-probe cancellation drops in-flight completion", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		prober := newScriptedProber(func(latencySource, int, int) probeResult {
			return probeResult{Valid: true, ValueMS: 5}
		})
		prober.hook = func(_ context.Context, _ latencySource, _ int, _ int) {
			once.Do(func() { close(entered) })
			<-release
		}
		writer := mustTestWriter(t, "json")
		r := &runner{config: defaultConfig(), prober: prober, sink: newEventSink(writer, false)}
		r.errors = newErrorLog(r.sink)
		r.budget = newByteBudget(1000)
		r.engine = &transferEngine{}
		r.config.timings.latencyInterval = time.Second
		ctx, cancel := context.WithCancel(context.Background())
		phase := newPhase("unloaded")
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.sampleLatency(ctx, sourceFastly, phase, time.Second, true)
		}()
		<-entered
		cancel()
		close(release)
		<-done
		if phase.StopReason != "cancelled" || len(phase.LatencyPairs) != 0 || len(phase.LatencyRequests) != 0 || len(r.errors.Records()) != 0 {
			t.Fatalf("cancelled loop recorded completion/error: phase=%+v errs=%+v", phase, r.errors.Records())
		}
	})
}
