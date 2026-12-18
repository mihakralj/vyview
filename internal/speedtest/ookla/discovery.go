package ookla

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/netutil"
)

type rawEngineFields struct {
	TestDurationSeconds          *int   `json:"testDurationSeconds"`
	MinTestDurationSeconds       *int   `json:"minTestDurationSeconds"`
	ThreadCount                  *int   `json:"threadCount"`
	PacketSizeBytes              *int64 `json:"packetSizeBytes"`
	PingCount                    *int   `json:"pingCount"`
	MaxBytesPerConnection        *int64 `json:"maxBytesPerConnection"`
	IsUploadFirst                *bool  `json:"isUploadFirst"`
	IsServerUploadEnabled        *bool  `json:"isServerUploadEnabled"`
	IsClientPrimaryMeasureMethod *bool  `json:"isClientPrimaryMeasureMethod"`
}

type rawStableStop struct {
	IsEnabled       *bool `json:"isEnabled"`
	IsReportEnabled *bool `json:"isReportEnabled"`
	FastPeriod      *int  `json:"fastEmaPeriod"`
	SlowPeriod      *int  `json:"slowEmaPeriod"`
	StopCount       *int  `json:"stopCount"`
	StopDelta       *int  `json:"stopDelta"`
}

type rawScaling struct {
	Enabled        *bool  `json:"isScalingEnabled"`
	ScalingFactor  *int64 `json:"scalingFactor"`
	MaxConnections *int   `json:"maxConnections"`
}

type rawLoaded struct {
	EnableTCP      *bool `json:"enableTcp"`
	EnableUDP      *bool `json:"enableUdp"`
	MinDelayMicros *int  `json:"minDelayMicros"`
	MaxDelayMicros *int  `json:"maxDelayMicros"`
	MinBurstCount  *int  `json:"minBurstCount"`
	MaxBurstCount  *int  `json:"maxBurstCount"`
	ReportSamples  *bool `json:"reportSamples"`
}

type rawSelection struct {
	ServerCount    *int    `json:"serverCount"`
	PingCount      *int    `json:"pingCount"`
	MaxConcurrency *int    `json:"maxConcurrency"`
	LatencyMethod  *string `json:"latencyMethod"`
}

type rawPacketLoss struct {
	DelayMicros *int     `json:"packetLossDelayMicroseconds"`
	SendCutoff  *float64 `json:"packetLossSendCutoffPercentage"`
}

// flexibleInt64 accepts the numeric strings used by the current Ookla
// configuration service as well as the JSON numbers used by older fixtures.
type flexibleInt64 int64

func (value *flexibleInt64) UnmarshalJSON(data []byte) error {
	var number json.Number
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err == nil {
		parsed, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid integer %q", number.String())
		}
		*value = flexibleInt64(parsed)
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return errors.New("expected an integer or decimal string")
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid decimal string %q", text)
	}
	*value = flexibleInt64(parsed)
	return nil
}

type rawServer struct {
	ID       flexibleInt64 `json:"id"`
	Host     string        `json:"host"`
	Port     int           `json:"port"`
	Name     string        `json:"name"`
	Location string        `json:"location"`
	Country  string        `json:"country"`
	IP       string        `json:"ip"`
}

type rawConfiguration struct {
	App struct {
		ISPName           string `json:"ispName"`
		SaveTestResultURL string `json:"saveTestResultUrl"`
		ResultFormat      string `json:"resultFormat"`
		License           struct {
			Version string `json:"version"`
		} `json:"license"`
	} `json:"app"`
	Suite struct {
		Global struct {
			Engine  rawEngineFields `json:"engine"`
			Dynamic struct {
				StableStop rawStableStop `json:"stableStop"`
				Upload     rawScaling    `json:"upload"`
				Download   rawScaling    `json:"download"`
			} `json:"dynamic"`
			LoadedLatency rawLoaded `json:"loadedLatency"`
		} `json:"global"`
		TestStage struct {
			ServerSelection rawSelection    `json:"serverSelection"`
			Latency         rawEngineFields `json:"latency"`
			Download        rawEngineFields `json:"download"`
			Upload          rawEngineFields `json:"upload"`
			PacketLoss      rawPacketLoss   `json:"packetLoss"`
		} `json:"testStage"`
	} `json:"suite"`
	Servers []rawServer `json:"servers"`
}

