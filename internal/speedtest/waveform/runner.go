package waveform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	shared "github.com/mihakralj/vyview/internal/speedtest/output"
)

type runner struct {
	config    config
	client    *http.Client
	prober    latencyProber
	selector  *selector
	engine    *transferEngine
	budget    *byteBudget
	sink      *eventSink
	errors    *errorLog
	dashboard *dashboardInstrumentation

	transferMu       sync.Mutex
	configuredSource latencySource
	currentDownlink  *PhaseResult
	currentUplink    *PhaseResult

	// onLatencyIssue supports deterministic tests of steady-host issue order;
	// it is nil during measurements.
	onLatencyIssue func(latencySource, int)
}

func newRunner(c config, sink *eventSink) (*runner, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	client, err := c.httpClient()
	if err != nil {
		return nil, err
	}
	budget := newByteBudget(c.maxTotalBytes)
	engine := &transferEngine{client: client, endpoints: c.endpoints, budget: budget, requestTimeout: c.requestTimeout}
	prober := &httpProber{client: client, endpoints: c.endpoints, requestTimeout: c.requestTimeout}
	r := &runner{config: c, client: client, prober: prober, budget: budget, engine: engine, sink: sink}
	r.selector = &selector{prober: prober}
	r.errors = newErrorLog(sink)
	return r, nil
}

func newPhase(name string) *PhaseResult {
	now := time.Now()
	return &PhaseResult{
		monotonicStart: now, Name: name, Status: "partial", StopReason: "no_progress", StartedAt: now.UTC(),
		LatencyPairs: make([]LatencyPair, 0), LatencyRequests: make([]LatencyRecord, 0), Transfers: make([]TransferRecord, 0),
	}
}

func (r *runner) finishPhase(phase *PhaseResult, start time.Time) {
	sanitizeAdaptiveDiagnostics(phase.Adaptive)
	if phase.EndedAt.IsZero() {
		phase.EndedAt = time.Now().UTC()
	}
	if !phase.monotonicStart.IsZero() {
		start = phase.monotonicStart
	}
	phase.ElapsedMS = float64(time.Since(start)) / float64(time.Millisecond)
	activeWorkers := phase.Stop.ActiveWorkers
	inFlightRequests := phase.Stop.InFlightRequests
	phase.Stop = StopSnapshot{
		At: time.Now().UTC(), ElapsedMS: phase.ElapsedMS, ActiveWorkers: activeWorkers,
		InFlightRequests: inFlightRequests, ActualPayloadBytes: r.budget.total.Load(),
		RequestedReserved: r.budget.reserved.Load(),
	}
}

func (r *runner) doTransfer(ctx context.Context, phase *PhaseResult, d direction, stream int, block float64, operation string) (TransferRecord, error) {
	record, err := r.engine.Transfer(ctx, d, stream, block, phase.Name, operation)
	if err == nil && (record.Status < 200 || record.Status >= 300) {
		err = transferStatusError(record.Status)
		record.Error = classifyError(err)
	}
	r.dashboard.observeTransfer(record)
	r.transferMu.Lock()
	phase.Transfers = append(phase.Transfers, record)
	r.transferMu.Unlock()
	streamCopy := stream
	if errors.Is(err, errMaxTotalBytes) || errors.Is(context.Cause(ctx), errMaxTotalBytes) {
		// Reaching the actual-payload safety cap is represented by the phase
		// stop reason, not as a transport failure.
	} else if err != nil {
		r.errors.Add(ErrorRecord{Phase: phase.Name, Operation: operation, Stream: &streamCopy, Host: record.Host, Class: classifyError(err), Message: "transfer failed: " + err.Error()})
	}
	return record, err
}

