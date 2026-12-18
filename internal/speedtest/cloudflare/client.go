package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/output"
)

type sampleID struct {
	phase  int
	sample int
}

type Runner struct {
	cfg       Config
	transport *transport
	writer    *output.Writer
	progress  bool

	resultMu                    sync.Mutex
	eventMu                     sync.Mutex
	result                      *Result
	stopReason                  string
	outputErr                   error
	cancelRun                   context.CancelFunc
	instrumentation             instrumentationSink
	instrumentationWorkers      int
	instrumentationRequestCount atomic.Uint64
	plannedSamples              int
	completedSamples            map[sampleID]struct{}
}

func NewRunner(cfg Config, writer *output.Writer, progress bool) (*Runner, error) {
	transport, err := newTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &Runner{cfg: cfg, transport: transport, writer: writer, progress: progress}, nil
}

func (r *Runner) emit(event, phase string, value any) {
	if r.writer == nil {
		return
	}
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	if err := r.writer.Event(event, phase, value); err != nil && r.outputErr == nil {
		r.outputErr = err
		r.stop(output.StopReasonOutputError)
	}
}

func (r *Runner) progressf(format string, args ...any) {
	if !r.progress || r.writer == nil {
		return
	}
	if r.writer.Format != output.Human {
		return
	}
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	if err := r.writer.Progress(format, args...); err != nil && r.outputErr == nil {
		r.outputErr = err
		r.stop(output.StopReasonOutputError)
	}
}

func (r *Runner) stop(reason string) {
	r.resultMu.Lock()
	if r.stopReason == "" {
		r.stopReason = reason
	}
	cancel := r.cancelRun
	r.resultMu.Unlock()
	if cancel != nil {
		cancel()
	}
	r.snapshotInstrumentation(output.PhaseError)
}

func (r *Runner) stopped() bool {
	r.resultMu.Lock()
	defer r.resultMu.Unlock()
	return r.stopReason != ""
}

type redactedTerminalError struct {
	message string
	cause   error
}

func (e *redactedTerminalError) Error() string { return e.message }
func (e *redactedTerminalError) Unwrap() error { return e.cause }

func sanitizeTerminalError(err error, token string) error {
	if err == nil {
		return nil
	}
	message := redact(err.Error(), token)
	switch {
	case errors.Is(err, context.Canceled):
		return &redactedTerminalError{message: message, cause: context.Canceled}
	case errors.Is(err, context.DeadlineExceeded):
		return &redactedTerminalError{message: message, cause: context.DeadlineExceeded}
	case errors.Is(err, errLocalByteBudget):
		return &redactedTerminalError{message: message, cause: errLocalByteBudget}
	default:
		return errors.New(message)
	}
}

func (r *Runner) recordError(err error, phase int, direction Direction, terminal bool) {
	if err == nil || r.writerError() != nil {
		return
	}
	var httpError *HTTPError
	_ = errors.As(err, &httpError)
	entry := Error{
		Time:      time.Now().UTC(),
		Code:      errorCode(err, r.cfg.Mode),
		Message:   redact(err.Error(), r.cfg.Token),
		Phase:     phase,
		Direction: direction,
		Terminal:  terminal,
	}
	if phase == 0 && strings.HasPrefix(err.Error(), "metadata_unavailable:") {
		entry.Code = "metadata_unavailable"
	}
	if httpError != nil {
		entry.Status = httpError.Status
		entry.RetryAfter = redact(httpError.RetryAfter, r.cfg.Token)
	}
	r.resultMu.Lock()
	r.result.Errors = append(r.result.Errors, entry)
	if terminal && r.result.terminalErr == nil {
		r.result.terminalErr = sanitizeTerminalError(err, r.cfg.Token)
	}
	r.resultMu.Unlock()
	r.emit("error", fmt.Sprintf("phase_%d", phase), entry)
	if terminal {
		r.snapshotInstrumentation(output.PhaseError)
	}
}

