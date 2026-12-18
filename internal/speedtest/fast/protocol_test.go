package fast

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testSignedQuery = "c=EX&n=64512&v=1&e=2&t=signature%2Fvalue&dup=a&dup=b"

func testTransport(t *testing.T, server *httptest.Server) *httpTransport {
	t.Helper()
	certificate := server.Certificate()
	if certificate == nil {
		t.Fatal("test server has no certificate")
	}
	path := writeTestCA(t, certificate)
	cfg := defaultOptions()
	cfg.CACertificate = path
	cfg.allowPrivate = true
	cfg.IPVersion = "4"
	cfg.Timeout = 500 * time.Millisecond
	cfg.noProgress = 100 * time.Millisecond
	transport, err := newHTTPTransport(cfg)
	if err != nil {
		t.Fatalf("newHTTPTransport: %v", err)
	}
	base := transport.client.Transport.(*http.Transport)
	dial := base.DialContext
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return nil, errors.New("test transport permits loopback only")
		}
		return dial(ctx, network, address)
	}
	t.Cleanup(transport.client.CloseIdleConnections)
	return transport
}

func writeTestCA(t *testing.T, certificate *x509.Certificate) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	contents := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testTarget(server *httptest.Server) Target {
	return Target{ID: 0, URL: server.URL + "/speedtest?" + testSignedQuery, Host: server.Listener.Addr().String()}
}

func TestDownloadStreamsActualInclusiveBytes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/speedtest/range/0-4" || request.URL.RawQuery != testSignedQuery {
			t.Errorf("unexpected download request: %s %s?%s", request.Method, request.URL.Path, request.URL.RawQuery)
		}
		if request.Header.Get("Range") != "" {
			t.Error("path-range request unexpectedly has Range header")
		}
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte{0, 1, 2, 3, 255})
	}))
	defer server.Close()
	requester := &requester{transport: testTransport(t, server)}
	var progress int64
	observation, err := requester.download(context.Background(), testTarget(server), requestPlan{size: 5, upper: 4}, func(_, _ time.Time, count int64) {
		progress += count
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.bytes != 5 || progress != 5 || observation.httpVersion == "" || observation.ipVersion != "IPv4" {
		t.Fatalf("observation=%+v progress=%d", observation, progress)
	}
}

func TestUploadFixedBodyAndAcknowledgment(t *testing.T) {
	var received []byte
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/speedtest/range/0-63" {
			t.Errorf("unexpected upload path %s", request.URL.Path)
		}
		if request.ContentLength != 64 || len(request.TransferEncoding) != 0 {
			t.Errorf("ContentLength=%d transfer=%v", request.ContentLength, request.TransferEncoding)
		}
		if request.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("Content-Type=%q", request.Header.Get("Content-Type"))
		}
		var err error
		received, err = io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	requester := &requester{transport: testTransport(t, server)}
	var progress int64
	observation, err := requester.upload(context.Background(), testTarget(server), requestPlan{size: 64, upper: 63}, func(_, _ time.Time, count int64) {
		progress += count
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(received) != 64 || observation.bytes != 64 || observation.acknowledged != 64 || progress != 64 {
		t.Fatalf("received=%d observation=%+v progress=%d", len(received), observation, progress)
	}
	allZero := true
	for _, value := range received {
		if value != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		t.Fatal("upload body must be pseudo-random, not all zeros")
	}
}

func TestUploadBodyDeterministicUnderSeed(t *testing.T) {
	first := newUploadBodyWithSeed(1025, 42, nil)
	second := newUploadBodyWithSeed(1025, 42, nil)
	firstBytes, err := io.ReadAll(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := io.ReadAll(second)
	if err != nil {
		t.Fatal(err)
	}
	if len(firstBytes) != 1025 || !bytes.Equal(firstBytes, secondBytes) || first.observed() != 1025 {
		t.Fatalf("deterministic body lengths=%d,%d observed=%d", len(firstBytes), len(secondBytes), first.observed())
	}
}

func TestDownloadPrematureEOFRetainsActualBytes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Length", "10")
		_, _ = writer.Write([]byte{1, 2, 3})
	}))
	defer server.Close()
	requester := &requester{transport: testTransport(t, server)}
	observation, err := requester.download(context.Background(), testTarget(server), requestPlan{size: 10, upper: 9}, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || observation.bytes != 3 {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
}

func TestUploadAcknowledgmentDrainIsBounded(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		_, _ = writer.Write(bytes.Repeat([]byte{1}, int(maxControlBytes+100)))
	}))
	defer server.Close()
	requester := &requester{transport: testTransport(t, server)}
	observation, err := requester.upload(context.Background(), testTarget(server), requestPlan{size: 8, upper: 7}, nil)
	if err != nil || observation.control != maxControlBytes || observation.acknowledged != 8 {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
}

func TestLatencyExplicitEmptyAndDirectTTFB(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/speedtest/range/0-0" {
			t.Errorf("unexpected probe path %s", request.URL.Path)
		}
		if request.ContentLength != 0 || len(request.TransferEncoding) != 0 {
			t.Errorf("empty probe ContentLength=%d transfer=%v", request.ContentLength, request.TransferEncoding)
		}
		if _, exists := request.Header["Content-Type"]; exists {
			t.Error("latency probe must not set Content-Type")
		}
		body, _ := io.ReadAll(request.Body)
		if len(body) != 0 {
			t.Errorf("latency body has %d bytes", len(body))
		}
		time.Sleep(30 * time.Millisecond)
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	requester := &requester{transport: testTransport(t, server)}
	observation, err := requester.probe(context.Background(), testTarget(server), maxControlBytes)
	if err != nil {
		t.Fatal(err)
	}
	if observation.milliseconds < 20 {
		t.Fatalf("TTFB=%fms; direct timing was likely halved or missing", observation.milliseconds)
	}
}

