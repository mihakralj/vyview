package fastly

import (
	"context"
	"errors"
	"fmt"
	"time"

	shared "github.com/mihakralj/vyview/internal/speedtest/output"
)

type runState struct {
	result      *Result
	cfg         Config
	csvSchema   string
	transfers   []TransferSample
	pingSamples []LatencySample
	runErr      error
}

type runner struct {
	cfg             Config
	client          *protocolClient
	events          *eventOutput
	version         string
	state           *runState
	instrumentation *runInstrumentation
}

func copySizePlans(plans []SizePlan) []SizePlan {
	copied := make([]SizePlan, len(plans))
	copy(copied, plans)
	return copied
}

func newResult(cfg Config, version string, started time.Time) *Result {
	directions := make([]string, 0, 2)
	if len(cfg.Download) > 0 {
		directions = append(directions, "download")
	}
	if len(cfg.Upload) > 0 {
		directions = append(directions, "upload")
	}
	downloadPlanned := plannedBytes(cfg.Download)
	uploadPlanned := plannedBytes(cfg.Upload)
	redactions := []string{}
	metadataMode := "included"
	if !cfg.IncludeClientMetadata {
		metadataMode = "redacted"
		redactions = []string{"ip", "asn", "org", "city", "country", "coordinates", "store"}
	}
	return &Result{
		SchemaVersion: schemaVersion, Profile: Profile, Provider: providerName,
		NetspeedVersion: version, UpstreamRelease: UpstreamRelease, UpstreamCommit: UpstreamCommit,
		Status: "running", StartedAt: started.UTC(),
		Config: ResultConfig{
			BaseURL: cfg.BaseURL, Directions: directions, Iterations: cfg.Iterations,
			LatencySamples: cfg.LatencySamples, MaxPayloadSize: cfg.MaxPayloadSize,
			TimeBudgetSecs: activeTimeBudget.Seconds(), TimeoutSecs: cfg.Timeout.Seconds(),
			MaxDurationSecs: cfg.MaxDuration.Seconds(), MaxTotalBytes: cfg.MaxTotalBytes,
			MaxFailures: cfg.MaxFailures,
			Download:    copySizePlans(cfg.Download), Upload: copySizePlans(cfg.Upload),
			HTTPVersion: cfg.HTTPVersion, IPVersion: cfg.IPVersion, SourceIPSet: cfg.SourceIP != "",
			Interface:             cfg.Interface,
			IncludeClientMetadata: cfg.IncludeClientMetadata,
		},
		Stop: Stop{Reason: "running"},
		Counters: Counters{
			PlannedBytes: ByteCounters{Download: downloadPlanned, Upload: uploadPlanned, Combined: downloadPlanned + uploadPlanned},
			Transfers:    TransferCounters{Planned: plannedTransfers(cfg.Download) + plannedTransfers(cfg.Upload)},
		},
		Privacy:    Privacy{ClientMetadata: metadataMode, Redactions: redactions},
		PacketLoss: nil, PacketLossStatus: "unsupported",
	}
}

func newRunner(cfg Config, client *protocolClient, events *eventOutput, version, csvSchema string, started time.Time) *runner {
	return &runner{
		cfg: cfg, client: client, events: events, version: version,
		state:           &runState{result: newResult(cfg, version, started), cfg: cfg, csvSchema: csvSchema},
		instrumentation: newRunInstrumentation(cfg, nil),
	}
}

