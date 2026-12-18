package ookla

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/output"
)

var errStageComplete = errors.New("transfer byte plan complete")

type runner struct {
	options   runOptions
	writer    *output.Writer
	stderr    io.Writer
	config    configuration
	server    Server
	selection *selectionDetails
	sourceIP  net.IP
	result    Result
	loss      *packetLossSession

	instrumenter         instrumentationSink
	instrumentationMu    sync.Mutex
	instrumentationState output.Instrumentation

	emitMu      sync.Mutex
	diagMu      sync.Mutex
	diagnostics []string
	plannedMu   sync.Mutex
	plannedAll  int64
	dial        func(context.Context, string, net.IP, time.Duration) (*nativeConn, error)
}

func (r *runner) dialConn(ctx context.Context) (*nativeConn, error) {
	if r.dial != nil {
		return r.dial(ctx, r.server.Address(), r.sourceIP, r.options.timeout)
	}
	return dialNative(ctx, r.server.Address(), r.sourceIP, r.options.timeout)
}

func (r *runner) event(eventType, phase string, value any) error {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	var err error
	if r.writer.Format == output.JSONL {
		err = writeNativeProgressEvent(r.writer.Out, eventType, value)
	} else {
		err = r.writer.Event(eventType, phase, value)
	}
	if err != nil {
		return &stopReasonError{reason: output.StopReasonOutputError, err: err}
	}
	return nil
}

func (r *runner) progress(format string, args ...any) error {
	if !r.options.progress {
		return nil
	}
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	if err := r.writer.Progress(format, args...); err != nil {
		return &stopReasonError{reason: output.StopReasonOutputError, err: err}
	}
	return nil
}

// maxDiagnostics bounds the retained diagnostics: their count follows
// server-sent records, and nothing in vyview reads past the first few.
const maxDiagnostics = 64

func (r *runner) diagnostic(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	r.diagMu.Lock()
	if len(r.diagnostics) < maxDiagnostics {
		r.diagnostics = append(r.diagnostics, message)
	}
	r.diagMu.Unlock()
	if r.options.verbose > 0 {
		// Diagnostics and human progress share stderr and must not interleave.
		r.emitMu.Lock()
		_, _ = fmt.Fprintln(r.stderr, message)
		r.emitMu.Unlock()
	}
}