func (r *runner) estimateDirection(ctx context.Context, phase *PhaseResult, d direction) (*AdaptiveDiagnostics, error) {
	estCtx, cancelEst := context.WithCancelCause(ctx)
	stopWatchExited := make(chan struct{})
	go func() {
		defer close(stopWatchExited)
		select {
		case <-r.budget.stop:
			cancelEst(errMaxTotalBytes)
		case <-estCtx.Done():
		}
	}()
	defer func() {
		cancelEst(nil)
		<-stopWatchExited
	}()

	baseline := func(ctx context.Context) (float64, []float64, error) {
		records := make([]TransferRecord, 4)
		errs := make([]error, 4)
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				records[i], errs[i] = r.doTransfer(ctx, phase, d, 0, 0, "baseline")
			}()
		}
		wg.Wait()
		values := make([]float64, 4)
		for i := range records {
			if errs[i] != nil {
				return 0, nil, errs[i]
			}
			values[i] = records[i].DurationMS
		}
		return mean(values), values, nil
	}
	probe := func(ctx context.Context, streams int, n int64) (float64, error) {
		start := time.Now()
		errs := make([]error, streams)
		var wg sync.WaitGroup
		for stream := 0; stream < streams; stream++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[stream] = r.doTransfer(ctx, phase, d, stream, float64(n), "estimation")
			}()
		}
		wg.Wait()
		wall := durationMilliseconds(start)
		for _, err := range errs {
			if err != nil {
				return wall, err
			}
		}
		return wall, nil
	}
	diagnostics, err := runEstimation(estCtx, r.config.timings.initialUpdate, baseline, probe)
	if err != nil && errors.Is(context.Cause(estCtx), errMaxTotalBytes) && !errors.Is(err, errMaxTotalBytes) {
		return diagnostics, errMaxTotalBytes
	}
	return diagnostics, err
}

type loadedCollector struct {
	mu                  sync.Mutex
	phase               *PhaseResult
	reducer             *ThroughputReducer
	cumulativeRequested int64
	cumulativeActual    int64
	firstOnce           sync.Once
	first               chan struct{}
	activity            chan struct{}
	sink                *eventSink
	errors              *errorLog
	now                 func() time.Time
}

func newLoadedCollector(phase *PhaseResult, filter time.Duration, sink *eventSink, errors *errorLog) *loadedCollector {
	return &loadedCollector{
		phase: phase, reducer: newThroughputReducer(filter), first: make(chan struct{}),
		activity: make(chan struct{}, 128), sink: sink, errors: errors, now: time.Now,
	}
}

func (c *loadedCollector) Add(record TransferRecord) {
	c.mu.Lock()
	now := c.now()
	completion := now.UTC()
	c.cumulativeRequested += record.RequestedBytes
	if record.Direction == download {
		c.cumulativeActual += record.ActualDownloadBytes
	} else {
		c.cumulativeActual += record.ActualUploadBytes
	}
	c.phase.RequestedBytePairs = append(c.phase.RequestedBytePairs, BytePair{completion.UnixMilli(), c.cumulativeRequested})
	c.phase.ActualBytePairs = append(c.phase.ActualBytePairs, BytePair{completion.UnixMilli(), c.cumulativeActual})
	emission, err := c.reducer.AddAt(completion, now, c.cumulativeRequested)
	var emissionRecord ThroughputEmission
	if err == nil {
		c.phase.EmittedBitsPerSecond = c.reducer.Emitted()
		c.phase.LastEmittedBitsPerSecond = c.reducer.Last()
		if emission != nil {
			emissionRecord = ThroughputEmission{
				CompletionEpochMS: completion.UnixMilli(), CumulativeRequestedBytes: c.cumulativeRequested,
				CumulativeActualBytes: c.cumulativeActual, BitsPerSecond: *emission,
			}
			c.phase.ThroughputEmissions = append(c.phase.ThroughputEmissions, emissionRecord)
		}
	}
	c.mu.Unlock()
	if err != nil {
		c.errors.Add(ErrorRecord{Phase: c.phase.Name, Operation: "throughput", Class: "invalid_samples", Message: "throughput sample not emitted", Severity: "warning"})
		return
	}
	select {
	case c.activity <- struct{}{}:
	default:
	}
	if emission != nil {
		_ = c.sink.Event("throughput", c.phase.Name, emissionRecord)
		c.firstOnce.Do(func() { close(c.first) })
	}
}