func (r *runner) run(ctx context.Context) *runState {
	runStarted := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, r.cfg.MaxDuration)
	r.events.onError = func(error) {
		cancel()
	}
	defer cancel()
	defer func() {
		r.state.finalize(ctx, runStarted)
		r.instrumentation.finishResult(r.state.result)
	}()

	r.instrumentation.setPhase(shared.PhaseMetadata)
	if r.events.event("run.start", "", map[string]any{
		"schema_version": schemaVersion, "profile": Profile, "provider": providerName,
		"config": r.state.result.Config, "planned_bytes": r.state.result.Counters.PlannedBytes,
	}) != nil {
		r.stopForOutputError(ctx, "metadata", "meta", "", 0, 0)
		return r.state
	}
	_ = r.events.diagnostic("HowFastly-compatible independent measurement; planned payload: %s (%d bytes).", decimalMB(r.state.result.Counters.PlannedBytes.Combined), r.state.result.Counters.PlannedBytes.Combined)
	if r.events.Error() != nil {
		r.stopForOutputError(ctx, "metadata", "meta", "", 0, 0)
		return r.state
	}

	meta, err := r.client.meta(runCtx)
	if err := r.events.Error(); err != nil {
		r.stopForOutputError(ctx, "metadata", "meta", "", 0, 0)
		return r.state
	}
	r.instrumentation.request()
	if err != nil {
		_ = r.events.event("meta.error", "metadata", map[string]any{"error": sanitizedError(err, "metadata", "meta")})
		r.stopForError(ctx, runCtx, err, "metadata", "meta", "", 0, 0)
		return r.state
	}
	if !r.cfg.IncludeClientMetadata {
		meta = meta.redacted()
	}
	r.state.result.Meta = &meta
	_ = r.events.event("meta", "metadata", meta)
	_ = r.events.diagnostic("Serving POP: %s (%s); protocol: %s.", sanitizeTerminal(meta.POP.Code), sanitizeTerminal(meta.POP.Name), sanitizeTerminal(meta.Protocol))
	if meta.Cargo != UpstreamRelease {
		_ = r.events.diagnostic("Warning: metadata cargo version %q differs from pinned release %q.", sanitizeTerminal(meta.Cargo), UpstreamRelease)
	}
	if r.events.Error() != nil {
		r.stopForOutputError(ctx, "metadata", "meta", "", 0, 0)
		return r.state
	}

	latencyValues := make([]float64, 0, r.cfg.LatencySamples)
	r.instrumentation.setPhase(shared.PhaseLatency)
	_ = r.events.event("latency.start", "latency", map[string]any{"attempts": r.cfg.LatencySamples})
	for index := 0; index < r.cfg.LatencySamples; index++ {
		if r.contextStopped(ctx, runCtx, nil, "latency", "", 0, 0) {
			break
		}
		elapsed, appMS, value, pingErr := r.client.ping(runCtx)
		sample := LatencySample{Kind: "unloaded", Index: index + 1, ElapsedMS: durationMS(elapsed), AppMS: appMS}
		r.state.result.Counters.Pings.UnloadedSent++
		if pingErr != nil {
			sample.Error = sanitizedError(pingErr, "latency", "ping")
			r.state.result.Counters.Pings.UnloadedFailed++
		} else {
			sample.LatencyMS = floatPointer(value)
			latencyValues = append(latencyValues, value)
			r.state.result.Counters.Pings.UnloadedSucceeded++
		}
		r.state.pingSamples = append(r.state.pingSamples, sample)
		r.instrumentation.ping(sample, true)
		_ = r.events.event("latency.sample", "latency", sample)
		if r.events.Error() != nil {
			r.contextStopped(ctx, runCtx, nil, "latency", "", 0, 0)
			break
		}
		if status := refusalStatus(pingErr); status != nil {
			r.setRefusal(status, "latency", "", 0, 0)
			break
		}
		if pingErr != nil && r.contextStopped(ctx, runCtx, pingErr, "latency", "", 0, 0) {
			break
		}
	}
	r.state.result.Latency = latencySummary(latencyValues)
	_ = r.events.event("latency.end", "latency", r.state.result.Latency)
	if r.contextStopped(ctx, runCtx, nil, "latency", "", 0, 0) {
		return r.state
	}
	if r.state.result.Stop.Reason == "running" && r.state.result.Latency == nil {
		r.setFailure("no_samples", false, "latency", "", 0, 0, &ResultError{Phase: "latency", Operation: "ping", Kind: "no_samples", Message: "no valid unloaded latency samples"})
	}

	for _, direction := range []string{"download", "upload"} {
		if r.state.result.Stop.Reason != "running" {
			break
		}
		plan := r.cfg.Download
		if direction == "upload" {
			plan = r.cfg.Upload
		}
		if len(plan) == 0 {
			continue
		}
		succeeded := r.runDirection(ctx, runCtx, direction, plan)
		if succeeded == 0 && r.state.result.Stop.Reason == "running" {
			r.setFailure("no_samples", false, "transfer", direction, 0, 0, &ResultError{Phase: "transfer", Operation: direction, Kind: "no_samples", Message: "no valid " + direction + " samples"})
		}
	}

	if r.state.result.Stop.Reason == "running" || runCtx.Err() != nil && r.events.Error() != nil {
		r.contextStopped(ctx, runCtx, nil, "run", "", 0, 0)
	}
	return r.state
}