func (r *runner) run(ctx context.Context) (runErr error) {
	var idle pingResult
	var idleMeasured bool
	defer func() {
		if runErr != nil {
			r.instrument(output.PhaseError, output.StatusError, func(snapshot *output.Instrumentation) {
				snapshot.StopReason = instrumentationStopReason(runErr)
			})
			return
		}
		r.instrument(output.PhaseComplete, output.StatusComplete, func(snapshot *output.Instrumentation) {
			snapshot.Progress = instrumentationProgress(1)
			if snapshot.LatencyMS == nil {
				switch {
				case r.result.Upload.Latency != nil:
					latency := r.result.Upload.Latency.IQM
					snapshot.LatencyMS = &latency
					snapshot.JitterMS = instrumentationJitter(r.result.Upload.Latency.Jitter, r.result.Upload.Latency.Count)
				case r.result.Download.Latency != nil:
					latency := r.result.Download.Latency.IQM
					snapshot.LatencyMS = &latency
					snapshot.JitterMS = instrumentationJitter(r.result.Download.Latency.Jitter, r.result.Download.Latency.Count)
				case idleMeasured:
					latency := idle.Latency
					snapshot.LatencyMS = &latency
					snapshot.JitterMS = instrumentationJitter(idle.Jitter, r.config.Engine.IdlePingCount)
				}
			}
		})
	}()
	r.instrument(output.PhaseSelection, output.StatusComplete, nil)
	r.result = Result{
		Profile: nativeProfile, Type: "result", Server: r.server, ISP: r.config.ISP,
		Selection: r.selection, Result: persistenceState{},
	}
	if r.selection != nil {
		if err := r.event("serverSelection", "selection", r.selection); err != nil {
			return err
		}
	}
	r.instrument(output.PhaseLatency, output.StatusRunning, func(snapshot *output.Instrumentation) {
		snapshot.Progress = instrumentationProgress(0)
	})
	var err error
	idle, err = r.measureIdle(ctx)
	if err != nil {
		return err
	}
	idleMeasured = true
	r.result.Ping = idle
	r.instrument(output.PhaseLatency, output.StatusComplete, func(snapshot *output.Instrumentation) {
		snapshot.Progress = instrumentationProgress(1)
		snapshot.LatencyMS = &idle.Latency
		snapshot.JitterMS = instrumentationJitter(idle.Jitter, r.config.Engine.IdlePingCount)
	})
	var loss *packetLossSession
	if r.config.Engine.Loaded.UDP {
		r.result.LoadedUDPStatus = "unsupported"
		r.diagnostic("loaded UDP latency is unsupported; packet loss uses an independent four-field LOSS session")
	}
	if !r.options.noPacketLoss {
		r.instrument(output.PhasePacketLoss, output.StatusRunning, func(snapshot *output.Instrumentation) {
			snapshot.Progress = instrumentationProgress(0)
		})
		loss, err = startPacketLoss(ctx, r.server, r.sourceIP, r.options.timeout, r.config.Engine.PacketLossDelay, false, nil, nil)
		r.loss = loss
		if err != nil {
			r.instrument(output.PhasePacketLoss, output.StatusPartial, func(snapshot *output.Instrumentation) {
				snapshot.StopReason = instrumentationStopReason(err)
			})
			r.diagnostic("packet loss unavailable: %v", err)
		}
	}
	stages := []string{output.PhaseDownload, output.PhaseUpload}
	if r.config.Engine.UploadFirst {
		stages[0], stages[1] = stages[1], stages[0]
	}
	for _, stage := range stages {
		if stage == "download" && r.options.noDownload || stage == "upload" && r.options.noUpload {
			continue
		}
		settings := r.config.Engine.Download
		if stage == "upload" {
			settings = r.config.Engine.Upload
		}
		r.instrument(stage, output.StatusRunning, func(snapshot *output.Instrumentation) {
			setTransferInstrumentation(snapshot, stage, 0, 0, 0, settings.ThreadCount, nil, nil)
		})
		transfer, err := r.runTransfer(ctx, stage, settings, idle.Latency)
		if err != nil {
			if loss != nil {
				lossResult := loss.close()
				loss = nil
				r.loss = nil
				_ = lossResult
			}
			return fmt.Errorf("%s stage: %w", stage, err)
		}
		if stage == "download" {
			r.result.Download = transfer
		} else {
			r.result.Upload = transfer
		}
		r.instrument(stage, output.StatusComplete, func(snapshot *output.Instrumentation) {
			var latencyMS, jitterMS *float64
			if transfer.Latency != nil {
				latencyMS = &transfer.Latency.IQM
				jitterMS = instrumentationJitter(transfer.Latency.Jitter, transfer.Latency.Count)
			}
			setTransferInstrumentation(snapshot, stage, transfer.Bytes, transfer.Bandwidth, 1, transfer.Connections, latencyMS, jitterMS)
		})
	}
	if loss != nil {
		lossResult := loss.close()
		r.loss = nil
		if lossResult.Err != nil {
			r.diagnostic("packet-loss collection ended early: %v", lossResult.Err)
		}
		if lossResult.Loss >= 0 {
			value := lossResult.Loss
			r.result.PacketLoss = &value
		}
		status := output.StatusComplete
		stopReason := ""
		if lossResult.Err != nil {
			status = output.StatusError
			stopReason = instrumentationStopReason(lossResult.Err)
		} else if lossResult.Loss < 0 {
			status = output.StatusPartial
			stopReason = output.StopReasonMeasurementError
		}
		r.instrument(output.PhasePacketLoss, status, func(snapshot *output.Instrumentation) {
			snapshot.Progress = instrumentationProgress(1)
			snapshot.StopReason = stopReason
		})
	}
	r.result.Timestamp = time.Now().UTC().Format(nativeTimestampLayout)
	r.diagMu.Lock()
	r.result.Diagnostics = append([]string(nil), r.diagnostics...)
	r.diagMu.Unlock()
	if err := renderResult(r.writer, r.result, r.options.unit, r.options.precision, r.options.outputHeader); err != nil {
		return &stopReasonError{reason: output.StopReasonRenderFailed, err: err}
	}
	return nil
}

