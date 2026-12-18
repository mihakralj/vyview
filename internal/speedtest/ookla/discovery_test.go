package ookla

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigurationPrecedenceAndValidation(t *testing.T) {
	data := []byte(`{
		"app":{"ispName":"Example ISP","saveTestResultUrl":"","resultFormat":"json","license":{"version":"v1"}},
		"suite":{
			"global":{"engine":{"testDurationSeconds":12,"threadCount":2,"packetSizeBytes":1000000},"dynamic":{"stableStop":{"isEnabled":true,"fastEmaPeriod":3,"slowEmaPeriod":5,"stopCount":2,"stopDelta":100},"download":{"isScalingEnabled":true,"scalingFactor":50000,"maxConnections":6}},"loadedLatency":{"enableTcp":true,"minDelayMicros":1000,"maxDelayMicros":1000}},
			"testStage":{"serverSelection":{"serverCount":4,"pingCount":2,"maxConcurrency":3,"latencyMethod":"mean"},"latency":{"pingCount":2},"download":{"testDurationSeconds":8,"threadCount":3,"maxBytesPerConnection":2000000},"upload":{"testDurationSeconds":9,"isClientPrimaryMeasureMethod":true}}
		},
		"servers":[{"id":"7","host":"test.example:8080","name":"Test"}]
	}`)
	config, err := parseConfiguration(data)
	if err != nil {
		t.Fatal(err)
	}
	if config.ISP != "Example ISP" || config.ResultFormat != "json" || config.LicenseVersion != "v1" || len(config.Servers) != 1 || config.Servers[0].Port != 8080 {
		t.Fatalf("app/server parsing = %+v", config)
	}
	if config.Servers[0].ID != 7 || config.Servers[0].Host != "test.example" || config.Servers[0].Address() != "test.example:8080" {
		t.Fatalf("numeric-string ID/host port normalization = %+v", config.Servers[0])
	}
	if config.Engine.Download.DurationSeconds != 8 || config.Engine.Upload.DurationSeconds != 9 ||
		config.Engine.Download.ThreadCount != 3 || config.Engine.Upload.ThreadCount != 2 ||
		config.Engine.Download.PacketSizeBytes != 1000000 || config.Engine.Download.MaxBytesPerConnection != 2000000 ||
		config.Engine.Download.Scaling.MaxConnections != 6 || !config.Engine.Download.Scaling.Enabled ||
		config.Engine.Upload.Scaling.MaxConnections != 22 || !config.Engine.Upload.ClientPrimary ||
		config.Engine.IdlePingCount != 2 || config.Engine.Selection.LatencyMethod != "mean" || !config.Engine.Loaded.TCP {
		t.Fatalf("configuration precedence = %+v", config.Engine)
	}
	if _, err := parseConfiguration(append(data, []byte("garbage")...)); err == nil {
		t.Fatal("accepted trailing configuration data")
	}
}