func (r *runner) runLoadedPhase(ctx context.Context, d direction) *PhaseResult {
	phase := newPhase(d.phaseName())
	r.dashboard.begin(instrumentationPhase(d), r.config.maxDuration)
	phase.RequestedBytePairs = make([]BytePair, 0)
	phase.ActualBytePairs = make([]BytePair, 0)
	phase.EmittedBitsPerSecond = make([]float64, 0)
	phase.ThroughputEmissions = make([]ThroughputEmission, 0)
	start := time.Now()
	phase.StartedAt = start.UTC()
	_ = r.sink.Event("phase_start", phase.Name, map[string]any{"operation": "adaptive_estimation"})
	_ = r.sink.Progress("%s: adaptive estimation", phase.Name)

	estimation, err := r.estimateDirection(ctx, phase, d)
	if err != nil {
		phase.Adaptive = estimation
		phase.StopReason = classifyError(err)
		switch {
		case errors.Is(err, errMaxTotalBytes) || r.budget.reached():
			phase.StopReason = "max_total_bytes"
		case ctx.Err() != nil:
			phase.StopReason = rootStopReason(ctx.Err())
		case phase.StopReason == "request_failed":
			phase.StopReason = "all_workers_failed"
		}
		phase.EndedAt = time.Now().UTC()
		phase.Valid = false
		r.finishPhase(phase, start)
		_ = r.sink.Event("phase", phase.Name, phase)
		_ = r.sink.Progress("%s: %s (%s)", phase.Name, phase.Status, phase.StopReason)
		r.dashboard.finishPhase(instrumentationPhase(d), phase)
		return phase
	}
	phase.Adaptive = estimation
	state := newAdaptiveState(estimation)
	collector := newLoadedCollector(phase, r.config.timings.throughputFilter, r.sink, r.errors)
	phaseCtx, cancelPhase := context.WithCancelCause(ctx)
	defer cancelPhase(nil)
	workerCtx, cancelWorkers := context.WithCancel(phaseCtx)
	defer cancelWorkers()
	// nosemgrep: trailofbits.go.waitgroup-add-called-inside-goroutine.waitgroup-add-called-inside-goroutine -- Wait() synchronizes on <-startWorkersDone before waiting
	var workers sync.WaitGroup
	var activeWorkers atomic.Int64
	var refusal atomic.Pointer[string] // first rate_limited or http_status that stopped a worker

	_ = r.sink.Event("phase_start", phase.Name, map[string]any{"operation": "active_transfers", "streams": estimation.Streams})
	r.dashboard.active(r.config.timings.loaded)

	worker := func(stream int) {
		defer workers.Done()
		activeWorkers.Add(1)
		defer activeWorkers.Add(-1)
		for {
			if workerCtx.Err() != nil {
				return
			}
			record, err := r.doTransfer(workerCtx, phase, d, stream, state.Block(), "active")
			if err != nil {
				if reason := classifyError(err); reason == "rate_limited" || reason == "http_status" {
					refusal.CompareAndSwap(nil, &reason)
				}
				return // one worker stops; all others remain independent
			}
			collector.Add(record)
			state.RecordResize(record.DurationMS)
			select {
			case <-r.budget.stop:
				return
			default:
			}
		}
	}
	startWorkersDone := make(chan struct{})
	go func() {
		defer close(startWorkersDone)
		for stream := 0; stream < estimation.Streams; stream++ {
			if workerCtx.Err() != nil {
				return
			}
			workers.Add(1)
			go worker(stream)
			if stream+1 < estimation.Streams {
				timer := time.NewTimer(time.Duration(estimation.UpdateMS * float64(time.Millisecond)))
				select {
				case <-timer.C:
				case <-workerCtx.Done():
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					return
				}
			}
		}
	}()
	workersDone := make(chan struct{})
	go func() {
		<-startWorkersDone
		workers.Wait()
		close(workersDone)
	}()
	workersDoneChannel := (<-chan struct{})(workersDone)
	firstChannel := (<-chan struct{})(collector.first)
	noProgress := time.NewTimer(r.config.noProgress)
	defer noProgress.Stop()
	noProgressTimeout := (<-chan time.Time)(noProgress.C)
	var loadedTimer *time.Timer
	var loadedTimeout <-chan time.Time
	var latencyDone chan struct{}
	stopReason := ""

monitor:
	for {
		select {
		case <-collector.activity:
			if firstChannel != nil {
				if !noProgress.Stop() {
					select {
					case <-noProgress.C:
					default:
					}
				}
				noProgress.Reset(r.config.noProgress)
			}
		case <-firstChannel:
			firstChannel = nil
			noProgressTimeout = nil
			measurementStart := time.Now().UTC()
			phase.MeasurementStartedAt = &measurementStart
			loadedTimer = time.NewTimer(r.config.timings.loaded)
			loadedTimeout = loadedTimer.C
			latencyDone = make(chan struct{})
			go func() {
				defer close(latencyDone)
				r.sampleLatency(phaseCtx, r.configuredSource, phase, r.config.timings.loaded, false)
			}()
			_ = r.sink.Progress("%s: first throughput emitted; loaded latency window started", phase.Name)
		case <-loadedTimeout:
			stopReason = "completed"
			cancelWorkers()
			break monitor
		case <-noProgressTimeout:
			stopReason = "no_progress"
			cancelPhase(nil)
			cancelWorkers()
			break monitor
		case <-workersDoneChannel:
			switch {
			case ctx.Err() != nil:
				stopReason = rootStopReason(ctx.Err())
				cancelPhase(nil)
			default:
				select {
				case <-r.budget.stop:
					stopReason = "max_total_bytes"
					cancelPhase(errMaxTotalBytes)
				default:
					stopReason = "all_workers_failed"
					if reason := refusal.Load(); reason != nil {
						stopReason = *reason
					}
					cancelPhase(nil)
				}
			}
			cancelWorkers()
			break monitor
		case <-r.budget.stop:
			stopReason = "max_total_bytes"
			cancelPhase(errMaxTotalBytes)
			cancelWorkers()
			break monitor
		case <-ctx.Done():
			stopReason = rootStopReason(ctx.Err())
			cancelPhase(nil)
			cancelWorkers()
			break monitor
		}
	}
	phase.Stop.ActiveWorkers = int(activeWorkers.Load())
	phase.Stop.InFlightRequests = int(r.engine.inFlight.Load())
	if loadedTimer != nil {
		loadedTimer.Stop()
	}
	cancelWorkers()
	<-startWorkersDone
	workers.Wait()
	if latencyDone != nil {
		<-latencyDone
	}
	cancelPhase(nil)
	if r.budget.reached() {
		stopReason = "max_total_bytes"
	} else if ctx.Err() != nil {
		stopReason = rootStopReason(ctx.Err())
	}
	phase.StopReason = stopReason
	if phaseCanComplete(phase, phase.StopReason) {
		phase.Status = "complete"
		phase.Valid = true
	} else {
		phase.Status = "partial"
		phase.Valid = false
		if phase.StopReason == "completed" {
			phase.StopReason = "invalid_samples"
		}
	}
	phase.EndedAt = time.Now().UTC()
	r.finishPhase(phase, start)
	_ = r.sink.Event("phase", phase.Name, phase)
	_ = r.sink.Progress("%s: %s (%s)", phase.Name, phase.Status, phase.StopReason)
	r.dashboard.finishPhase(instrumentationPhase(d), phase)
	return phase
}