func (r *runner) measureIdle(ctx context.Context) (pingResult, error) {
	conn, err := r.dialConn(ctx)
	if err != nil {
		return pingResult{}, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.handshake(ctx, ""); err != nil {
		return pingResult{}, err
	}
	if remote, ok := conn.conn.RemoteAddr().(*net.TCPAddr); ok {
		r.server.IP = remote.IP.String()
		r.result.Server.IP = r.server.IP
	}
	externalIP, err := conn.getIP(ctx)
	if err != nil {
		r.diagnostic("GETIP unavailable: %v", err)
		_ = conn.Close()
		return pingResult{}, fmt.Errorf("native idle connection lost during GETIP: %w", err)
	}
	if _, err := conn.capabilities(ctx); err != nil {
		return pingResult{}, err
	}
	r.result.Interface = interfaceForTCPConn(conn.conn, externalIP)
	if err := r.event("testStart", "latency", testStartModel{ISP: r.config.ISP, Interface: r.result.Interface, Server: r.server}); err != nil {
		return pingResult{}, err
	}
	count := r.config.Engine.IdlePingCount
	samples := make([]float64, 0, count)
	for i := 0; i < count; i++ {
		latency, err := conn.ping(ctx)
		if err != nil {
			return pingResult{}, fmt.Errorf("idle PING %d: %w", i, err)
		}
		samples = append(samples, latency)
		stats := summarizeLatency(samples)
		progress := float64(i+1) / float64(count)
		if err := r.event("ping", "latency", pingProgress{Jitter: stats.Jitter, Latency: latency, Progress: progress}); err != nil {
			return pingResult{}, err
		}
		r.instrument(output.PhaseLatency, output.StatusRunning, func(snapshot *output.Instrumentation) {
			snapshot.Progress = instrumentationProgress(progress)
			snapshot.LatencyMS = &latency
		})
		if err := r.progress("Ping %.3f ms (%d/%d)", latency, i+1, count); err != nil {
			return pingResult{}, err
		}
	}
	stats := summarizeLatency(samples)
	r.diagnostic("native command mode: %s", conn.stream.codec.mode)
	return pingResult{Jitter: stats.Jitter, Latency: stats.IQM, Low: stats.Low, High: stats.High}, nil
}

func interfaceForTCPConn(conn net.Conn, externalIP string) *InterfaceInfo {
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return nil
	}
	info := &InterfaceInfo{InternalIP: local.IP.String(), ExternalIP: externalIP}
	interfaces, err := net.Interfaces()
	if err != nil {
		return info
	}
	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip != nil && ip.Equal(local.IP) {
				info.Name = iface.Name
				info.MACAddress = strings.ToUpper(iface.HardwareAddr.String())
				return info
			}
		}
	}
	return info
}

type transferAggregate struct {
	mu           sync.Mutex
	bytes        int64
	reserved     int64
	planComplete bool
	active       int
	running      int
	peak         int
	samples      []throughputSample
	loaded       loadedAggregator
	server       *transferResult
}

func (a *transferAggregate) addBytes(count int64) {
	a.mu.Lock()
	a.bytes += count
	a.mu.Unlock()
}

func (a *transferAggregate) snapshot() (int64, int64, int, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bytes, a.reserved, a.active, a.running, a.peak
}

func (a *transferAggregate) isPlanComplete() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.planComplete
}

func transferRequestSize(direction string, settings stageSettings) int64 {
	if direction == "download" && settings.MaxBytesPerConnection > 0 {
		// STATIC: positive maxBytesPerConnection takes precedence for N.
		return settings.MaxBytesPerConnection
	}
	return settings.PacketSizeBytes
}