func (r *Runner) writerError() error {
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	return r.outputErr
}

func (r *Runner) appendSample(sample Sample) {
	r.resultMu.Lock()
	r.result.Samples = append(r.result.Samples, sample)
	if !sample.Loaded {
		if r.completedSamples == nil {
			r.completedSamples = make(map[sampleID]struct{})
		}
		r.completedSamples[sampleID{phase: sample.Phase, sample: sample.SampleIndex}] = struct{}{}
	}
	// Observed payload accounting is independent of timing eligibility and
	// request success; failed requests and discarded batches still sent bytes.
	switch sample.Direction {
	case Download:
		if !sample.Loaded && sample.Bytes > 0 {
			r.result.Budgets.ObservedDownloadPayloadBytes += sample.ObservedBytes
		}
	case Upload:
		if !sample.Loaded && sample.Bytes > 0 {
			r.result.Budgets.ObservedUploadPayloadBytes += sample.ObservedBytes
		}
	}
	r.resultMu.Unlock()
	r.emit("sample", fmt.Sprintf("phase_%d", sample.Phase), sample)
	r.snapshotInstrumentation(string(sample.Direction))
	if sample.DiscardReason == "" {
		attempted, remaining := r.transport.ledger.snapshot()
		r.progressf("phase=%d direction=%s sample=%d bytes=%d attempted=%d remaining=%d", sample.Phase, sample.Direction, sample.SampleIndex, sample.Bytes, attempted, remaining)
	}
}

func (r *Runner) runSample(ctx context.Context, phase int, direction Direction, bytes uint64, parallel, sampleIndex int, loaded bool, bucketBytes uint64, bucketParallel int) Sample {
	var final Sample
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			final = Sample{Direction: direction, Bytes: bytes * uint64(max(parallel, 0)), Parallel: parallel, MeasTime: time.Now().UTC(), ServerTimeMS: -1, DiscardReason: errorCode(err, r.cfg.Mode)}
			r.decorateSample(&final, phase, sampleIndex, attempt, loaded, bucketBytes, bucketParallel)
			r.appendSample(final)
			if !loaded {
				r.recordError(err, phase, direction, false)
			}
			return final
		}
		if err := r.transport.ledger.reserve(bytes, parallel); err != nil {
			final = Sample{Direction: direction, Bytes: bytes * uint64(max(parallel, 0)), Parallel: parallel, MeasTime: time.Now().UTC(), ServerTimeMS: -1, DiscardReason: "local_byte_budget"}
			r.decorateSample(&final, phase, sampleIndex, attempt, loaded, bucketBytes, bucketParallel)
			r.appendSample(final)
			r.recordError(err, phase, direction, true)
			r.stop("local_byte_budget")
			return final
		}
		r.instrumentationRequestCount.Add(uint64(max(parallel, 0)))
		var err error
		if parallel > 1 {
			final, err = r.transport.batch(ctx, direction, bytes, parallel)
		} else {
			during := ""
			if loaded {
				during = string(direction) + "load"
			}
			final, err = r.transport.single(ctx, direction, bytes, during)
		}
		if err == nil && parallel == 1 {
			err = finalizeSample(&final, r.cfg.EstimatedServer, 0)
		}
		r.decorateSample(&final, phase, sampleIndex, attempt, loaded, bucketBytes, bucketParallel)
		r.appendSample(final)
		if err == nil {
			return final
		}
		if ctx.Err() != nil {
			if !loaded {
				r.recordError(err, phase, direction, false)
			}
			return final
		}
		terminal := r.cfg.Mode == "provisioned"
		r.recordError(err, phase, direction, terminal)
		var httpError *HTTPError
		if r.cfg.Mode == "public" && errors.As(err, &httpError) && httpError.Status == http.StatusTooManyRequests {
			if attempt >= 3 {
				r.stop("rate_limited")
				return final
			}
			delay := retryDelay(httpError.RetryAfter, time.Now().UTC())
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
				// Waiting out the limit would only run out the clock.
				r.stop("rate_limited")
				return final
			}
			r.progressf("phase=%d direction=%s public_429_retry=%d delay=%s", phase, direction, attempt+1, delay)
			if sleepErr := sleepContext(ctx, delay); sleepErr != nil {
				r.recordError(sleepErr, phase, direction, false)
				return final
			}
			continue
		}
		if terminal {
			r.stop(errorCode(err, r.cfg.Mode))
		}
		return final
	}
}