func phaseCanComplete(phase *PhaseResult, stopReason string) bool {
	if stopReason != "completed" {
		return false
	}
	return phase.Statistics != nil && phase.LastEmittedBitsPerSecond != nil && phase.Valid
}

func phaseCompleted(phase *PhaseResult) bool {
	return phase != nil && phase.Status == "complete" && phase.StopReason == "completed"
}

func (r *runner) skippedPhase(name, reason string) *PhaseResult {
	phase := newPhase(name)
	phase.Status = "skipped"
	phase.StopReason = reason
	phase.EndedAt = time.Now().UTC()
	phase.ElapsedMS = 0
	phase.Stop = StopSnapshot{
		At:                 phase.EndedAt,
		ElapsedMS:          0,
		ActualPayloadBytes: r.budget.total.Load(),
		RequestedReserved:  r.budget.reserved.Load(),
	}
	_ = r.sink.Event("phase", phase.Name, phase)
	_ = r.sink.Progress("%s: %s (%s)", phase.Name, phase.Status, phase.StopReason)
	return phase
}

func resultSchedule(c config) Schedule {
	phases := []string{"unloaded"}
	for _, d := range c.requestedDirections() {
		phases = append(phases, d.phaseName())
	}
	return Schedule{
		Phases: phases, UnloadedAfterFirstValidMS: c.timings.unloaded.Milliseconds(),
		LoadedAfterFirstThroughputMS: c.timings.loaded.Milliseconds(), LatencyIssueIntervalMS: c.timings.latencyInterval.Milliseconds(),
		ThroughputSuppressionMS: c.timings.throughputFilter.Milliseconds(), ThroughputMinimumSamples: 3,
		InitialStreams: 6, MaximumStreams: 12, InitialUpdateMS: c.timings.initialUpdate.Milliseconds(),
		InitialEffectiveBlockBytes: 10000, GrowthThreshold: 1.8, TransitionAggregateBytes: 90000000,
		BlockCapBytes: 25000000, ResizeCompletedRequests: 10, ResizeMultiplierCap: 3,
		ThroughputReference: "first_sample_slice_minus_zero_compatibility",
	}
}