func (r *runner) reserve(aggregate *transferAggregate, direction string, size int64) (int64, error) {
	aggregate.mu.Lock()
	defer aggregate.mu.Unlock()
	remaining := size
	stageCap := r.options.maxDownloadBytes
	if direction == "upload" {
		stageCap = r.options.maxUploadBytes
	}
	if stageCap > 0 && aggregate.reserved+remaining > stageCap {
		remaining = stageCap - aggregate.reserved
	}
	r.plannedMu.Lock()
	if r.options.maxTotalBytes > 0 && r.plannedAll+remaining > r.options.maxTotalBytes {
		remaining = r.options.maxTotalBytes - r.plannedAll
	}
	if remaining <= 0 || remaining < size && remaining < 4096 {
		aggregate.planComplete = true
		r.plannedMu.Unlock()
		return 0, errStageComplete
	}
	aggregate.reserved += remaining
	r.plannedAll += remaining
	r.plannedMu.Unlock()
	return remaining, nil
}

func (r *runner) runTransfer(parent context.Context, direction string, settings stageSettings, idleLatencyMs float64) (transferResult, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	aggregate := &transferAggregate{}
	stable, err := newStableStop(r.config.Engine.Stable)
	if err != nil {
		return transferResult{}, err
	}
	start := time.Now()
	duration := r.options.downloadDuration
	if direction == "upload" {
		duration = r.options.uploadDuration
	}
	// Explicit flags have real subsecond durations; otherwise use the downloaded
	// native integer-second setting rather than replacing it with static values.
	if direction == "download" && !r.options.downloadDurationSet || direction == "upload" && !r.options.uploadDurationSet {
		if r.server.ID != 0 || !isLoopbackHost(r.server.Host) {
			duration = time.Duration(settings.DurationSeconds) * time.Second
		}
	}
	workerWG := sync.WaitGroup{}
	// Each worker publishes at most one error and one completion. Size both
	// channels for every possible worker, even if remote initial/max values are
	// inconsistent, so shutdown never strands a sender.
	maxWorkers := max(settings.ThreadCount, settings.Scaling.MaxConnections) + 1
	errCh := make(chan error, maxWorkers)
	workerDone := make(chan struct{}, maxWorkers)
	addWorker := func() {
		aggregate.mu.Lock()
		aggregate.active++
		aggregate.running++
		if aggregate.active > aggregate.peak {
			aggregate.peak = aggregate.active
		}
		aggregate.mu.Unlock()
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			if err := r.transferWorker(ctx, direction, settings, aggregate); err != nil && !errors.Is(err, errStageComplete) && ctx.Err() == nil {
				errCh <- err
			}
			aggregate.mu.Lock()
			aggregate.running--
			aggregate.mu.Unlock()
			workerDone <- struct{}{}
		}()
	}
	for i := 0; i < settings.ThreadCount; i++ {
		addWorker()
	}
	var loadedWG sync.WaitGroup
	if r.config.Engine.Loaded.TCP {
		loadedWG.Add(1)
		go func() {
			defer loadedWG.Done()
			if err := r.loadedTCPWorker(ctx, settings, start, &aggregate.loaded); err != nil && ctx.Err() == nil {
				r.diagnostic("loaded TCP latency unavailable: %v", err)
			}
		}()
	}
	controlTicker := time.NewTicker(100 * time.Millisecond)
	defer controlTicker.Stop()
	scalingTicker := time.NewTicker(500 * time.Millisecond)
	defer scalingTicker.Stop()
	progressTicker := time.NewTicker(time.Duration(r.options.progressInterval) * time.Millisecond)
	defer progressTicker.Stop()
	stageTimer := time.NewTimer(duration)
	defer stageTimer.Stop()
	requestSize := transferRequestSize(direction, settings)
	var runErr error
	allWorkersExited := false
	stopped := false
	for !stopped {
		select {
		case <-parent.Done():
			runErr = parent.Err()
			stopped = true
		case err := <-errCh:
			runErr = err
			stopped = true
		case <-workerDone:
			_, _, _, running, _ := aggregate.snapshot()
			if running == 0 {
				allWorkersExited = true
				stopped = true
			}
		case <-stageTimer.C:
			stopped = true
		case now := <-controlTicker.C:
			elapsedUs := now.Sub(start).Microseconds()
			bytes, reserved, active, running, _ := aggregate.snapshot()
			progress, err := transferProgress(elapsedUs, bytes, duration.Microseconds(), (time.Duration(settings.MinDurationSeconds) * time.Second).Microseconds(), settings.MaxBytesPerConnection, active)
			if err != nil {
				runErr = err
				stopped = true
				break
			}
			rate := estimateThroughput(aggregate.samples, bytes, elapsedUs, progress, true)
			aggregate.samples = appendThroughputSample(aggregate.samples, bytes, elapsedUs, progress)
			if stable.add(float64(rate)) && stable.config.Enabled {
				stopped = true
			}
			if r.loss != nil && progress >= r.config.Engine.PacketLossCutoff {
				r.loss.stopSending()
			}
			// Ordinary native completion is a terminal condition, not merely a
			// progress display value waiting for the full wall-clock timer.
			if progress >= 1 {
				stopped = true
			}
			if running == 0 && reserved > 0 && (aggregate.isPlanComplete() || r.bytePlanComplete(direction, reserved, requestSize)) {
				stopped = true
			}
		case now := <-scalingTicker.C:
			elapsedUs := now.Sub(start).Microseconds()
			bytes, _, active, _, _ := aggregate.snapshot()
			progress, err := transferProgress(elapsedUs, bytes, duration.Microseconds(), (time.Duration(settings.MinDurationSeconds) * time.Second).Microseconds(), settings.MaxBytesPerConnection, active)
			if err != nil {
				runErr = err
				stopped = true
				break
			}
			if progress <= 0.5 && idleLatencyMs > 0 {
				rate := estimateThroughput(aggregate.samples, bytes, elapsedUs, progress, true)
				target := targetConnections(settings.Scaling, rate, int64(idleLatencyMs*1000), active)
				for i := active; i < target; i++ {
					addWorker()
				}
			}
		case now := <-progressTicker.C:
			elapsedUs := now.Sub(start).Microseconds()
			bytes, _, active, _, _ := aggregate.snapshot()
			progress, err := transferProgress(elapsedUs, bytes, duration.Microseconds(), (time.Duration(settings.MinDurationSeconds) * time.Second).Microseconds(), settings.MaxBytesPerConnection, active)
			if err != nil {
				runErr = err
				stopped = true
				break
			}
			rate := estimateThroughput(aggregate.samples, bytes, elapsedUs, progress, true)
			if err := r.emitTransfer(direction, bytes, rate, elapsedUs, progress, active, &aggregate.loaded); err != nil {
				runErr = err
				stopped = true
			}
		}
	}
	cancel()
	workerWG.Wait()
	// A final worker publishes its error before workerDone. If select observed
	// the completion first, retain that error instead of returning partial data.