func TestAdvertisedServerAddressForms(t *testing.T) {
	for _, test := range []struct {
		name    string
		json    string
		address string
	}{
		{"numeric ID and bare host", `{"id":7,"host":"test.example"}`, "test.example:8080"},
		{"string ID and host port", `{"id":"7","host":"test.example:8081"}`, "test.example:8081"},
		{"bracketed IPv6 host port", `{"id":"7","host":"[2001:db8::1]:8081"}`, "[2001:db8::1]:8081"},
		{"bare IPv6", `{"id":7,"host":"2001:db8::1"}`, "[2001:db8::1]:8080"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config, err := parseConfiguration([]byte(`{"servers":[` + test.json + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			if got := config.Servers[0].Address(); got != test.address {
				t.Fatalf("Address()=%q, want %q", got, test.address)
			}
		})
	}
	for _, invalid := range []string{
		`{"id":"not-a-number","host":"test.example"}`,
		`{"id":7,"host":"test.example:bad"}`,
		`{"id":7,"host":"test.example:8081","port":8082}`,
		`{"id":7,"host":"test.example:70000"}`,
	} {
		if _, err := parseConfiguration([]byte(`{"servers":[` + invalid + `]}`)); err == nil {
			t.Errorf("accepted invalid server %s", invalid)
		}
	}
}

func TestBoundedConfigurationFetchAndHeaders(t *testing.T) {
	requestErr := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" || r.URL.Query().Get("deviceId") != "synthetic-device" || r.URL.Query().Get("serverid") != "7" {
			requestErr <- &testError{"request metadata mismatch"}
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		requestErr <- nil
		_, _ = w.Write([]byte(`{"app":{"ispName":"Local"},"servers":[{"id":7,"host":"127.0.0.1","port":8080}]}`))
	}))
	defer server.Close()
	config, err := fetchConfiguration(context.Background(), discoveryOptions{
		Endpoint: server.URL, ServerID: 7, Timeout: time.Second,
		DeviceID: func(context.Context) string { return "synthetic-device" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-requestErr; err != nil || config.ISP != "Local" {
		t.Fatalf("request error=%v config=%+v", err, config)
	}
}

type testError struct{ text string }

func (e *testError) Error() string { return e.text }

func TestConfigurationRejectsArithmeticOverflow(t *testing.T) {
	for _, test := range []struct {
		name   string
		format string
	}{
		{"duration", `{"suite":{"testStage":{"download":{"testDurationSeconds":%d}}}}`},
		{"minimum duration", `{"suite":{"testStage":{"download":{"minTestDurationSeconds":%d}}}}`},
		{"stable period", `{"suite":{"global":{"dynamic":{"stableStop":{"fastEmaPeriod":%d}}}}}`},
		{"loaded delay", `{"suite":{"global":{"loadedLatency":{"maxDelayMicros":%d}}}}`},
		{"loaded burst", `{"suite":{"global":{"loadedLatency":{"maxBurstCount":%d}}}}`},
		{"packet loss delay", `{"suite":{"testStage":{"packetLoss":{"packetLossDelayMicroseconds":%d}}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := []byte(fmt.Sprintf(test.format, math.MaxInt))
			if _, err := parseConfiguration(data); err == nil {
				t.Fatal("accepted overflowing raw configuration integer")
			}
		})
	}
}

func TestValidateEngineSettingsCeilingsAndLatencyMethod(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string
	}{
		{"duration above 300", `{"suite":{"testStage":{"download":{"testDurationSeconds":301}}}}`},
		{"min duration above 300", `{"suite":{"testStage":{"upload":{"minTestDurationSeconds":301}}}}`},
		{"loaded max delay above 60s", `{"suite":{"global":{"loadedLatency":{"maxDelayMicros":60000001}}}}`},
		{"unknown latencyMethod", `{"suite":{"testStage":{"serverSelection":{"latencyMethod":"p99"}}}}`},
		{"empty latencyMethod", `{"suite":{"testStage":{"serverSelection":{"latencyMethod":""}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseConfiguration([]byte(tc.json)); err == nil {
				t.Fatalf("accepted invalid configuration: %s", tc.json)
			}
		})
	}
	for _, method := range []string{"Min", "min", "TrimmedMean", "MEAN", "median"} {
		cfg, err := parseConfiguration([]byte(fmt.Sprintf(`{"suite":{"testStage":{"download":{"testDurationSeconds":300,"minTestDurationSeconds":300},"serverSelection":{"latencyMethod":%q}},"global":{"loadedLatency":{"maxDelayMicros":60000000}}}}`, method)))
		if err != nil || cfg.Engine.Selection.LatencyMethod != method {
			t.Fatalf("valid method %q failed: %v", method, err)
		}
	}
}

func TestSanitizeDiscoveryErrorHandlesNilURLCause(t *testing.T) {
	const deviceID = "secret-device-123"
	original := &url.Error{
		Op:  "Get",
		URL: "https://example.test/config?deviceId=" + deviceID,
		Err: nil,
	}
	err := sanitizeDiscoveryError(original, deviceID)
	if err == nil {
		t.Fatal("expected non-nil sanitized error")
	}
	if strings.Contains(err.Error(), deviceID) {
		t.Fatalf("sanitized error leaked deviceID: %v", err)
	}
}

func TestProbeServerAndSelectServer(t *testing.T) {
	fast := newMockNativeServer(t)
	slow := newMockNativeServer(t)
	slow.pingDelay = 25 * time.Millisecond

	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadListener.Addr().(*net.TCPAddr).Port
	_ = deadListener.Close()

	serverFromAddr := func(id int64, name, addr string) Server {
		host, portText, splitErr := net.SplitHostPort(addr)
		if splitErr != nil {
			t.Fatal(splitErr)
		}
		port, _ := strconv.Atoi(portText)
		return Server{ID: id, Host: host, Port: port, Name: name}
	}
	fastSrv := serverFromAddr(10, "Fast", fast.address())
	slowSrv := serverFromAddr(20, "Slow", slow.address())
	deadSrv := Server{ID: 30, Host: "127.0.0.1", Port: deadPort, Name: "Dead"}

	t.Run("probeServer success and errors", func(t *testing.T) {
		settings := selectionSettings{PingCount: 3, LatencyMethod: "min"}
		good := probeServer(context.Background(), fastSrv, settings, nil, time.Second)
		if good.Error != "" || good.ErrorCode != 0 || len(good.Samples) != 3 || good.Latency < 0 {
			t.Fatalf("good probe = %+v", good)
		}
		badDial := probeServer(context.Background(), deadSrv, settings, nil, 200*time.Millisecond)
		if badDial.Error == "" || badDial.ErrorCode != 1 {
			t.Fatalf("dead probe = %+v", badDial)
		}
		badMethod := probeServer(context.Background(), fastSrv, selectionSettings{PingCount: 1, LatencyMethod: "unknown"}, nil, time.Second)
		if badMethod.Error == "" || badMethod.ErrorCode != 1 {
			t.Fatalf("bad method probe = %+v", badMethod)
		}
	})

	t.Run("selectServer manual ID host IPv6 and empty list", func(t *testing.T) {
		cfg := configuration{
			Engine: defaultEngineSettings(),
			Servers: []Server{
				{ID: 1, Host: "edge.example", Port: 8080, Name: "Edge"},
				{ID: 2, Host: "2001:db8::1", Port: 8080, Name: "IPv6"},
			},
		}
		got, details, err := selectServer(context.Background(), cfg, 1, "", nil, time.Second, true)
		if err != nil || got.ID != 1 || details == nil || details.SelectionMethod != "manual" || details.SelectedServerID != 1 {
			t.Fatalf("manual ID = %+v details=%+v err=%v", got, details, err)
		}
		if _, _, err := selectServer(context.Background(), cfg, 999, "", nil, time.Second, false); err == nil {
			t.Fatal("expected missing server ID error")
		}
		got, details, err = selectServer(context.Background(), cfg, 0, "EDGE.EXAMPLE", nil, time.Second, false)
		if err != nil || got.ID != 1 || details != nil {
			t.Fatalf("manual host = %+v details=%+v err=%v", got, details, err)
		}
		got, _, err = selectServer(context.Background(), cfg, 0, "2001:db8::1", nil, time.Second, false)
		if err != nil || got.ID != 2 {
			t.Fatalf("manual bare IPv6 host = %+v err=%v", got, err)
		}
		if _, _, err := selectServer(context.Background(), cfg, 0, "missing.example", nil, time.Second, false); err == nil {
			t.Fatal("expected missing server host error")
		}
		emptyCfg := configuration{Engine: defaultEngineSettings()}
		if _, _, err := selectServer(context.Background(), emptyCfg, 0, "", nil, time.Second, false); err == nil {
			t.Fatal("expected empty server list error")
		}
	})

	t.Run("selectServer auto picks lowest latency among healthy and dead servers", func(t *testing.T) {
		cfg := configuration{
			Engine:  defaultEngineSettings(),
			Servers: []Server{deadSrv, slowSrv, fastSrv},
		}
		cfg.Engine.Selection = selectionSettings{ServerCount: 3, PingCount: 2, MaxConcurrency: 3, LatencyMethod: "min"}
		chosen, details, err := selectServer(context.Background(), cfg, 0, "", nil, time.Second, true)
		if err != nil {
			t.Fatalf("selectServer auto: %v", err)
		}
		if chosen.ID != fastSrv.ID {
			t.Fatalf("chosen=%+v, want fast server %d", chosen, fastSrv.ID)
		}
		if details == nil || details.SelectedServerID != fastSrv.ID || len(details.Servers) != 3 {
			t.Fatalf("selection details = %+v", details)
		}
	})

	t.Run("selectServer all probes fail and canceled context", func(t *testing.T) {
		cfg := configuration{
			Engine:  defaultEngineSettings(),
			Servers: []Server{deadSrv},
		}
		cfg.Engine.Selection = selectionSettings{ServerCount: 1, PingCount: 1, MaxConcurrency: 1, LatencyMethod: "min"}
		_, _, err := selectServer(context.Background(), cfg, 0, "", nil, 200*time.Millisecond, false)
		if err == nil || !strings.Contains(err.Error(), "all native server selection probes failed") {
			t.Fatalf("all-failed err = %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err = selectServer(ctx, cfg, 0, "", nil, time.Second, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled selectServer err = %v, want context.Canceled", err)
		}
	})
}

func TestConfigurationBodyLimitAndNoPublicHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat(" ", maxConfigBody+1)))
	}))
	defer server.Close()
	_, err := fetchConfiguration(context.Background(), discoveryOptions{Endpoint: server.URL, Timeout: time.Second, DeviceID: func(context.Context) string { return "" }})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("bounded response error = %v", err)
	}
	if _, err := fetchConfiguration(context.Background(), discoveryOptions{Endpoint: "http://example.com/config", Timeout: time.Second, DeviceID: func(context.Context) string { return "" }}); err == nil {
		t.Fatal("accepted plaintext public configuration")
	}
}