func TestDownloadNoProgressTimeout(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		select {
		case <-time.After(200 * time.Millisecond):
		case <-request.Context().Done():
		}
	}))
	defer server.Close()
	transport := testTransport(t, server)
	transport.noProgress = 25 * time.Millisecond
	requester := &requester{transport: transport}
	started := time.Now()
	_, err := requester.download(context.Background(), testTarget(server), requestPlan{size: 1, upper: 0}, nil)
	if !errors.Is(err, errRequestTimeout) || time.Since(started) > 150*time.Millisecond {
		t.Fatalf("no-progress error=%v elapsed=%v", err, time.Since(started))
	}
	if strings.Contains(err.Error(), testSignedQuery) {
		t.Fatal("signed query leaked in timeout error")
	}
}

func TestDownloadOverallTimeoutAndCancellation(t *testing.T) {
	t.Run("overall", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			select {
			case <-time.After(200 * time.Millisecond):
			case <-request.Context().Done():
			}
		}))
		defer server.Close()
		transport := testTransport(t, server)
		transport.overall = 35 * time.Millisecond
		transport.noProgress = time.Second
		requester := &requester{transport: transport}
		if _, err := requester.download(context.Background(), testTarget(server), requestPlan{size: 1, upper: 0}, nil); err == nil {
			t.Fatal("overall timeout did not fire")
		}
	})
	t.Run("cancel body", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.WriteHeader(http.StatusOK)
			writer.(http.Flusher).Flush()
			<-request.Context().Done()
		}))
		defer server.Close()
		requester := &requester{transport: testTransport(t, server)}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()
		if _, err := requester.download(ctx, testTarget(server), requestPlan{size: 1, upper: 0}, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation error=%v", err)
		}
	})
}

func TestDiscoveryQueryValidationAndCache(t *testing.T) {
	token := "a&b =?"
	var server *httptest.Server
	var requests atomic.Int32
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.URL.Path != "/netflix/speedtest/v2" || request.URL.RawQuery != "https=true&token=a%26b+%3D%3F&urlCount=5" {
			t.Errorf("discovery query=%q", request.URL.RawQuery)
		}
		if request.Header.Get("Authorization") != "" || len(request.Cookies()) != 0 {
			t.Error("discovery sent credentials or cookies")
		}
		if requests.Load() == 2 {
			writer.WriteHeader(http.StatusNotModified)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(writer, `{"client":{"ip":"192.0.2.1","asn":64512,"location":{"city":"Example","country":"EX"}},"targets":[{"name":"signed secret name","url":%q,"location":{"city":"Town","country":"EX"}}]}`, server.URL+"/speedtest?"+testSignedQuery)
	}))
	defer server.Close()
	transport := testTransport(t, server)
	discoveryClient := &discoverer{transport: transport, endpoint: server.URL + "/netflix/speedtest/v2", token: token}
	first, err := discoveryClient.discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Targets) != 1 || first.Targets[0].URL != server.URL+"/speedtest?"+testSignedQuery || first.ResponseBytes == 0 {
		t.Fatalf("first discovery=%+v", first)
	}
	second, err := discoveryClient.discover(context.Background())
	if err != nil || second.ResponseBytes != 0 || len(second.Targets) != 1 || second.Targets[0].URL != first.Targets[0].URL {
		t.Fatalf("304 cache second=%+v first=%+v err=%v", second, first, err)
	}
}

func TestDiscoveryLatin1FallbackAndInvalidSignedURL(t *testing.T) {
	validURL := "https://oca.example/speedtest?" + testSignedQuery
	body := []byte(`{"client":{},"targets":[{"url":`)
	validJSON, _ := json.Marshal(validURL)
	body = append(body, validJSON...)
	body = append(body, []byte(`,"location":{"city":"Bogot`)...)
	body = append(body, 0xe1)
	body = append(body, []byte(`","country":"CO"}},{"url":"https://bad.example/speedtest?t=`)...)
	body = append(body, 0xff)
	body = append(body, []byte(`","location":{}}]}`)...)
	parsed, err := decodeDiscovery(body)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.EncodingFallback != "latin-1" || len(parsed.Targets) != 1 || parsed.Targets[0].URL != validURL || parsed.Targets[0].Location.City != "Bogotá" {
		t.Fatalf("fallback discovery=%+v", parsed)
	}
}

func TestDiscoveryBoundsAndRedirectRejection(t *testing.T) {
	t.Run("oversize", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			_, _ = writer.Write([]byte(`{"client":{},"targets":[]}`))
			_, _ = writer.Write(bytes.Repeat([]byte(" "), int(maxDiscoveryBytes+1)))
		}))
		defer server.Close()
		client := &discoverer{transport: testTransport(t, server), endpoint: server.URL, token: "secret"}
		if _, err := client.discover(context.Background()); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("oversize error=%v", err)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, "/other", http.StatusFound)
		}))
		defer server.Close()
		client := &discoverer{transport: testTransport(t, server), endpoint: server.URL, token: "secret"}
		if _, err := client.discover(context.Background()); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("redirect error=%v", err)
		}
	})
}

func TestTransportProxyDisabledByDefaultAndOptIn(t *testing.T) {
	cfg := defaultOptions()
	transport, err := newHTTPTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	httpTr := transport.client.Transport.(*http.Transport)
	if httpTr.Proxy != nil {
		t.Fatal("default Fast.com transport must not enable environment proxy")
	}

	cfg.UseEnvProxy = true
	transport, err = newHTTPTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	httpTr = transport.client.Transport.(*http.Transport)
	if httpTr.Proxy == nil {
		t.Fatal("opt-in UseEnvProxy did not enable environment proxy")
	}
}