drainWorkerErrors:
	for {
		select {
		case err := <-errCh:
			if runErr == nil {
				runErr = err
			}
		default:
			break drainWorkerErrors
		}
	}
	loadedWG.Wait()
	if parent.Err() != nil {
		return transferResult{}, parent.Err()
	}
	if runErr != nil {
		return transferResult{}, runErr
	}
	elapsedUs := time.Since(start).Microseconds()
	if elapsedUs <= 0 {
		elapsedUs = 1
	}
	bytes, reserved, _, _, connections := aggregate.snapshot()
	if bytes == 0 {
		return transferResult{}, errors.New("all native transfer workers exited without measured data")
	}
	if allWorkersExited && !aggregate.isPlanComplete() && !r.bytePlanComplete(direction, reserved, requestSize) {
		// UPLOAD_STATS is secondary: retain measured client bytes and
		// finish immediately rather than idling until the stage timer.
		r.diagnostic("all transfer workers exited before the byte cap; using partial client measurement")
	}
	rate := estimateThroughput(aggregate.samples, bytes, elapsedUs, 1, true)
	result := transferResult{Bandwidth: rate, Bytes: bytes, Elapsed: elapsedUs / 1000, Connections: connections}
	if direction == "upload" {
		result.Method = "client"
		if aggregate.server != nil && aggregate.server.Bytes > 0 && aggregate.server.Elapsed > 0 && !settings.ClientPrimary {
			result = *aggregate.server
			result.Connections = connections
			result.Method = "server"
		}
	}
	if stats := aggregate.loaded.finalStats(); stats.Count > 0 {
		result.Latency = &stats
	}
	finalElapsedUs := elapsedUs
	if result.Method == "server" {
		finalElapsedUs = result.Elapsed * 1000
	}
	if err := r.emitTransfer(direction, result.Bytes, result.Bandwidth, finalElapsedUs, 1, connections, &aggregate.loaded); err != nil {
		return transferResult{}, err
	}
	return result, nil
}