type stageSettings struct {
	DurationSeconds       int
	MinDurationSeconds    int
	ThreadCount           int
	PacketSizeBytes       int64
	MaxBytesPerConnection int64
	Scaling               scalingConfig
	ServerUploadEnabled   bool
	ClientPrimary         bool
}

type loadedSettings struct {
	TCP            bool
	UDP            bool
	MinDelayMicros int
	MaxDelayMicros int
	MinBurst       int
	MaxBurst       int
	ReportSamples  bool
}

type selectionSettings struct {
	ServerCount    int
	PingCount      int
	MaxConcurrency int
	LatencyMethod  string
}

type engineSettings struct {
	UploadFirst      bool
	IdlePingCount    int
	Download         stageSettings
	Upload           stageSettings
	Stable           stableStopConfig
	Loaded           loadedSettings
	Selection        selectionSettings
	PacketLossDelay  time.Duration
	PacketLossCutoff float64
}

type configuration struct {
	ISP            string
	SaveURL        string
	ResultFormat   string
	LicenseVersion string
	Servers        []Server
	Engine         engineSettings
}

func defaultStage() stageSettings {
	return stageSettings{
		DurationSeconds: 15, MinDurationSeconds: 5, ThreadCount: 1,
		PacketSizeBytes: 32_000_000, ServerUploadEnabled: true,
		Scaling: scalingConfig{ScalingFactor: 100000, MaxConnections: 22},
	}
}

func defaultEngineSettings() engineSettings {
	return engineSettings{
		IdlePingCount: 5, Download: defaultStage(), Upload: defaultStage(),
		Stable:          stableStopConfig{FastPeriod: 12, SlowPeriod: 26, StopCount: 9, StopDelta: 420},
		Loaded:          loadedSettings{MinDelayMicros: 50000, MaxDelayMicros: 50000, MinBurst: 1, MaxBurst: 1},
		Selection:       selectionSettings{ServerCount: 10, PingCount: 3, MaxConcurrency: 10, LatencyMethod: "Min"},
		PacketLossDelay: 50 * time.Millisecond, PacketLossCutoff: 0.5,
	}
}

func applyEngineFields(stage *stageSettings, uploadFirst *bool, raw rawEngineFields) {
	if raw.TestDurationSeconds != nil {
		stage.DurationSeconds = *raw.TestDurationSeconds
	}
	if raw.MinTestDurationSeconds != nil {
		stage.MinDurationSeconds = *raw.MinTestDurationSeconds
	}
	if raw.ThreadCount != nil {
		stage.ThreadCount = *raw.ThreadCount
	}
	if raw.PacketSizeBytes != nil {
		stage.PacketSizeBytes = *raw.PacketSizeBytes
	}
	if raw.MaxBytesPerConnection != nil {
		stage.MaxBytesPerConnection = *raw.MaxBytesPerConnection
	}
	if raw.IsUploadFirst != nil {
		*uploadFirst = *raw.IsUploadFirst
	}
	if raw.IsServerUploadEnabled != nil {
		stage.ServerUploadEnabled = *raw.IsServerUploadEnabled
	}
	if raw.IsClientPrimaryMeasureMethod != nil {
		stage.ClientPrimary = *raw.IsClientPrimaryMeasureMethod
	}
}

func applyScaling(target *scalingConfig, raw rawScaling) {
	if raw.Enabled != nil {
		target.Enabled = *raw.Enabled
	}
	if raw.ScalingFactor != nil {
		target.ScalingFactor = *raw.ScalingFactor
	}
	if raw.MaxConnections != nil {
		target.MaxConnections = *raw.MaxConnections
	}
}

func validLatencyMethod(method string) bool {
	return equalFoldASCII(method, "min") ||
		equalFoldASCII(method, "trimmedmean") ||
		equalFoldASCII(method, "mean") ||
		equalFoldASCII(method, "median")
}