func (r *runner) initialResult(start time.Time) *RunResult {
	budget := r.budget.snapshot()
	budget.MaxDurationMS = r.config.maxDuration.Milliseconds()
	budget.RequestTimeoutMS = r.config.requestTimeout.Milliseconds()
	budget.NoProgressTimeoutMS = r.config.noProgress.Milliseconds()
	budget.MaxTotalBytes = r.config.maxTotalBytes
	return &RunResult{
		Schema: "netspeed.waveform.result/v1", Command: "netspeed waveform", Profile: ProfileID,
		WebVersion: WebVersion, BufferbloatMethod: "MEAN", Status: "partial", StartedAt: start.UTC(),
		Timing: TraceTimings{Anchor: timingAnchor}, Source: SourceResult{Requested: r.config.latencySource, SteadyHosts: []int{1, 2, 3, 4, 5}},
		Schedule: resultSchedule(r.config), Budgets: budget, Errors: make([]ErrorRecord, 0),
		Bufferbloat: BufferbloatResult{}, PacketLoss: nil, PacketLossStatus: "unsupported_http_semantics",
		Metadata: MetadataResult{Included: false, GeoIPInfo: json.RawMessage("null")},
		Share:    ShareResult{Status: "disabled"},
	}
}

func instrumentationStopReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return shared.StopReasonCanceled
	case errors.Is(err, context.DeadlineExceeded), classifyError(err) == "request_timeout":
		return shared.StopReasonTimeout
	default:
		return shared.StopReasonMeasurementError
	}
}