func (r *runner) bytePlanComplete(direction string, reserved, requestSize int64) bool {
	minRemainder := int64(4096)
	if requestSize > 0 && requestSize < minRemainder {
		minRemainder = requestSize
	}
	stageCap := r.options.maxDownloadBytes
	if direction == "upload" {
		stageCap = r.options.maxUploadBytes
	}
	if stageCap > 0 && stageCap-reserved < minRemainder {
		return true
	}
	r.plannedMu.Lock()
	defer r.plannedMu.Unlock()
	return r.options.maxTotalBytes > 0 && r.options.maxTotalBytes-r.plannedAll < minRemainder
}

func (r *runner) transferWorker(ctx context.Context, direction string, settings stageSettings, aggregate *transferAggregate) error {
	conn, err := r.dialConn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if conn != nil {
			_ = conn.Close()
		}
	}()
	if _, err := conn.handshake(ctx, ""); err != nil {
		return err
	}
	caps, err := conn.capabilities(ctx)
	if err != nil {
		return err
	}
	recordUploadSamples := func(samples []serverUploadSample) {
		for _, sample := range samples {
			rate, rateErr := serverUploadRate(sample)
			if rateErr != nil {
				r.diagnostic("ignoring invalid server upload sample: %v", rateErr)
				continue
			}
			if sample.Bytes > 0 {
				elapsedMs := sample.ElapsedUs / 1000
				aggregate.mu.Lock()
				if aggregate.server == nil ||
					sample.Bytes > aggregate.server.Bytes ||
					(sample.Bytes == aggregate.server.Bytes && elapsedMs >= aggregate.server.Elapsed) {
					aggregate.server = &transferResult{
						Bandwidth: rate,
						Bytes:     sample.Bytes,
						Elapsed:   elapsedMs,
					}
				}
				aggregate.mu.Unlock()
			}
		}
	}
	var uploadStatsSeq int64
	for {
		if ctx.Err() != nil {
			return nil
		}
		requestSize := transferRequestSize(direction, settings)
		size, err := r.reserve(aggregate, direction, requestSize)
		if err != nil {
			return err
		}
		if direction == "download" {
			if _, err := conn.download(ctx, size, aggregate.addBytes); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			continue
		}
		account, err := conn.upload(ctx, size, settings.DurationSeconds, 60, aggregate.addBytes)
		// Count the command exactly once, including partial/error returns. The
		// upload callback has already added measured post-warm-up body bytes.
		aggregate.addBytes(account.CommandWireBytes)
		if err == nil && account.MeasuredBodyBytes == 0 {
			// When the server completes a whole upload before the 300 ms warm-up,
			// no body callback has been emitted. A completed client-measured upload
			// still transferred those bytes, so retain them as the fallback rather
			// than reporting only the small encrypted command frame.
			aggregate.addBytes(account.WarmupBodyBytes)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if settings.ServerUploadEnabled && caps["UPLOAD_STATS"] {
			samples, latest, statsErr := conn.uploadStats(ctx, settings.DurationSeconds, 60, uploadStatsSeq)
			recordUploadSamples(samples)
			uploadStatsSeq = latest
			if statsErr != nil && isEligibleUploadStatsRetry(ctx, statsErr, len(samples) > 0) {
				retryConn, retryCaps, retryErr := r.dialStatsConnection(ctx)
				if retryErr == nil && retryCaps["UPLOAD_STATS"] {
					var retrySamples []serverUploadSample
					var retryLatest int64
					retrySamples, retryLatest, retryErr = retryConn.uploadStats(ctx, settings.DurationSeconds, 60, uploadStatsSeq)
					recordUploadSamples(retrySamples)
					uploadStatsSeq = retryLatest
					if retryErr == nil {
						_ = conn.Close()
						conn = retryConn
						caps = retryCaps
						statsErr = nil
					} else {
						_ = retryConn.Close()
						statsErr = retryErr
					}
				} else {
					if retryConn != nil {
						_ = retryConn.Close()
					}
					if retryErr != nil {
						statsErr = retryErr
					}
				}
			}
			if statsErr != nil {
				r.diagnostic("UPLOAD_STATS unavailable; using client measurement: %v", statsErr)
				if conn.state == stateReady {
					continue
				}
				// The connection is closed after a malformed/timed-out response.
				// Let the coordinator handle the zero-worker transition now.
				return nil
			}
			if conn.state != stateReady {
				return nil
			}
		}
	}
}