func validateEngineSettings(config engineSettings) error {
	for _, stage := range []stageSettings{config.Download, config.Upload} {
		if stage.DurationSeconds <= 0 || stage.DurationSeconds > 300 || stage.MinDurationSeconds < 0 ||
			stage.MinDurationSeconds > 300 ||
			stage.ThreadCount <= 0 || stage.ThreadCount > 64 || stage.PacketSizeBytes <= 0 ||
			stage.PacketSizeBytes > maxTransferSize || stage.MaxBytesPerConnection < 0 ||
			stage.MaxBytesPerConnection > maxTransferSize || stage.Scaling.MaxConnections <= 0 ||
			stage.Scaling.MaxConnections > 64 {
			return errors.New("downloaded native stage settings exceed local bounds")
		}
	}
	if config.IdlePingCount <= 0 || config.IdlePingCount > 100 || config.Selection.ServerCount <= 0 ||
		config.Selection.ServerCount > 100 || config.Selection.PingCount <= 0 || config.Selection.PingCount > 20 ||
		config.Selection.MaxConcurrency <= 0 || config.Selection.MaxConcurrency > 32 ||
		!validLatencyMethod(config.Selection.LatencyMethod) ||
		config.Stable.FastPeriod <= 0 || config.Stable.FastPeriod == math.MaxInt ||
		config.Stable.SlowPeriod <= 0 || config.Stable.SlowPeriod == math.MaxInt || config.Stable.StopCount < 0 ||
		config.Loaded.MinDelayMicros < 0 || config.Loaded.MaxDelayMicros < config.Loaded.MinDelayMicros ||
		config.Loaded.MaxDelayMicros > 60_000_000 ||
		config.Loaded.MinBurst <= 0 || config.Loaded.MaxBurst < config.Loaded.MinBurst || config.Loaded.MaxBurst > maxLoadedBurst ||
		config.PacketLossDelay <= 0 || config.PacketLossDelay > 5*time.Second ||
		config.PacketLossCutoff < 0 || config.PacketLossCutoff > 1 {
		return errors.New("downloaded native global settings exceed local bounds")
	}
	return nil
}

