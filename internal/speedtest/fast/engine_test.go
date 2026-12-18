package fast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/output"
)

func TestRunnerExtendedPhaseOrderAndUploadAccounting(t *testing.T) {
	var server *httptest.Server
	var mu sync.Mutex
	methods := make([]string, 0)
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/netflix/speedtest/v2" {
			fmt.Fprintf(writer, `{"client":{},"targets":[{"url":%q,"location":{}}]}`, server.URL+"/speedtest?"+testSignedQuery)
			return
		}
		mu.Lock()
		methods = append(methods, request.Method+" "+request.URL.Path)
		mu.Unlock()
		switch request.Method {
		case http.MethodGet:
			_, _ = writer.Write(bytes.Repeat([]byte{1}, 64))
		case http.MethodPost:
			if request.ContentLength > 0 {
				_, _ = io.Copy(io.Discard, request.Body)
			}
			writer.WriteHeader(http.StatusOK)
		default:
			writer.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	cfg := defaultOptions()
	cfg.Extended = true
	cfg.RequestSize = 64
	cfg.MaxDownloadBytes = 64
	cfg.MaxUploadBytes = 64
	cfg.MaxTotalBytes = 4096
	cfg.discoveryEndpoint = server.URL + "/netflix/speedtest/v2"
	cfg.MinDuration = time.Second
	cfg.MaxDuration = time.Second
	cfg.unloadedMinimum = 20 * time.Millisecond
	cfg.unloadedMaximum = 200 * time.Millisecond
	cfg.unloadedSamples = 3
	transport := testTransport(t, server)
	var stdout bytes.Buffer
	writer, _ := output.New("json", &stdout, io.Discard)
	run := &runner{cfg: cfg, transport: transport, budget: newByteBudget(cfg), writer: writer}
	final, err := run.run(context.Background())
	if err != nil {
		t.Fatalf("extended run: %v; result=%+v", err, final)
	}
	if len(final.Phases) != 3 || final.Phases[0].Name != "download" || final.Phases[1].Name != "unloaded_latency" || final.Phases[2].Name != "upload" {
		t.Fatalf("phase order=%+v", final.Phases)
	}
	if final.Upload.Bytes == nil || *final.Upload.Bytes != 64 || final.Upload.AcknowledgedBytes == nil || *final.Upload.AcknowledgedBytes != 64 {
		t.Fatalf("upload bytes=%v ack=%v requests=%+v errors=%+v", pointerIntValue(final.Upload.Bytes), pointerIntValue(final.Upload.AcknowledgedBytes), final.Upload.Requests, final.Upload.PartialErrors)
	}
	if final.Latency.Unloaded.ValueMS == nil || final.Latency.Unloaded.Samples < 3 {
		t.Fatalf("unloaded=%+v", final.Latency.Unloaded)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) < 5 {
		t.Fatalf("too few target requests: %v", methods)
	}
}

func pointerIntValue(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func TestUnloadedHardCapReturnsUnavailable(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	cfg := defaultOptions()
	cfg.unloadedMinimum = 50 * time.Millisecond
	cfg.unloadedMaximum = 150 * time.Millisecond
	cfg.unloadedSamples = 100000
	transport := testTransport(t, server)
	writer, _ := output.New("json", io.Discard, io.Discard)
	run := &runner{cfg: cfg, transport: transport, budget: newByteBudget(cfg), writer: writer, selector: newTargetSelector([]Target{testTarget(server)})}
	latency, _, err := run.runUnloaded(context.Background())
	if !errors.Is(err, errInsufficientLatency) || latency.ValueMS != nil || latency.Reason == nil || *latency.Reason != "timeout_or_insufficient_samples" {
		t.Fatalf("latency=%+v err=%v", latency, err)
	}
}

func TestResultJSONHasNoNonfiniteNumbers(t *testing.T) {
	value := syntheticResult()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("NaN")) || bytes.Contains(encoded, []byte("Infinity")) {
		t.Fatalf("nonfinite JSON: %s", encoded)
	}
}

func TestRunnerBasicByteBudgetAndRedaction(t *testing.T) {
	var posts atomic.Int64
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/netflix/speedtest/v2":
			fmt.Fprintf(writer, `{"client":{"ip":"198.51.100.8","isp":"private-isp"},"targets":[{"url":%q,"location":{"city":"Test","country":"EX"}}]}`, server.URL+"/speedtest?"+testSignedQuery)
		case request.Method == http.MethodGet && request.URL.Path == "/speedtest/range/0-63":
			if request.URL.RawQuery != testSignedQuery {
				t.Errorf("signed query changed: %q", request.URL.RawQuery)
			}
			_, _ = writer.Write(bytes.Repeat([]byte{0x5a}, 64))
		case request.Method == http.MethodPost:
			posts.Add(1)
			writer.WriteHeader(http.StatusOK)
		default:
			writer.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg := defaultOptions()
	cfg.NoLatency = true
	cfg.RequestSize = 64
	cfg.MaxDownloadBytes = 64
	cfg.discoveryEndpoint = server.URL + "/netflix/speedtest/v2"
	cfg.MinDuration = time.Second
	cfg.MaxDuration = time.Second
	transport := testTransport(t, server)
	var stdout, stderr bytes.Buffer
	writer, _ := output.New("json", &stdout, &stderr)
	run := &runner{cfg: cfg, transport: transport, budget: newByteBudget(cfg), writer: writer}
	final, err := run.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "complete" || final.Download.StopReason != "byte_budget" || final.Download.Bytes == nil || *final.Download.Bytes != 64 {
		t.Fatalf("result=%+v", final)
	}
	if len(final.Phases) != 1 || final.Phases[0].Name != "download" || posts.Load() != 0 {
		t.Fatalf("basic phases=%+v POSTs=%d", final.Phases, posts.Load())
	}
	if final.Download.Requests.Started != 1 || final.Download.Requests.Completed != 1 || final.Download.BitsPerSecond == nil {
		t.Fatalf("requests=%+v bps=%v", final.Download.Requests, final.Download.BitsPerSecond)
	}
	if final.Upload.Reason == nil || *final.Upload.Reason != "not_requested" || final.Latency.Unloaded.Reason == nil || final.Latency.LoadedDownload.Reason == nil {
		t.Fatal("unrequested/no-latency results must have explicit reasons")
	}
	if final.DataUsage.DownloadBytes != 64 || final.DataUsage.ControlBytes == 0 || final.DataUsage.TotalBytes != 64+final.DataUsage.ControlBytes {
		t.Fatalf("usage=%+v", final.DataUsage)
	}
	for _, secret := range []string{testSignedQuery, "198.51.100.8", "private-isp", cfg.Token} {
		if strings.Contains(stdout.String()+stderr.String(), secret) {
			t.Fatalf("output leaked %q: %s", secret, stdout.String())
		}
	}
}