func (r *runner) dialStatsConnection(ctx context.Context) (*nativeConn, map[string]bool, error) {
	conn, err := r.dialConn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.handshake(ctx, ""); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	caps, err := conn.capabilities(ctx)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, caps, nil
}

func (r *runner) loadedTCPWorker(ctx context.Context, settings stageSettings, stageStart time.Time, aggregate *loadedAggregator) error {
	conn, err := r.dialConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.handshake(ctx, ""); err != nil {
		return err
	}
	minBurst := min(r.config.Engine.Loaded.MinBurst, maxLoadedBurst)
	maxBurst := min(r.config.Engine.Loaded.MaxBurst, maxLoadedBurst)
	var id int64
	for ctx.Err() == nil {
		burst := randomInclusive(minBurst, maxBurst)
		for i := 0; i < burst; i++ {
			id++
			sendTime := float64(time.Since(stageStart).Microseconds()) / 1000
			rtt, err := conn.ping(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			if !aggregate.add(loadedSample{ID: id, SendTimeMs: sendTime, RTTMs: rtt}) {
				return nil
			}
		}
		delay := randomInclusive(r.config.Engine.Loaded.MinDelayMicros, r.config.Engine.Loaded.MaxDelayMicros)
		timer := time.NewTimer(time.Duration(delay) * time.Microsecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}

func randomInclusive(minimum, maximum int) int {
	if maximum <= minimum {
		return minimum
	}
	span := int64(maximum) - int64(minimum) + 1
	var limit *big.Int
	if span > 0 {
		limit = big.NewInt(span)
	} else {
		limit = new(big.Int).Sub(big.NewInt(int64(maximum)), big.NewInt(int64(minimum)))
		limit.Add(limit, big.NewInt(1))
	}
	value, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return minimum
	}
	return int(new(big.Int).Add(big.NewInt(int64(minimum)), value).Int64())
}

func (r *runner) emitTransfer(direction string, bytes, bandwidth, elapsedUs int64, progress float64, workers int, loaded *loadedAggregator) error {
	var latency *loadedProgress
	var latencyMS, jitterMS *float64
	if stats := loaded.currentStats(); stats.Count > 0 {
		latency = &loadedProgress{IQM: stats.IQM}
		latencyMS = &latency.IQM
		jitterMS = instrumentationJitter(stats.Jitter, stats.Count)
	}
	model := transferProgressModel{Bandwidth: bandwidth, Bytes: bytes, Elapsed: elapsedUs / 1000, Latency: latency, Progress: progress}
	r.instrument(direction, output.StatusRunning, func(snapshot *output.Instrumentation) {
		setTransferInstrumentation(snapshot, direction, bytes, bandwidth, progress, workers, latencyMS, jitterMS)
	})
	if err := r.event(direction, direction, model); err != nil {
		return err
	}
	return r.progress("%s %.1f%% — %d bytes, %d B/s", strings.ToUpper(direction[:1])+direction[1:], progress*100, bytes, bandwidth)
}
