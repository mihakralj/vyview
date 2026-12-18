package waveform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	shared "github.com/mihakralj/vyview/internal/speedtest/output"
)

func mustTestWriter(t *testing.T, format string) *shared.Writer {
	t.Helper()
	writer, err := shared.New(format, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return writer
}

func syntheticResult() *RunResult {
	idle := completePhase("unloaded", 20, 22, 24)
	down := completePhase("downlink", 30, 32, 34)
	up := completePhase("uplink", 40, 42, 44)
	rateDown, rateUp := 128000000.0, 64000000.0
	down.LastEmittedBitsPerSecond = &rateDown
	up.LastEmittedBitsPerSecond = &rateUp
	down.RequestedBytePairs = []BytePair{{1000, 100}, {2000, 200}}
	down.ActualBytePairs = []BytePair{{1000, 90}, {2000, 190}}
	down.EmittedBitsPerSecond = []float64{rateDown}
	down.ThroughputEmissions = []ThroughputEmission{{CompletionEpochMS: 2000, CumulativeRequestedBytes: 200, CumulativeActualBytes: 190, BitsPerSecond: rateDown}}
	up.RequestedBytePairs = []BytePair{{3000, 100}}
	up.ActualBytePairs = []BytePair{{3000, 100}}
	result := &RunResult{
		Schema: "netspeed.waveform.result/v1", Command: "netspeed waveform", Profile: ProfileID,
		WebVersion: WebVersion, BufferbloatMethod: "MEAN", Status: "complete",
		StartedAt: time.Unix(100, 0).UTC(), EndedAt: time.Unix(148, 0).UTC(), ElapsedMS: 48000,
		Timing:   TraceTimings{Anchor: timingAnchor},
		Source:   SourceResult{Requested: sourceAuto, Selected: sourceFastly, SelectionMode: "auto", Parity: "observed_algorithm_go_timing_approximation", SteadyHosts: []int{1, 2, 3, 4, 5}},
		Schedule: resultSchedule(defaultConfig()), Phases: PhaseSet{Unloaded: idle, Downlink: down, Uplink: up},
		PacketLoss: nil, PacketLossStatus: "unsupported_http_semantics", Errors: []ErrorRecord{},
		Metadata: MetadataResult{Included: false, GeoIPInfo: json.RawMessage("null")}, Share: ShareResult{Requested: false, Status: "disabled"},
	}
	assessBufferbloat(result, defaultConfig())
	result.BoxPlotScale = allLatencyExtrema(idle, down, up)
	return result
}

type transientFailureWriter struct {
	mu       sync.Mutex
	writes   int
	failCall int
	err      error
	buffer   bytes.Buffer
}

func (w *transientFailureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	if w.writes == w.failCall {
		return 0, w.err
	}
	return w.buffer.Write(p)
}

func TestEventSinkRetainsFirstProgressError(t *testing.T) {
	progressErr := errors.New("progress write failure")
	stderr := &transientFailureWriter{failCall: 1, err: progressErr}
	writer, err := shared.New("human", io.Discard, stderr)
	if err != nil {
		t.Fatal(err)
	}
	sink := newEventSink(writer, true)
	if err := sink.Progress("first"); !errors.Is(err, progressErr) {
		t.Fatalf("progress error=%v", err)
	}
	if err := sink.Progress("second"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(sink.Err(), progressErr) {
		t.Fatalf("retained sink error=%v", sink.Err())
	}
}

func localMeasurementConfig(raw string) config {
	config := defaultConfig()
	config.latencySource = sourceFastly
	config.endpoints = localEndpoints(raw)
	config.maxDuration = 4 * time.Second
	config.requestTimeout = 700 * time.Millisecond
	config.noProgress = 800 * time.Millisecond
	config.maxTotalBytes = 4 << 20
	config.timings.unloaded = 20 * time.Millisecond
	config.timings.loaded = 35 * time.Millisecond
	config.timings.latencyInterval = 3 * time.Millisecond
	config.timings.throughputFilter = 20 * time.Millisecond
	config.timings.initialUpdate = time.Millisecond
	return config
}

func newMeasurementServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var n int64
		if req.Method == http.MethodGet {
			n, _ = strconv.ParseInt(req.URL.Query().Get("bytes"), 10, 64)
		} else {
			n = req.ContentLength
			_, _ = io.Copy(io.Discard, req.Body)
		}
		if n == 0 {
			time.Sleep(2 * time.Millisecond)
		} else if n == 18000 {
			time.Sleep(100 * time.Millisecond) // first adaptive probe overshoots target
		} else {
			time.Sleep(60 * time.Millisecond)
		}
		if req.Method == http.MethodGet {
			_, _ = w.Write(make([]byte, n))
		} else {
			_, _ = w.Write([]byte("ok"))
		}
	}))
}