func (r *Runner) decorateSample(sample *Sample, phase, sampleIndex, attempt int, loaded bool, bucketBytes uint64, bucketParallel int) {
	sample.RunID = r.result.RunID
	sample.Phase = phase
	sample.SampleIndex = sampleIndex
	sample.Attempt = attempt
	sample.Loaded = loaded
	sample.BucketPhase = phase
	sample.BucketBytes = bucketBytes
	if loaded {
		sample.BucketParallel = bucketParallel
	} else if sample.Bytes > 0 {
		sample.BucketBytes = sample.Bytes
		sample.BucketParallel = sample.Parallel
	}
}

func (r *Runner) runLoaded(ctx context.Context, phase int, direction Direction, bucketBytes uint64, parallel int) {
	if err := sleepContext(ctx, r.cfg.LoadedStartDelay); err != nil {
		return
	}
	for index := 0; ; index++ {
		r.runSample(ctx, phase, direction, 0, 1, index, true, bucketBytes, parallel)
		if r.stopped() {
			return
		}
		if err := sleepContext(ctx, r.cfg.LoadedSettle); err != nil {
			return
		}
	}
}

func (r *Runner) Run(ctx context.Context) Result {
	startedMonotonic := time.Now()
	started := startedMonotonic.UTC()
	measurements, _ := selectedMeasurements(r.cfg)
	plannedSamples := 0
	for _, measurement := range measurements {
		plannedSamples += measurement.Count
	}
	downloadBytes, uploadBytes, idle, downloads, uploads, _ := scheduleTotals(measurements)
	modified := r.cfg.Schedule != "full" || r.cfg.DownloadOnly || r.cfg.UploadOnly || r.cfg.Parallel != 1
	result := &Result{
		SchemaVersion:   SchemaVersion,
		Profile:         Profile,
		Version:         r.cfg.Version,
		EngineCommit:    EngineCommit,
		Mode:            r.cfg.Mode,
		RunID:           newRunID(),
		Status:          "running",
		StartedAt:       started,
		ActualProtocols: make([]string, 0),
		Timing:          defaultTimingSemantics(),
		Schedule: ScheduleResult{
			Name:                 r.cfg.Schedule,
			OfficialParity:       !modified,
			Modified:             modified,
			Selected:             measurements,
			Executed:             make([]ExecutedPhase, len(measurements)),
			NominalDownloadBytes: downloadBytes,
			NominalUploadBytes:   uploadBytes,
			NominalTotalBytes:    downloadBytes + uploadBytes,
			IdleProbes:           idle,
			DownloadRequests:     downloads,
			UploadRequests:       uploads,
		},
		Budgets: BudgetResult{
			MaxTotalBytes:        r.cfg.MaxTotalBytes,
			HTTPOverheadIncluded: false,
		},
		RequestTimeoutMS: r.cfg.RequestTimeout.Milliseconds(),
		MaxDurationMS:    r.cfg.MaxDuration.Milliseconds(),
		Samples:          make([]Sample, 0),
		Errors:           make([]Error, 0),
		PacketLossStatus: "unsupported",
		Telemetry:        Telemetry{MeasurementLog: false, ResultUpload: false},
		Stop: Stop{Reason: "schedule_complete", Directions: map[string]string{
			"download": "schedule_complete",
			"upload":   "schedule_complete",
		}},
	}
	if r.cfg.DownloadOnly {
		result.Stop.Directions["upload"] = "not_requested"
	}
	if r.cfg.UploadOnly {
		result.Stop.Directions["download"] = "not_requested"
	}
	r.resultMu.Lock()
	r.result = result
	r.instrumentationWorkers = 0
	r.instrumentationRequestCount.Store(0)
	r.plannedSamples = plannedSamples
	r.completedSamples = make(map[sampleID]struct{}, plannedSamples)
	r.resultMu.Unlock()
	r.snapshotInstrumentation(output.PhaseDiscovery)
	for index, measurement := range measurements {
		parallel := measurement.Parallel
		if parallel == 0 && measurement.Type != Latency {
			parallel = 1
		}
		result.Schedule.Executed[index] = ExecutedPhase{Order: index + 1, Type: measurement.Type, BytesPerRequest: measurement.Bytes, PlannedCount: measurement.Count, Parallel: parallel, Status: "pending"}
	}
	r.emit("run_start", "", struct {
		SchemaVersion  string        `json:"schema_version"`
		Profile        string        `json:"profile"`
		Mode           string        `json:"mode"`
		RunID          string        `json:"run_id"`
		Schedule       string        `json:"schedule"`
		OfficialParity bool          `json:"official_parity"`
		MaxTotalBytes  uint64        `json:"max_total_bytes"`
		Measurements   []Measurement `json:"measurements"`
	}{SchemaVersion, Profile, r.cfg.Mode, result.RunID, r.cfg.Schedule, !modified, r.cfg.MaxTotalBytes, measurements})

	baseContext, baseCancel := context.WithCancel(ctx)
	defer baseCancel()
	r.resultMu.Lock()
	r.cancelRun = baseCancel
	r.resultMu.Unlock()
	runContext := baseContext
	cancel := func() {}
	if r.cfg.MaxDuration > 0 {
		runContext, cancel = context.WithTimeout(baseContext, r.cfg.MaxDuration)
	}
	defer cancel()
	if r.cfg.Meta {
		metadata, err := fetchMetadata(runContext, r.cfg, r.transport.client)
		if err != nil {
			r.recordError(fmt.Errorf("metadata_unavailable: %w", err), 0, "", false)
		} else {
			result.Metadata = metadata
		}
	}

	finished := map[Direction]bool{Download: false, Upload: false}
	for phaseIndex, measurement := range measurements {
		phase := phaseIndex + 1
		executed := &result.Schedule.Executed[phaseIndex]
		if r.stopped() || runContext.Err() != nil {
			executed.Status = "skipped"
			executed.StopReason = "run_stopped"
			continue
		}
		if measurement.Type != Latency && finished[measurement.Type] {
			executed.Status = "skipped"
			executed.StopReason = "min_round_duration"
			continue
		}
		executed.Status = "running"
		r.resultMu.Lock()
		r.instrumentationWorkers = max(1, measurement.Parallel)
		r.resultMu.Unlock()
		r.snapshotInstrumentation(string(measurement.Type))
		r.progressf("phase=%d type=%s bytes=%d count=%d parallel=%d", phase, measurement.Type, measurement.Bytes, measurement.Count, max(1, measurement.Parallel))
		roundSamples := make([]Sample, 0, measurement.Count)
		roundContext := runContext
		roundCancel := func() {}
		loadedDone := make(chan struct{})
		if measurement.Type != Latency {
			roundContext, roundCancel = context.WithCancel(runContext)
			go func() {
				defer close(loadedDone)
				r.runLoaded(roundContext, phase, measurement.Type, measurement.Bytes*uint64(max(1, measurement.Parallel)), max(1, measurement.Parallel))
			}()
		}
		for sampleIndex := 0; sampleIndex < measurement.Count; sampleIndex++ {
			if r.stopped() || runContext.Err() != nil {
				break
			}
			executed.Started++
			sample := r.runSample(roundContext, phase, measurement.Type, measurement.Bytes, max(1, measurement.Parallel), sampleIndex, false, 0, 0)
			roundSamples = append(roundSamples, sample)
			if sample.DiscardReason == "" {
				executed.Usable++
			}
		}
		roundCancel()
		if measurement.Type != Latency {
			<-loadedDone
		}
		if r.stopped() || runContext.Err() != nil {
			executed.Status = "partial"
		} else {
			executed.Status = "complete"
		}
		if executed.Status == "complete" && measurement.Type != Latency && !measurement.BypassMinDuration && roundShouldStop(roundSamples) {
			finished[measurement.Type] = true
			result.Stop.Directions[string(measurement.Type)] = "min_round_duration"
			executed.StopReason = "min_round_duration"
		}
		r.emit("phase_end", fmt.Sprintf("phase_%d", phase), *executed)
	}

	reason := r.stopReason
	if reason == "" && runContext.Err() != nil {
		terminalErr := runContext.Err()
		switch {
		case ctx.Err() != nil:
			// Parent cancellation/deadlines are never relabeled as the local
			// MaxDuration budget merely because both expired together.
			terminalErr = ctx.Err()
			reason = "interrupted"
		case errors.Is(runContext.Err(), context.DeadlineExceeded) && r.cfg.MaxDuration > 0:
			reason = "max_duration"
		default:
			reason = "interrupted"
		}
		r.recordError(terminalErr, 0, "", true)
	}
	if reason == "" {
		reason = "schedule_complete"
		result.Status = "complete"
	} else {
		result.Stop.Partial = true
		if reason == "interrupted" || reason == "max_duration" || reason == "local_byte_budget" || reason == "rate_limited" {
			result.Status = "partial"
		} else {
			result.Status = "error"
		}
		for direction, stopReason := range result.Stop.Directions {
			if stopReason == "schedule_complete" {
				result.Stop.Directions[direction] = reason
			}
		}
	}
	result.Stop.Reason = reason
	r.resultMu.Lock()
	r.instrumentationWorkers = 0
	r.resultMu.Unlock()
	finalPhase := output.PhaseComplete
	if result.Status != output.StatusComplete {
		finalPhase = output.PhaseError
	}
	r.snapshotInstrumentation(finalPhase)
	finishedMonotonic := time.Now()
	finishedAt := finishedMonotonic.UTC()
	result.FinishedAt = finishedAt
	result.Budgets.AttemptedReservationBytes, result.Budgets.RemainingLocalAllowanceBytes = r.transport.ledger.snapshot()
	result.Summary, result.RawSampleSummary = summarize(result.Samples, !r.cfg.UploadOnly, !r.cfg.DownloadOnly, milliseconds(finishedMonotonic.Sub(startedMonotonic)))
	if r.cfg.AIM {
		result.AIM = calculateAIM(result.Summary, nil, false)
	}
	protocols := make(map[string]bool)
	for _, sample := range result.Samples {
		if len(sample.MemberProtocols) > 0 {
			for _, protocol := range sample.MemberProtocols {
				protocols[protocol] = true
			}
		} else if sample.Protocol != "" {
			protocols[sample.Protocol] = true
		}
	}
	for protocol := range protocols {
		result.ActualProtocols = append(result.ActualProtocols, protocol)
	}
	sort.Strings(result.ActualProtocols)
	result.Samples = append([]Sample(nil), result.Samples...)
	return *result
}

func terminalResultError(result Result) error {
	if result.Status != "error" && result.Stop.Reason != "local_byte_budget" && result.Stop.Reason != "max_duration" && result.Stop.Reason != "interrupted" && result.Stop.Reason != "rate_limited" {
		return nil
	}
	if result.terminalErr != nil {
		return result.terminalErr
	}
	for _, entry := range result.Errors {
		if entry.Terminal {
			return errors.New(entry.Message)
		}
	}
	switch result.Stop.Reason {
	case "interrupted":
		return context.Canceled
	case "max_duration":
		return context.DeadlineExceeded
	default:
		return fmt.Errorf("cloudflare run ended with stop reason %s", strings.ReplaceAll(result.Stop.Reason, "_", " "))
	}
}