func parseConfiguration(data []byte) (configuration, error) {
	var raw rawConfiguration
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&raw); err != nil {
		return configuration{}, fmt.Errorf("parse Ookla configuration: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return configuration{}, errors.New("Ookla configuration has trailing non-JSON data")
	}
	engine := defaultEngineSettings()
	applyEngineFields(&engine.Download, &engine.UploadFirst, raw.Suite.Global.Engine)
	engine.Upload = engine.Download
	applyEngineFields(&engine.Download, &engine.UploadFirst, raw.Suite.TestStage.Download)
	applyEngineFields(&engine.Upload, &engine.UploadFirst, raw.Suite.TestStage.Upload)
	stable := raw.Suite.Global.Dynamic.StableStop
	if stable.IsEnabled != nil {
		engine.Stable.Enabled = *stable.IsEnabled
	}
	if stable.IsReportEnabled != nil {
		engine.Stable.ReportEnabled = *stable.IsReportEnabled
	}
	if stable.FastPeriod != nil {
		engine.Stable.FastPeriod = *stable.FastPeriod
	}
	if stable.SlowPeriod != nil {
		engine.Stable.SlowPeriod = *stable.SlowPeriod
	}
	if stable.StopCount != nil {
		engine.Stable.StopCount = *stable.StopCount
	}
	if stable.StopDelta != nil {
		engine.Stable.StopDelta = *stable.StopDelta
	}
	applyScaling(&engine.Download.Scaling, raw.Suite.Global.Dynamic.Download)
	applyScaling(&engine.Upload.Scaling, raw.Suite.Global.Dynamic.Upload)
	loaded := raw.Suite.Global.LoadedLatency
	if loaded.EnableTCP != nil {
		engine.Loaded.TCP = *loaded.EnableTCP
	}
	if loaded.EnableUDP != nil {
		engine.Loaded.UDP = *loaded.EnableUDP
	}
	if loaded.MinDelayMicros != nil {
		engine.Loaded.MinDelayMicros = *loaded.MinDelayMicros
	}
	if loaded.MaxDelayMicros != nil {
		engine.Loaded.MaxDelayMicros = *loaded.MaxDelayMicros
	}
	if loaded.MinBurstCount != nil {
		engine.Loaded.MinBurst = *loaded.MinBurstCount
	}
	if loaded.MaxBurstCount != nil {
		engine.Loaded.MaxBurst = *loaded.MaxBurstCount
	}
	if loaded.ReportSamples != nil {
		engine.Loaded.ReportSamples = *loaded.ReportSamples
	}
	selection := raw.Suite.TestStage.ServerSelection
	if selection.ServerCount != nil {
		engine.Selection.ServerCount = *selection.ServerCount
	}
	if selection.PingCount != nil {
		engine.Selection.PingCount = *selection.PingCount
	}
	if selection.MaxConcurrency != nil {
		engine.Selection.MaxConcurrency = *selection.MaxConcurrency
	}
	if selection.LatencyMethod != nil {
		engine.Selection.LatencyMethod = *selection.LatencyMethod
	}
	if raw.Suite.TestStage.Latency.PingCount != nil {
		engine.IdlePingCount = *raw.Suite.TestStage.Latency.PingCount
	}
	if raw.Suite.TestStage.PacketLoss.DelayMicros != nil {
		delayMicros := *raw.Suite.TestStage.PacketLoss.DelayMicros
		if delayMicros <= 0 || int64(delayMicros) > int64(5*time.Second/time.Microsecond) {
			return configuration{}, errors.New("downloaded native packet-loss delay exceeds local bounds")
		}
		engine.PacketLossDelay = time.Duration(delayMicros) * time.Microsecond
	}
	if raw.Suite.TestStage.PacketLoss.SendCutoff != nil {
		engine.PacketLossCutoff = *raw.Suite.TestStage.PacketLoss.SendCutoff
	}
	if err := validateEngineSettings(engine); err != nil {
		return configuration{}, err
	}
	servers := make([]Server, len(raw.Servers))
	for i, advertised := range raw.Servers {
		server := Server{
			ID: int64(advertised.ID), Host: advertised.Host, Port: advertised.Port,
			Name: advertised.Name, Location: advertised.Location, Country: advertised.Country, IP: advertised.IP,
		}
		if err := normalizeAdvertisedServer(&server); err != nil {
			return configuration{}, err
		}
		servers[i] = server
	}
	return configuration{
		ISP: raw.App.ISPName, SaveURL: raw.App.SaveTestResultURL, ResultFormat: raw.App.ResultFormat,
		LicenseVersion: raw.App.License.Version, Servers: servers, Engine: engine,
	}, nil
}

func normalizeAdvertisedServer(server *Server) error {
	if server.Host == "" {
		return errors.New("Ookla configuration contains a server without host")
	}
	if host, portText, err := net.SplitHostPort(server.Host); err == nil {
		port, parseErr := strconv.Atoi(portText)
		if parseErr != nil || port < 1 || port > 65535 {
			return errors.New("Ookla configuration contains an invalid server port")
		}
		if server.Port != 0 && server.Port != port {
			return errors.New("Ookla configuration contains conflicting server ports")
		}
		server.Host, server.Port = host, port
	} else {
		// A missing port is valid; malformed host:port forms are rejected rather
		// than being joined into an ambiguous second port.
		if strings.Count(server.Host, ":") == 1 {
			return errors.New("Ookla configuration contains an invalid server host:port")
		}
		server.Host = strings.TrimPrefix(strings.TrimSuffix(server.Host, "]"), "[")
	}
	if server.Host == "" {
		return errors.New("Ookla configuration contains a server without host")
	}
	if server.Port == 0 {
		server.Port = 8080
	}
	if server.Port < 1 || server.Port > 65535 {
		return errors.New("Ookla configuration contains an invalid server port")
	}
	return nil
}

const maxCABundleBytes = 1 << 20

var defaultConfigURL = configURL

type discoveryOptions struct {
	Endpoint string
	ServerID int64
	Host     string
	SourceIP net.IP
	CAPath   string
	caPool   *x509.CertPool
	Timeout  time.Duration
	DeviceID func(context.Context) string
}

func loadCAPool(path string) (*x509.CertPool, error) {
	f, err := os.Open(path) //nolint:gosec // G304: operator-configured CA bundle path
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat CA certificate: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("CA certificate path must be a regular file")
	}
	pemBytes, err := readBounded(f, maxCABundleBytes)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New("CA certificate bundle contains no certificates")
	}
	return pool, nil
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d-byte limit", limit)
	}
	return data, nil
}