func (r *runner) Run(parent context.Context) (result *RunResult, runErr error) {
	defer func() {
		if runErr != nil {
			r.dashboard.failure(instrumentationStopReason(runErr))
		} else if result != nil {
			r.dashboard.complete(instrumentationStatus(result.Status))
		}
	}()
	start := time.Now()
	r.dashboard.begin(shared.PhaseSelection, r.config.maxDuration)
	ctx, cancel := context.WithTimeout(parent, r.config.maxDuration)
	defer cancel()
	defer r.client.CloseIdleConnections()
	result = r.initialResult(start)
	_ = r.sink.Event("run", "", map[string]any{"profile": ProfileID, "started_at": result.StartedAt, "share": false})
	_ = r.sink.Progress("selecting latency source")
	source, err := r.selector.Select(ctx, r.config.latencySource)
	result.Source = source
	if err != nil {
		r.errors.Add(ErrorRecord{Operation: "source_selection", Class: "source_selection_failed", Message: "latency source selection failed"})
		reason := "source_selection_failed"
		if ctx.Err() != nil {
			reason = rootStopReason(ctx.Err())
		}
		result.Phases.Unloaded = r.skippedPhase("unloaded", reason)
		for _, d := range r.config.requestedDirections() {
			r.setPhase(d, r.skippedPhase(d.phaseName(), reason))
		}
		runErr = fmt.Errorf("source selection: %w", err)
		r.dashboard.finish(shared.PhaseSelection, shared.StatusError, instrumentationStopReason(err))
		return r.finalizeResult(ctx, result, start, runErr)
	}
	r.configuredSource = source.Selected
	r.dashboard.finish(shared.PhaseSelection, shared.StatusComplete, "")
	_ = r.sink.Event("source", "", source)
	_ = r.sink.Progress("latency source: %s", source.Selected)

	unloaded := newPhase("unloaded")
	r.dashboard.begin(shared.PhaseLatency, r.config.timings.unloaded)
	_ = r.sink.Event("phase_start", "unloaded", nil)
	r.sampleLatency(ctx, source.Selected, unloaded, r.config.timings.unloaded, true)
	result.Phases.Unloaded = unloaded
	r.dashboard.finishPhase(shared.PhaseLatency, unloaded)
	_ = r.sink.Event("phase", "unloaded", unloaded)
	_ = r.sink.Progress("unloaded: %s (%s)", unloaded.Status, unloaded.StopReason)
	if ctx.Err() != nil {
		runErr = ctx.Err()
	} else if unloaded.Status != "complete" {
		runErr = fmt.Errorf("unloaded phase: %s", unloaded.StopReason)
	}
	for _, d := range r.config.requestedDirections() {
		if ctx.Err() != nil {
			r.dashboard.begin(instrumentationPhase(d), 0)
			r.dashboard.finish(instrumentationPhase(d), shared.StatusPartial, instrumentationStopReason(ctx.Err()))
			r.setPhase(d, r.skippedPhase(d.phaseName(), rootStopReason(ctx.Err())))
			if runErr == nil {
				runErr = ctx.Err()
			}
			continue
		}
		if r.config.maxTotalBytes > 0 {
			select {
			case <-r.budget.stop:
				r.dashboard.begin(instrumentationPhase(d), 0)
				r.dashboard.finish(instrumentationPhase(d), shared.StatusPartial, shared.StopReasonMeasurementError)
				r.setPhase(d, r.skippedPhase(d.phaseName(), "max_total_bytes"))
				continue
			default:
			}
		}
		phase := r.runLoadedPhase(ctx, d)
		r.setPhase(d, phase)
		if ctx.Err() != nil {
			runErr = ctx.Err()
		} else if phase.Status != "complete" && phase.StopReason != "max_total_bytes" && runErr == nil {
			runErr = fmt.Errorf("%s phase: %s", phase.Name, phase.StopReason)
		}
	}
	return r.finalizeResult(ctx, result, start, runErr)
}

func (r *runner) setPhase(d direction, phase *PhaseResult) {
	// The current phase set is owned by Run except for the final assessment.
	if d == download {
		r.currentDownlink = phase
	} else {
		r.currentUplink = phase
	}
}