func TestDiscoveryErrorsDoNotLeakDeviceID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	endpoint := server.URL
	server.Close() // deterministic loopback connection refusal
	const deviceID = "synthetic-private-device/value"
	_, err := fetchConfiguration(context.Background(), discoveryOptions{
		Endpoint: endpoint, Timeout: time.Second,
		DeviceID: func(context.Context) string { return deviceID },
	})
	if err == nil {
		t.Fatal("closed loopback endpoint unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), deviceID) || strings.Contains(err.Error(), "synthetic-private-device") || strings.Contains(err.Error(), "deviceId=") {
		t.Fatalf("discovery error leaked identifying query: %v", err)
	}
}

func TestDiscoveryErrorsPreserveContextWithoutSensitiveCause(t *testing.T) {
	const deviceID = "private-device/value"
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		original := &url.Error{
			Op:  "Get",
			URL: "https://example.test/config?deviceId=" + url.QueryEscape(deviceID),
			Err: fmt.Errorf("request containing %s: %w", deviceID, cause),
		}
		err := sanitizeDiscoveryError(original, deviceID)
		if !errors.Is(err, cause) {
			t.Errorf("lost context identity %v: %v", cause, err)
		}
		if strings.Contains(err.Error(), deviceID) || strings.Contains(err.Error(), "private-device") {
			t.Errorf("redacted error leaked device ID: %v", err)
		}
		unwrapped := errors.Unwrap(err)
		if !errors.Is(unwrapped, cause) || strings.Contains(unwrapped.Error(), deviceID) {
			t.Errorf("unsafe or incorrect unwrapped cause: %v", unwrapped)
		}
	}
}