type discoveryRequestError struct {
	op      string
	message string
	cause   error
}

func (e *discoveryRequestError) Error() string {
	return fmt.Sprintf("configuration %s failed: %s", e.op, e.message)
}
func (e *discoveryRequestError) Unwrap() error { return e.cause }

func sanitizeDiscoveryError(err error, deviceID string) error {
	if err == nil {
		return nil
	}
	cause := err
	op := "request"
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		// urlErr.Error includes the complete query, including deviceId. Retain
		// only its operation and redacted underlying network/TLS error text.
		cause = urlErr.Err
		if urlErr.Op != "" {
			op = urlErr.Op
		}
	}
	if cause == nil {
		cause = err
	}
	message := cause.Error()
	if deviceID != "" {
		message = strings.ReplaceAll(message, deviceID, "[redacted]")
		message = strings.ReplaceAll(message, url.QueryEscape(deviceID), "[redacted]")
	}
	// Unwrap only to a canonical context sentinel. Retaining the original error
	// would expose its unredacted URL through errors.Unwrap(err).Error().
	var identity error
	switch {
	case errors.Is(err, context.Canceled):
		identity = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		identity = context.DeadlineExceeded
	}
	return &discoveryRequestError{op: op, message: message, cause: identity}
}

func fetchConfiguration(ctx context.Context, options discoveryOptions) (configuration, error) {
	endpoint := options.Endpoint
	if endpoint == "" {
		endpoint = defaultConfigURL
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return configuration{}, errors.New("invalid configuration endpoint")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return configuration{}, errors.New("configuration endpoint must use HTTPS")
	}
	if parsed.Scheme == "http" {
		host := parsed.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return configuration{}, errors.New("plaintext configuration is allowed only for loopback tests")
		}
	}
	query := parsed.Query()
	query.Set("uname", runtime.GOOS+"/"+runtime.GOARCH)
	query.Set("hid", "")
	query.Set("sid", "")
	// Without an injected ID, send the fixed hash Ookla's client uses when no
	// MAC is found: a SHA-256 of the WAN MAC is reversible from its vendor prefix.
	deviceIDValue := deviceIDFromMAC(nil)
	if options.DeviceID != nil {
		deviceIDValue = options.DeviceID(ctx)
	}
	query.Set("deviceId", deviceIDValue)
	if options.ServerID != 0 {
		query.Set("serverid", strconv.FormatInt(options.ServerID, 10))
	}
	if options.Host != "" {
		query.Set("serverhost", options.Host)
	}
	parsed.RawQuery = query.Encode()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 64 << 10
	defer transport.CloseIdleConnections()
	pool := options.caPool
	if pool == nil && options.CAPath != "" {
		pool, err = loadCAPool(options.CAPath)
		if err != nil {
			return configuration{}, err
		}
	}
	if pool != nil {
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	dialer := &net.Dialer{Timeout: options.Timeout}
	if options.SourceIP != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: options.SourceIP}
	}
	transport.DialContext = netutil.SafeDialContext(dialer, "")
	client := &http.Client{
		Transport: transport, Timeout: options.Timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			// Reject all redirects, including HTTPS-to-HTTP and any redirect that
			// might forward the identifying query to a different origin.
			return errors.New("configuration redirects are disabled")
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return configuration{}, sanitizeDiscoveryError(err, deviceIDValue)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "ookla-cli/"+nativeVersion+" "+runtime.GOOS+"/"+runtime.GOARCH)
	response, err := client.Do(request)
	if err != nil {
		return configuration{}, sanitizeDiscoveryError(err, deviceIDValue)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return configuration{}, fmt.Errorf("configuration endpoint returned HTTP %d", response.StatusCode)
	}
	body, err := readBounded(response.Body, maxConfigBody)
	if err != nil {
		return configuration{}, err
	}
	return parseConfiguration(body)
}

func loadConfiguration(ctx context.Context, options discoveryOptions) (configuration, error) {
	if options.caPool == nil && options.CAPath != "" {
		pool, err := loadCAPool(options.CAPath)
		if err != nil {
			return configuration{}, err
		}
		options.caPool = pool
	}
	config, err := fetchConfiguration(ctx, options)
	if err == nil {
		return config, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return configuration{}, ctxErr
	}
	return configuration{}, fmt.Errorf("configuration retrieval failed: %w", err)
}