func (r *runner) finalizeResult(ctx context.Context, result *RunResult, start time.Time, runErr error) (*RunResult, error) {
	result.Phases.Downlink = r.currentDownlink
	result.Phases.Uplink = r.currentUplink
	result.BoxPlotScale = allLatencyExtrema(result.Phases.Unloaded, result.Phases.Downlink, result.Phases.Uplink)
	var budgetErr error
	for _, phase := range []*PhaseResult{result.Phases.Unloaded, result.Phases.Downlink, result.Phases.Uplink} {
		if phase != nil && phase.StopReason == "max_total_bytes" {
			budgetErr = fmt.Errorf("%s phase: %w", phase.Name, errMaxTotalBytes)
			break
		}
	}
	if budgetErr != nil {
		runErr = errors.Join(runErr, budgetErr)
	}
	complete := phaseCompleted(result.Phases.Unloaded) && runErr == nil
	for _, d := range r.config.requestedDirections() {
		phase := result.Phases.Downlink
		if d == upload {
			phase = result.Phases.Uplink
		}
		if !phaseCompleted(phase) {
			complete = false
		}
	}
	if complete {
		result.Status = "complete"
	} else {
		result.Status = "partial"
	}
	assessBufferbloat(result, r.config)
	measurementCtxErr := ctx.Err()
	result.Errors = r.errors.Records()
	budget := r.budget.snapshot()
	budget.MaxDurationMS = r.config.maxDuration.Milliseconds()
	budget.RequestTimeoutMS = r.config.requestTimeout.Milliseconds()
	budget.NoProgressTimeoutMS = r.config.noProgress.Milliseconds()
	budget.MaxTotalBytes = r.config.maxTotalBytes
	result.Budgets = budget
	if measurementCtxErr != nil {
		runErr = measurementCtxErr
		if budgetErr != nil {
			runErr = errors.Join(measurementCtxErr, budgetErr)
		}
		result.Status = "partial"
		result.Bufferbloat.Grade = nil
		result.Bufferbloat.SelectedIncreaseMS = nil
		result.Bufferbloat.SelectedDirection = ""
		reason := "global invocation ended by " + rootStopReason(measurementCtxErr)
		result.Bufferbloat.GradeUnavailableReason = &reason
	}
	result.EndedAt = time.Now().UTC()
	result.ElapsedMS = float64(time.Since(start)) / float64(time.Millisecond)
	if outputErr := r.sink.Err(); outputErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("write provider event: %w", outputErr))
	}
	return result, runErr
}

func assessBufferbloat(result *RunResult, c config) {
	// Reassessment must never retain computed values from a previous result.
	result.Bufferbloat = BufferbloatResult{}
	if result.Phases.Downlink != nil {
		result.Phases.Downlink.LatencyIncreaseMS = nil
	}
	if result.Phases.Uplink != nil {
		result.Phases.Uplink.LatencyIncreaseMS = nil
	}
	idle := result.Phases.Unloaded
	down := result.Phases.Downlink
	up := result.Phases.Uplink
	var downIncrease, upIncrease *float64
	if idle != nil && idle.Statistics != nil {
		idleValue := idle.Statistics.Mean
		result.Bufferbloat.IdleMeanMS = &idleValue
		if down != nil && down.Statistics != nil {
			value := down.Statistics.Mean - idleValue
			down.LatencyIncreaseMS = &value
			downIncrease = &value
		}
		if up != nil && up.Statistics != nil {
			value := up.Statistics.Mean - idleValue
			up.LatencyIncreaseMS = &value
			upIncrease = &value
		}
	}
	result.Bufferbloat.DownloadIncreaseMS = downIncrease
	result.Bufferbloat.UploadIncreaseMS = upIncrease
	var unavailable string
	switch {
	case c.downloadOnly:
		unavailable = "download-only mode: upload-loaded phase was not measured"
	case c.uploadOnly:
		unavailable = "upload-only mode: download-loaded phase was not measured"
	case idle == nil || down == nil || up == nil || idle.Statistics == nil || down.Statistics == nil || up.Statistics == nil:
		unavailable = "all three valid latency phases are required"
	case !phaseCompleted(idle) || !phaseCompleted(down) || !phaseCompleted(up):
		unavailable = "normal grade suppressed for partial, cancelled, or budget-stopped phases"
	default:
		selected := *downIncrease
		directionName := "download"
		if *upIncrease > *downIncrease {
			selected = *upIncrease
			directionName = "upload"
		}
		grade := gradeForIncrease(selected)
		result.Bufferbloat.SelectedIncreaseMS = &selected
		result.Bufferbloat.SelectedDirection = directionName
		result.Bufferbloat.Grade = &grade
		return
	}
	result.Bufferbloat.GradeUnavailableReason = &unavailable
}