func (s *runState) finalize(parent context.Context, started time.Time) {
	finished := time.Now()
	s.result.FinishedAt = finished.UTC()
	s.result.DurationMS = durationMS(finished.Sub(started))
	if parent.Err() != nil {
		s.result.Canceled = true
	}
	if s.result.Stop.Reason == "running" {
		if s.result.Canceled {
			s.result.Stop = Stop{Reason: "canceled", HardeningTriggered: true, Phase: nil, ElapsedMS: s.result.DurationMS}
			s.result.Status = "canceled"
			if s.runErr == nil {
				s.runErr = parent.Err()
			}
			return
		}
		s.result.Stop = Stop{Reason: "completed", HardeningTriggered: false, Phase: nil, ElapsedMS: s.result.DurationMS}
		s.result.Status = "completed"
		return
	}
	s.result.Stop.ElapsedMS = s.result.DurationMS
	if s.result.Canceled || s.result.Stop.Reason == "canceled" {
		s.result.Status = "canceled"
	} else {
		s.result.Status = "failed"
	}
}

func (r *runner) runDirection(parent, runCtx context.Context, direction string, plan []SizePlan) int {
	phase := shared.PhaseDownload
	if direction == "upload" {
		phase = shared.PhaseUpload
	}
	r.instrumentation.setPhase(phase)
	summary := &DirectionSummary{Sizes: make([]SizeSummary, 0, len(plan))}
	allRates := []float64{}
	active := time.Duration(0)
	succeeded := 0

	_ = r.events.event("direction.start", direction, map[string]any{"direction": direction, "plan": plan})
	directionCtx, stopLoaded := context.WithCancel(runCtx)
	refused := make(chan *httpStatusError, 1)
	loadedChannel := make(chan loadedPingResult, 1)
	go func() {
		loadedChannel <- r.loadedPingLoopWithRefusal(directionCtx, direction, func(status *httpStatusError) {
			select {
			case refused <- status:
			default:
			}
			stopLoaded()
		})
	}()

	for _, class := range plan {
		size := SizeSummary{Bytes: class.Bytes}
		classRates := []float64{}
		_ = r.events.event("size.start", direction, map[string]any{"direction": direction, "bytes": class.Bytes, "iterations": class.Iterations})
		for iteration := 0; iteration < class.Iterations; iteration++ {
			if r.consumeRefusal(refused, "transfer", direction, class.Bytes, active) {
				size.Skipped = true
				break
			}
			if r.state.result.Stop.Reason != "running" {
				size.Skipped = true
				break
			}
			if activeBudgetExceeded(active) {
				size.Skipped = true
				break
			}
			if r.contextStopped(parent, runCtx, nil, "transfer", direction, class.Bytes, active) {
				size.Skipped = true
				break
			}
			if !r.reserve(direction, class.Bytes, active) {
				size.Skipped = true
				break
			}

			var sample TransferSample
			if direction == "download" {
				sample = r.client.download(directionCtx, class.Bytes)
			} else {
				sample = r.client.upload(directionCtx, class.Bytes)
			}
			sample.Direction = direction
			sample.Index = iteration + 1
			r.addActual(direction, sample.ActualBytes)
			if sample.Status == "succeeded" {
				succeeded++
				r.state.result.Counters.Transfers.Succeeded++
				active += correctedDuration(time.Duration(sample.ElapsedMS*float64(time.Millisecond)), sample.AppMS)
				classRates = append(classRates, *sample.Mbps)
				allRates = append(allRates, *sample.Mbps)
				size.Samples++
			} else {
				r.state.result.Counters.Transfers.Failed++
				if sample.Error == nil {
					sample.Error = &ResultError{Phase: "transfer", Operation: direction, Kind: "transfer", Message: direction + " failed"}
				}
			}
			r.instrumentation.transfer(sample)
			r.state.transfers = append(r.state.transfers, sample)
			_ = r.events.event("transfer.sample", direction, sample)
			_ = r.events.progress("%s %d bytes attempt %d: %s", direction, class.Bytes, iteration+1, sample.Status)
			if r.events.Error() != nil {
				stopLoaded()
				r.contextStopped(parent, runCtx, nil, "transfer", direction, class.Bytes, active)
				size.Skipped = true
				break
			}

			if status := refusalStatus(sample.cause); status != nil {
				stopLoaded()
				r.setRefusal(status, "transfer", direction, class.Bytes, active)
				size.Skipped = true
				break
			}
			if r.consumeRefusal(refused, "transfer", direction, class.Bytes, active) {
				size.Skipped = true
				break
			}
			if sample.Status != "succeeded" {
				if r.contextStopped(parent, runCtx, sampleContextError(sample), "transfer", direction, class.Bytes, active) {
					size.Skipped = true
					break
				}
				if failureBudgetExceeded(r.cfg.MaxFailures, r.state.result.Counters.Transfers.Failed) {
					r.setFailure("failure_budget", true, "transfer", direction, class.Bytes, active, sample.Error)
					size.Skipped = true
					break
				}
			}
		}
		if r.state.result.Stop.Reason != "running" {
			size.Skipped = true
		}
		size.Median = percentile(classRates, 50)
		summary.Sizes = append(summary.Sizes, size)
		_ = r.events.event("size.end", direction, size)
	}

	stopLoaded()
	loaded := <-loadedChannel
	r.consumeRefusal(refused, "loaded_latency", direction, 0, active)
	r.state.pingSamples = append(r.state.pingSamples, loaded.samples...)
	r.state.result.Counters.Pings.LoadedSent += loaded.sent
	r.state.result.Counters.Pings.LoadedSucceeded += len(loaded.values)
	r.state.result.Counters.Pings.LoadedFailed += loaded.sent - len(loaded.values)
	summary.P90 = percentile(allRates, 90)
	summary.ActiveMS = durationMS(active)
	summary.Loaded = latencySummary(loaded.values)
	if direction == "download" {
		r.state.result.Download = summary
	} else {
		r.state.result.Upload = summary
	}
	_ = r.events.event("direction.end", direction, summary)
	return succeeded
}