func probeServer(ctx context.Context, server Server, settings selectionSettings, sourceIP net.IP, timeout time.Duration) selectionCandidate {
	candidate := selectionCandidate{Server: server}
	conn, err := dialNative(ctx, server.Address(), sourceIP, timeout)
	if err != nil {
		candidate.Error = err.Error()
		candidate.ErrorCode = 1
		return candidate
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.handshake(ctx, ""); err != nil {
		candidate.Error = err.Error()
		candidate.ErrorCode = 1
		return candidate
	}
	for i := 0; i < settings.PingCount; i++ {
		latency, err := conn.ping(ctx)
		if err != nil {
			candidate.Error = err.Error()
			candidate.ErrorCode = 1
			candidate.Samples = nil
			return candidate
		}
		candidate.Samples = append(candidate.Samples, latency)
	}
	latency, err := selectLatency(candidate.Samples, settings.LatencyMethod)
	if err != nil {
		candidate.Error = err.Error()
		candidate.ErrorCode = 1
		return candidate
	}
	candidate.Latency = latency
	return candidate
}

func selectServer(ctx context.Context, config configuration, serverID int64, host string, sourceIP net.IP, timeout time.Duration, details bool) (Server, *selectionDetails, error) {
	if serverID != 0 {
		for _, server := range config.Servers {
			if server.ID == serverID {
				selection := &selectionDetails{SelectedServerID: server.ID, SelectionMethod: "manual", Servers: []selectionCandidate{{Server: server}}}
				return server, selectionIf(details, selection), nil
			}
		}
		return Server{}, nil, fmt.Errorf("server ID %d was not advertised", serverID)
	}
	if host != "" {
		trimmedHost := strings.Trim(host, "[]")
		for _, server := range config.Servers {
			if equalFoldASCII(server.Host, trimmedHost) {
				selection := &selectionDetails{SelectedServerID: server.ID, SelectionMethod: "manual", Servers: []selectionCandidate{{Server: server}}}
				return server, selectionIf(details, selection), nil
			}
		}
		return Server{}, nil, fmt.Errorf("server host %q was not advertised", host)
	}
	settings := config.Engine.Selection
	count := settings.ServerCount
	if count > len(config.Servers) {
		count = len(config.Servers)
	}
	if count == 0 {
		return Server{}, nil, errors.New("no Ookla servers were returned")
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan Server)
	results := make(chan selectionCandidate, count)
	workers := settings.MaxConcurrency
	if workers > count {
		workers = count
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for server := range jobs {
				select {
				case results <- probeServer(probeCtx, server, settings, sourceIP, timeout):
				case <-probeCtx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, server := range config.Servers[:count] {
			select {
			case jobs <- server:
			case <-probeCtx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()
	selection := &selectionDetails{Servers: make([]selectionCandidate, 0, count)}
	best := -1
	for candidate := range results {
		selection.Servers = append(selection.Servers, candidate)
		if candidate.Error == "" && (best < 0 || candidate.Latency < selection.Servers[best].Latency) {
			best = len(selection.Servers) - 1
		}
	}
	if err := ctx.Err(); err != nil {
		return Server{}, nil, err
	}
	if best < 0 {
		details := make([]error, 0, len(selection.Servers))
		for _, candidate := range selection.Servers {
			if candidate.Error != "" {
				details = append(details, fmt.Errorf("%s: %s", candidate.Server.Address(), candidate.Error))
			}
		}
		return Server{}, nil, fmt.Errorf("all native server selection probes failed: %w", errors.Join(details...))
	}
	chosen := selection.Servers[best]
	selection.SelectedServerID = chosen.Server.ID
	selection.SelectedLatency = chosen.Latency
	// UNRESOLVED: the native server-specific adjustment is not invented here;
	// raw samples and the unadjusted selected aggregate remain visible internally.
	return chosen.Server, selectionIf(details, selection), nil
}

func selectionIf(enabled bool, selection *selectionDetails) *selectionDetails {
	if enabled {
		return selection
	}
	return nil
}