func TestLoadConfigurationDoesNotFallbackAfterCancellation(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("settings.json", []byte(`{"servers":[{"id":7,"host":"127.0.0.1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := loadConfiguration(ctx, discoveryOptions{
		Timeout: time.Second, DeviceID: func(context.Context) string { return "private-device" },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}

func TestDiscoveryRejectsHTTPSToHTTPRedirect(t *testing.T) {
	const deviceID = "redirect-private-device"
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		_, _ = w.Write([]byte(`{"servers":[]}`))
	}))
	defer target.Close()
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirect.Certificate().Raw})
	if err := os.WriteFile(caPath, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := fetchConfiguration(context.Background(), discoveryOptions{
		Endpoint: redirect.URL, CAPath: caPath, Timeout: time.Second,
		DeviceID: func(context.Context) string { return deviceID },
	})
	if err == nil || !strings.Contains(err.Error(), "redirects are disabled") {
		t.Fatalf("redirect error = %v", err)
	}
	if targetCalls.Load() != 0 {
		t.Fatal("HTTP redirect target was contacted")
	}
	if strings.Contains(err.Error(), deviceID) || strings.Contains(err.Error(), "deviceId=") {
		t.Fatalf("redirect error leaked device ID: %v", err)
	}
}

func TestConfigurationEnforcesMaxLoadedBurstCeiling(t *testing.T) {
	tooHigh := fmt.Sprintf(`{"suite":{"global":{"loadedLatency":{"maxBurstCount":%d}}}}`, maxLoadedBurst+1)
	if _, err := parseConfiguration([]byte(tooHigh)); err == nil {
		t.Fatalf("accepted maxBurstCount above ceiling %d", maxLoadedBurst)
	}
	atLimit := fmt.Sprintf(`{"suite":{"global":{"loadedLatency":{"maxBurstCount":%d}}}}`, maxLoadedBurst)
	config, err := parseConfiguration([]byte(atLimit))
	if err != nil || config.Engine.Loaded.MaxBurst != maxLoadedBurst {
		t.Fatalf("at-limit maxBurstCount=%+v err=%v", config.Engine.Loaded, err)
	}
}

func TestConfigurationNeverSendsAHashOfTheWANMAC(t *testing.T) {
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.URL.Query().Get("deviceId")
		_, _ = w.Write([]byte(`{"servers":[{"id":7,"host":"127.0.0.1","port":8080}]}`))
	}))
	defer server.Close()
	if _, err := fetchConfiguration(context.Background(), discoveryOptions{Endpoint: server.URL, Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	if id, want := <-got, deviceIDFromMAC(nil); id != want {
		t.Fatalf("deviceId = %q, want the fixed %q", id, want)
	}
}