func TestDefaultZeroBudgetCompletesAdaptiveRun(t *testing.T) {
	server := newMeasurementServer(t)
	defer server.Close()
	config := localMeasurementConfig(server.URL)
	config.maxTotalBytes = 0
	runner, err := newRunner(config, newEventSink(mustTestWriter(t, "json"), false))
	if err != nil {
		t.Fatal(err)
	}
	runner.prober = newScriptedProber(func(latencySource, int, int) probeResult {
		return probeResult{Valid: true, ValueMS: 10}
	})
	result, err := runner.Run(context.Background())
	if err != nil || result.Status != "complete" {
		t.Fatalf("default-zero run result=%+v err=%v", result, err)
	}
	if result.Budgets.ActualPayloadBytes == 0 || result.Budgets.RequestedBytesReserved == 0 {
		t.Fatalf("default-zero ledger=%+v", result.Budgets)
	}
	select {
	case <-runner.budget.stop:
		t.Fatal("default-zero run stopped on local byte budget")
	default:
	}
}

func TestHighReservationsAllowValidShortPayloadPhase(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n, _ := strconv.ParseInt(req.URL.Query().Get("bytes"), 10, 64)
		switch n {
		case 0:
			time.Sleep(2 * time.Millisecond)
			return
		case 18000:
			time.Sleep(100 * time.Millisecond)
		default:
			time.Sleep(60 * time.Millisecond)
		}
		_, _ = w.Write([]byte("x"))
	}))
	defer server.Close()
	config := localMeasurementConfig(server.URL)
	config.downloadOnly = true
	config.maxTotalBytes = 1000
	runner, err := newRunner(config, newEventSink(mustTestWriter(t, "json"), false))
	if err != nil {
		t.Fatal(err)
	}
	runner.prober = newScriptedProber(func(latencySource, int, int) probeResult {
		return probeResult{Valid: true, ValueMS: 10}
	})
	result, err := runner.Run(context.Background())
	if err != nil || result.Status != "complete" || result.Phases.Downlink.Status != "complete" {
		t.Fatalf("short-payload run result=%+v err=%v", result, err)
	}
	if result.Budgets.RequestedBytesReserved <= config.maxTotalBytes {
		t.Fatalf("test did not exercise reservations above cap: %+v", result.Budgets)
	}
	if result.Budgets.ActualPayloadBytes == 0 || result.Budgets.ActualPayloadBytes >= config.maxTotalBytes {
		t.Fatalf("actual payload did not retain useful capacity: %+v", result.Budgets)
	}
}

func TestLoadedPhaseAllWorkersFailedDoesNotHang(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n, _ := strconv.ParseInt(req.URL.Query().Get("bytes"), 10, 64)
		switch n {
		case 0:
			_, _ = w.Write(nil)
		case 18000:
			time.Sleep(30 * time.Millisecond)
			_, _ = w.Write(make([]byte, n))
		default:
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test server does not support hijacking")
				return
			}
			connection, _, err := hijacker.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = connection.Close()
		}
	}))
	defer server.Close()
	config := localMeasurementConfig(server.URL)
	runner, err := newRunner(config, newEventSink(mustTestWriter(t, "json"), false))
	if err != nil {
		t.Fatal(err)
	}
	runner.prober = newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 10} })
	phase := runner.runLoadedPhase(context.Background(), download)
	if phase.StopReason != "all_workers_failed" || phase.Status != "partial" || phase.LastEmittedBitsPerSecond != nil {
		t.Fatalf("all-workers failure phase=%+v", phase)
	}
}

func TestRunnerGlobalDeadlineAndByteBudgetProducePartialResults(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		server := newMeasurementServer(t)
		defer server.Close()
		config := localMeasurementConfig(server.URL)
		config.maxDuration = 30 * time.Millisecond
		runner, err := newRunner(config, newEventSink(mustTestWriter(t, "json"), false))
		if err != nil {
			t.Fatal(err)
		}
		runner.prober = newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 10} })
		result, err := runner.Run(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) || result.Status != "partial" {
			t.Fatalf("deadline cause was not preserved: result=%s err=%v", result.Status, err)
		}
		if result.Phases.Downlink == nil || (result.Phases.Downlink.StopReason != "max_duration" && result.Phases.Downlink.StopReason != "request_timeout") {
			t.Fatalf("deadline stop=%+v", result.Phases.Downlink)
		}
	})

	t.Run("byte budget", func(t *testing.T) {
		server := newMeasurementServer(t)
		defer server.Close()
		config := localMeasurementConfig(server.URL)
		config.maxTotalBytes = 1000
		runner, err := newRunner(config, newEventSink(mustTestWriter(t, "json"), false))
		if err != nil {
			t.Fatal(err)
		}
		runner.prober = newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 10} })
		result, err := runner.Run(context.Background())
		if !errors.Is(err, errMaxTotalBytes) || result.Status != "partial" || result.Bufferbloat.Grade != nil {
			t.Fatalf("budget result=%s grade=%v err=%v", result.Status, result.Bufferbloat.Grade, err)
		}
		if result.Phases.Downlink.StopReason != "max_total_bytes" {
			t.Fatalf("estimation cap stop reason=%q", result.Phases.Downlink.StopReason)
		}
		if result.Budgets.ActualPayloadBytes != 1000 {
			t.Fatalf("actual=%d did not stop at exact cap", result.Budgets.ActualPayloadBytes)
		}
		if result.Budgets.RequestedBytesReserved <= 1000 {
			t.Fatalf("planned reservations were incorrectly clipped to actual cap: %+v", result.Budgets)
		}
	})
}

func TestProgressNeverContaminatesMachineStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	writer, _ := shared.New("jsonl", &stdout, &stderr)
	sink := newEventSink(writer, true)
	_ = sink.Progress("progress %d", 50)
	_ = sink.Event("run", "", map[string]any{"profile": ProfileID})
	if stderr.Len() != 0 || !json.Valid(bytes.TrimSpace(stdout.Bytes())) {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestSyntheticResultHasFiniteJSONNumbers(t *testing.T) {
	encoded, err := json.Marshal(syntheticResult())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "NaN") || strings.Contains(string(encoded), "Infinity") {
		t.Fatalf("non-finite JSON: %s", encoded)
	}
}

func TestRunnerFullLocalPhaseOrderAndResult(t *testing.T) {
	server := newMeasurementServer(t)
	defer server.Close()
	writer, _ := shared.New("json", io.Discard, io.Discard)
	runner, err := newRunner(localMeasurementConfig(server.URL), newEventSink(writer, false))
	if err != nil {
		t.Fatal(err)
	}
	runner.prober = newScriptedProber(func(latencySource, int, int) probeResult { return probeResult{Valid: true, ValueMS: 10} })
	result, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("local run failed: %v; errors=%+v", err, result.Errors)
	}
	if result.Status != "complete" || result.Bufferbloat.Grade == nil || *result.Bufferbloat.Grade != "A+" {
		t.Fatalf("result status/grade=%s %+v", result.Status, result.Bufferbloat)
	}
	if len(result.Schedule.Phases) != 3 || strings.Join(result.Schedule.Phases, ",") != "unloaded,downlink,uplink" {
		t.Fatalf("phase order=%v", result.Schedule.Phases)
	}
	for _, phase := range []*PhaseResult{result.Phases.Unloaded, result.Phases.Downlink, result.Phases.Uplink} {
		if phase == nil || phase.Status != "complete" || len(phase.LatencyPairs) == 0 {
			t.Fatalf("incomplete phase: %+v", phase)
		}
	}
	if result.Phases.Downlink.LastEmittedBitsPerSecond == nil || result.Phases.Uplink.LastEmittedBitsPerSecond == nil {
		t.Fatal("loaded phases did not emit throughput")
	}
	if result.Budgets.RequestedBytesReserved == 0 || result.Budgets.ActualPayloadBytes == 0 || result.Budgets.OverheadIncluded {
		t.Fatalf("budget ledger=%+v", result.Budgets)
	}
	if result.Metadata.Included || result.Share.Status != "disabled" {
		t.Fatal("default run performed metadata or sharing")
	}
}

func TestBudgetCannotCompleteValidFinalLoadedPhase(t *testing.T) {
	if got := rootStopReason(errMaxTotalBytes); got != "max_total_bytes" {
		t.Fatalf("budget cancellation cause = %q", got)
	}
	rate := 1000.0
	phase := &PhaseResult{Valid: true, Statistics: &Statistics{}, LastEmittedBitsPerSecond: &rate}
	if !phaseCanComplete(phase, "completed") {
		t.Fatal("valid loaded phase could not complete")
	}
	for _, reason := range []string{"max_total_bytes", "all_workers_failed", "no_progress"} {
		if phaseCanComplete(phase, reason) {
			t.Fatalf("%s was treated as complete", reason)
		}
	}
	result := syntheticResult()
	result.Phases.Uplink.StopReason = "max_total_bytes"
	assessBufferbloat(result, defaultConfig())
	if result.Bufferbloat.Grade != nil || result.Bufferbloat.UploadIncreaseMS == nil {
		t.Fatalf("unexpected budget-stop grading: %+v", result.Bufferbloat)
	}
}