type loadedPingResult struct {
	values  []float64
	samples []LatencySample
	sent    int
}

func (r *runner) loadedPingLoopWithRefusal(ctx context.Context, direction string, onRefusal func(*httpStatusError)) loadedPingResult {
	result := loadedPingResult{values: []float64{}}
	for index := 1; ; index++ {
		if ctx.Err() != nil {
			return result
		}
		elapsed, appMS, value, err := r.client.ping(ctx)
		result.sent++
		sample := LatencySample{Kind: "loaded", Direction: direction, Index: index, ElapsedMS: durationMS(elapsed), AppMS: appMS}
		if err == nil {
			sample.LatencyMS = floatPointer(value)
			result.values = append(result.values, value)
		} else {
			sample.Error = sanitizedError(err, "loaded_latency", "ping")
		}
		result.samples = append(result.samples, sample)
		r.instrumentation.ping(sample, false)
		_ = r.events.event("loaded_ping.sample", direction, sample)
		if r.events.Error() != nil {
			return result
		}
		if status := refusalStatus(err); status != nil {
			if onRefusal != nil {
				onRefusal(status)
			}
			return result
		}

		timer := time.NewTimer(400 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return result
		case <-timer.C:
		}
	}
}

func sampleContextError(sample TransferSample) error {
	if sample.Error == nil {
		return nil
	}
	switch sample.Error.Kind {
	case "canceled":
		return context.Canceled
	case "request_timeout", "max_duration", "timeout":
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (r *runner) reserve(direction string, bytes uint64, active time.Duration) bool {
	attempted := &r.state.result.Counters.AttemptedBytes
	if bytes > r.cfg.MaxTotalBytes || attempted.Combined > r.cfg.MaxTotalBytes-bytes {
		r.setFailure("byte_budget", true, "transfer", direction, bytes, active, &ResultError{Phase: "transfer", Operation: direction, Kind: "byte_budget", Message: "attempted-byte budget exhausted"})
		return false
	}
	attempted.Combined += bytes
	if direction == "download" {
		attempted.Download += bytes
	} else {
		attempted.Upload += bytes
	}
	return true
}

func (r *runner) addActual(direction string, bytes uint64) {
	actual := &r.state.result.Counters.ActualBytes
	actual.Combined += bytes
	if direction == "download" {
		actual.Download += bytes
	} else {
		actual.Upload += bytes
	}
}

func (r *runner) consumeRefusal(refused <-chan *httpStatusError, phase, direction string, bytes uint64, active time.Duration) bool {
	select {
	case status := <-refused:
		r.setRefusal(status, phase, direction, bytes, active)
		return true
	default:
		return false
	}
}

func (r *runner) setRefusal(status *httpStatusError, phase, direction string, bytes uint64, active time.Duration) {
	resultErr := sanitizedError(status, phase, operation(phase, direction))
	r.setFailure("refused", true, phase, direction, bytes, active, resultErr)
	r.state.runErr = status
}

func (r *runner) recordCanceled(cause error, phase, direction string, bytes uint64, active time.Duration) {
	if cause == nil {
		cause = context.Canceled
	}
	r.recordFailure("canceled", true, phase, direction, bytes, active, &ResultError{Phase: phase, Operation: operation(phase, direction), Kind: "canceled", Message: "measurement canceled"})
	r.state.result.Canceled = true
	r.state.runErr = cause
}

func (r *runner) contextStopped(parent, runCtx context.Context, err error, phase, direction string, bytes uint64, active time.Duration) bool {
	if parent.Err() != nil {
		r.recordCanceled(parent.Err(), phase, direction, bytes, active)
		return true
	}
	if r.events.Error() != nil {
		r.stopForOutputError(parent, phase, operation(phase, direction), direction, bytes, active)
		return true
	}
	if errors.Is(err, context.Canceled) {
		r.recordCanceled(context.Canceled, phase, direction, bytes, active)
		return true
	}
	if runCtx.Err() == context.DeadlineExceeded {
		r.recordFailure("max_duration", true, phase, direction, bytes, active, &ResultError{Phase: phase, Operation: operation(phase, direction), Kind: "max_duration", Message: "whole-run duration limit reached"})
		r.state.runErr = context.DeadlineExceeded
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		r.setFailure("request_timeout", true, phase, direction, bytes, active, &ResultError{Phase: phase, Operation: operation(phase, direction), Kind: "request_timeout", Message: "per-request timeout reached"})
		r.state.runErr = context.DeadlineExceeded
		return true
	}
	return false
}

func (r *runner) stopForError(parent, runCtx context.Context, err error, phase, operationName, direction string, bytes uint64, active time.Duration) {
	if r.contextStopped(parent, runCtx, err, phase, direction, bytes, active) {
		return
	}
	reason := "failed"
	if phase == "metadata" {
		reason = "metadata"
	}
	if status := refusalStatus(err); status != nil {
		r.setRefusal(status, phase, direction, bytes, active)
		return
	}
	r.setFailure(reason, false, phase, direction, bytes, active, sanitizedError(err, phase, operationName))
}

func (r *runner) setFailure(reason string, hardening bool, phase, direction string, bytes uint64, active time.Duration, resultErr *ResultError) {
	if r.state.result.Stop.Reason != "running" {
		return
	}
	r.recordFailure(reason, hardening, phase, direction, bytes, active, resultErr)
}

func (r *runner) recordFailure(reason string, hardening bool, phase, direction string, bytes uint64, active time.Duration, resultErr *ResultError) {
	phaseCopy := phase
	r.state.result.Stop = Stop{
		Reason: reason, HardeningTriggered: hardening, Phase: &phaseCopy,
		Direction: direction, Bytes: bytes, ActiveMS: durationMS(active),
	}
	r.state.result.Error = resultErr
	if resultErr != nil {
		r.state.runErr = errors.New(resultErr.Message)
	}
	r.instrumentation.stop(reason)
}

func (r *runner) stopForOutputError(parent context.Context, phase, operationName, direction string, bytes uint64, active time.Duration) {
	if parent.Err() != nil {
		r.recordCanceled(parent.Err(), phase, direction, bytes, active)
		return
	}
	r.setFailure("output", true, phase, direction, bytes, active, &ResultError{Phase: phase, Operation: operationName, Kind: "output", Message: "output failed"})
	r.state.runErr = r.events.Error()
}

func sanitizedError(err error, phase, operationName string) *ResultError {
	result := &ResultError{Phase: phase, Operation: operationName, Kind: "request", Message: operationName + " request failed"}
	if err == nil {
		return result
	}
	var status *httpStatusError
	switch {
	case errors.Is(err, context.Canceled):
		result.Kind, result.Message = "canceled", "request canceled"
	case errors.Is(err, context.DeadlineExceeded):
		result.Kind, result.Message = "timeout", "request timed out"
	case errors.As(err, &status):
		result.Kind, result.Message = "http_status", status.Error()
		if refusalStatus(status) != nil {
			result.Kind = "refused"
		}
	default:
		if phase == "metadata" {
			result.Kind, result.Message = "metadata", "invalid metadata response"
		} else {
			result.Kind, result.Message = "network", "request failed"
		}
	}
	return result
}

func operation(phase, direction string) string {
	if phase == "transfer" {
		return direction
	}
	if phase == "loaded_latency" || phase == "latency" {
		return "ping"
	}
	return phase
}

func decimalMB(bytes uint64) string {
	return fmt.Sprintf("%.1f MB", float64(bytes)/1_000_000)
}
