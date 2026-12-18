package fast

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	shared "github.com/mihakralj/vyview/internal/speedtest/output"
)

type runner struct {
	cfg       options
	transport *httpTransport
	budget    *byteBudget
	writer    *shared.Writer
	progress  bool
	selector  *targetSelector
	dashboard *dashboard
}

type phaseStats struct {
	mu sync.Mutex

	started      int64
	completed    int64
	failed       int64
	acknowledged int64
	httpVersions map[string]struct{}
	ipVersions   map[string]struct{}
	errors       []errorRecord
}

func newPhaseStats() *phaseStats {
	return &phaseStats{httpVersions: make(map[string]struct{}), ipVersions: make(map[string]struct{}), errors: make([]errorRecord, 0)}
}

func (s *phaseStats) startedRequest() {
	s.mu.Lock()
	s.started++
	s.mu.Unlock()
}

// errRequestStopped marks a request cut short because its phase stopped; it
// counts as neither completed nor failed.
var errRequestStopped = errors.New("request stopped with its phase")

func (s *phaseStats) completeRequest(observation transferObservation, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.completed++
	case !errors.Is(err, errRequestStopped):
		s.failed++
	}
	s.acknowledged += observation.acknowledged
	if observation.httpVersion != "" {
		s.httpVersions[observation.httpVersion] = struct{}{}
	}
	if observation.ipVersion != "" {
		s.ipVersions[observation.ipVersion] = struct{}{}
	}
}

func (s *phaseStats) addError(phase string, target *Target, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.errors) >= 100 {
		return
	}
	record := errorRecord{Phase: phase, Code: errorCode(err), Message: sanitizedMeasurementMessage(err)}
	if target != nil {
		id := target.ID
		record.TargetID = &id
	}
	s.errors = append(s.errors, record)
}

func (s *phaseStats) summary() (requestSummary, int64, []string, []string, []errorRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return requestSummary{Started: s.started, Completed: s.completed, Failed: s.failed}, s.acknowledged,
		sortedKeys(s.httpVersions), sortedKeys(s.ipVersions), append([]errorRecord(nil), s.errors...)
}

func sortedKeys(set map[string]struct{}) []string {
	values := make([]string, 0, len(set))
	for value := range set {
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}

func errorCode(err error) string {
	var status *httpStatusError
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, errInsufficientLatency):
		return "insufficient_latency"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, errRequestTimeout):
		return "timeout"
	case errors.Is(err, errBudgetTruncated):
		return "byte_budget_truncated"
	case errors.As(err, &status) && status.Status == http.StatusTooManyRequests:
		return "rate_limited"
	case errors.As(err, &status) && status.Status == http.StatusForbidden:
		return "forbidden"
	case errors.As(err, &status):
		return "http_status"
	default:
		return "transport"
	}
}

func sanitizedMeasurementMessage(err error) string {
	var status *httpStatusError
	if errors.As(err, &status) {
		return fmt.Sprintf("target returned HTTP %d", status.Status)
	}
	if errors.Is(err, context.Canceled) {
		return "request cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errRequestTimeout) {
		return "request exceeded its overall or no-progress timeout"
	}
	if errors.Is(err, errBudgetTruncated) {
		return errBudgetTruncated.Error()
	}
	// Deliberately do not serialize net/http errors: they can contain the
	// original signed URL and its query.
	return "HTTPS measurement request failed"
}

type workerFailure struct {
	err error
}

type attemptResult struct {
	bitsPerSecond float64
	hasSpeed      bool
	activeMS      float64
	workers       int
	stopReason    string
	stable        bool
	samples       [][]float64
	failure       error
}

func (r *runner) run(ctx context.Context) (result, error) {
	started := time.Now()
	final := newResult(r.cfg, started)
	r.dashboard.snapshot(instrumentationState{phase: shared.PhaseDiscovery, status: shared.StatusRunning, progress: floatPointer(0)})
	if err := writeEvent(r.writer, "run_start", "", map[string]any{"profile": profileVersion, "mode": final.Mode}); err != nil {
		r.dashboard.snapshot(instrumentationState{phase: shared.PhaseError, status: shared.StatusError, stopReason: shared.StopReasonOutputError})
		return final, &exitError{code: 6, err: err}
	}
	discoveryClient := &discoverer{transport: r.transport, endpoint: r.cfg.discoveryEndpoint, token: r.cfg.Token}
	found, err := discoveryClient.discover(ctx)
	if err != nil {
		final.EndTime = time.Now().UTC()
		final.DataUsage = r.budget.snapshot()
		final.PartialErrors = append(final.PartialErrors, errorRecord{Code: "discovery", Message: "Fast.com target discovery failed"})
		status, stopReason := shared.StatusError, shared.StopReasonMeasurementError
		if ctx.Err() != nil {
			final.Status = "cancelled"
			stopReason = shared.StopReasonCanceled
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				stopReason = shared.StopReasonTimeout
			}
			r.dashboard.snapshot(instrumentationState{phase: shared.PhaseError, status: status, stopReason: stopReason})
			return final, newContextExitError(ctx.Err())
		}
		if exit, ok := contextExitError(err); ok {
			final.Status = "cancelled"
			stopReason = shared.StopReasonCanceled
			if errors.Is(err, context.DeadlineExceeded) {
				stopReason = shared.StopReasonTimeout
			}
			r.dashboard.snapshot(instrumentationState{phase: shared.PhaseError, status: status, stopReason: stopReason})
			return final, exit
		}
		r.dashboard.snapshot(instrumentationState{phase: shared.PhaseError, status: status, stopReason: stopReason})
		return final, &exitError{code: 4, err: err}
	}
	r.dashboard.snapshot(instrumentationState{phase: shared.PhaseDiscovery, status: shared.StatusComplete, progress: floatPointer(1)})
	r.budget.addControl(found.ResponseBytes)
	r.selector = newTargetSelector(found.Targets, func(refreshCtx context.Context) ([]Target, error) {
		refreshed, err := discoveryClient.discover(refreshCtx)
		if err != nil {
			return nil, err
		}
		r.budget.addControl(refreshed.ResponseBytes)
		if err := writeEvent(r.writer, "targets", "", sanitizeTargets(refreshed.Targets)); err != nil {
			return nil, err
		}
		return refreshed.Targets, nil
	})
	final.Download.Targets = sanitizeTargets(found.Targets)
	final.Upload.Targets = sanitizeTargets(found.Targets)
	if err := writeEvent(r.writer, "targets", "", sanitizeTargets(found.Targets)); err != nil {
		r.dashboard.snapshot(instrumentationState{phase: shared.PhaseError, status: shared.StatusError, stopReason: shared.StopReasonOutputError})
		return final, &exitError{code: 6, err: err}
	}

	downloadStart := time.Now()
	if err := writeEvent(r.writer, "phase_start", "download", nil); err != nil {
		return r.finish(final, &exitError{code: 6, err: err})
	}
	download, loadedDownload, downloadErr := r.runTransferPhase(ctx, budgetDownload)
	final.Download = download
	final.Latency.LoadedDownload = loadedDownload
	final.Phases = append(final.Phases, phaseRecord{Name: "download", StartTime: downloadStart.UTC(), EndTime: time.Now().UTC(), Status: phaseStatus(downloadErr, download)})
	if err := writeEvent(r.writer, "phase_end", "download", map[string]any{"stop_reason": download.StopReason, "stable": download.Stable}); err != nil {
		return r.finish(final, &exitError{code: 6, err: err})
	}
	if downloadErr != nil {
		final.PartialErrors = append(final.PartialErrors, errorRecord{Phase: "download", Code: "measurement", Message: "download phase did not complete"})
		return r.finish(final, downloadErr)
	}
	if ctx.Err() != nil {
		return r.finish(final, ctx.Err())
	}

	if r.cfg.Extended && !r.cfg.NoLatency && r.budget.totalExhausted() {
		final.Latency.Unloaded.Reason = stringPointer("byte_budget")
	} else if r.cfg.Extended && !r.cfg.NoLatency {
		unloadedStart := time.Now()
		if err := writeEvent(r.writer, "phase_start", "unloaded_latency", nil); err != nil {
			return r.finish(final, &exitError{code: 6, err: err})
		}
		unloaded, latencyErrors, latencyErr := r.runUnloaded(ctx)
		final.Latency.Unloaded = unloaded
		final.PartialErrors = append(final.PartialErrors, latencyErrors...)
		final.Phases = append(final.Phases, phaseRecord{Name: "unloaded_latency", StartTime: unloadedStart.UTC(), EndTime: time.Now().UTC(), Status: latencyPhaseStatus(latencyErr)})
		if err := writeEvent(r.writer, "phase_end", "unloaded_latency", unloaded); err != nil {
			return r.finish(final, &exitError{code: 6, err: err})
		}
		if latencyErr != nil {
			final.PartialErrors = append(final.PartialErrors, errorRecord{Phase: "unloaded_latency", Code: errorCode(latencyErr), Message: "unloaded latency was unavailable"})
		}
		if ctx.Err() != nil {
			return r.finish(final, ctx.Err())
		}
	}

	if r.cfg.Extended && !r.cfg.NoUpload {
		uploadStart := time.Now()
		if err := writeEvent(r.writer, "phase_start", "upload", nil); err != nil {
			return r.finish(final, &exitError{code: 6, err: err})
		}
		upload, loadedUpload, uploadErr := r.runUploadPhase(ctx)
		final.Upload = upload
		final.Latency.LoadedUpload = loadedUpload
		final.Phases = append(final.Phases, phaseRecord{Name: "upload", StartTime: uploadStart.UTC(), EndTime: time.Now().UTC(), Status: phaseStatus(uploadErr, upload.transferResult)})
		if err := writeEvent(r.writer, "phase_end", "upload", map[string]any{"stop_reason": upload.StopReason, "stable": upload.Stable}); err != nil {
			return r.finish(final, &exitError{code: 6, err: err})
		}
		if uploadErr != nil {
			final.PartialErrors = append(final.PartialErrors, errorRecord{Phase: "upload", Code: "measurement", Message: "upload phase did not complete"})
			return r.finish(final, uploadErr)
		}
	}
	return r.finish(final, nil)
}

func (r *runner) finish(final result, runErr error) (result, error) {
	final.EndTime = time.Now().UTC()
	final.DataUsage = r.budget.snapshot()
	final.Status = "complete"
	if len(final.PartialErrors) > 0 || len(final.Download.PartialErrors) > 0 || len(final.Upload.PartialErrors) > 0 {
		final.Status = "partial"
	}
	if runErr != nil {
		var exit *exitError
		if errors.As(runErr, &exit) {
			final.Status = "failed"
			stopReason := shared.StopReasonMeasurementError
			if exit.code == 6 {
				stopReason = shared.StopReasonOutputError
			}
			r.snapshotResultWithStopReason(final, shared.PhaseError, stopReason)
			return final, runErr
		}
		if exit, ok := contextExitError(runErr); ok {
			final.Status = "cancelled"
			stopReason := shared.StopReasonCanceled
			if errors.Is(runErr, context.DeadlineExceeded) {
				stopReason = shared.StopReasonTimeout
			}
			r.snapshotResultWithStopReason(final, shared.PhaseError, stopReason)
			return final, exit
		}
		if final.Status != "partial" {
			final.Status = "failed"
		}
		r.snapshotResult(final, shared.PhaseError)
		return final, &exitError{code: 5, err: runErr}
	}
	r.snapshotResult(final, shared.PhaseComplete)
	return final, nil
}

func phaseStatus(err error, transfer transferResult) string {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "cancelled"
		}
		return "failed"
	}
	if transfer.Requests.Failed > 0 || len(transfer.PartialErrors) > 0 {
		return "partial"
	}
	return "complete"
}

func latencyPhaseStatus(err error) string {
	if err != nil {
		return "partial"
	}
	return "complete"
}

func (r *runner) runUploadPhase(ctx context.Context) (uploadResult, latencyResult, error) {
	transfer, latency, err := r.runTransferPhase(ctx, budgetUpload)
	statsAcknowledged := int64(0)
	if transfer.Bytes != nil {
		// runTransferPhase fills the exact acknowledged counter through the
		// internal upload summary below; this fallback remains zero on errors.
		statsAcknowledged = transfer.acknowledgedBytes
	}
	return uploadResult{transferResult: transfer, AcknowledgedBytes: int64Pointer(statsAcknowledged)}, latency, err
}

func (r *runner) runTransferPhase(ctx context.Context, direction budgetDirection) (transferResult, latencyResult, error) {
	result := newTransferResult(r.cfg, direction)
	result.Targets = sanitizeTargets(r.selector.targets)
	stats := newPhaseStats()
	startingBytes := r.budget.phaseBytes(direction)
	started := time.Now()
	var last attemptResult
	allSamples := make([][]float64, r.cfg.MaxConnections)
	var finalErr error
	var totalActiveMS float64

	for attempt := 1; attempt <= 10; attempt++ {
		last = r.runTransferAttempt(ctx, direction, attempt, stats)
		totalActiveMS += last.activeMS
		for worker := range last.samples {
			allSamples[worker] = append(allSamples[worker], last.samples[worker]...)
		}
		if last.failure == nil {
			finalErr = nil
			break
		}
		finalErr = last.failure
		if ctx.Err() != nil || isRefusal(last.failure) || isOutputError(last.failure) {
			break
		}
		if attempt == 10 {
			break
		}
		nextAttempt := attempt + 1
		delay := time.Duration(1<<nextAttempt) * time.Millisecond
		if delay > 200*time.Millisecond {
			delay = 200 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			last.stopReason = "cancelled"
			finalErr = ctx.Err()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}
	}

	elapsed := time.Since(started)
	bytes := r.budget.phaseBytes(direction) - startingBytes
	requests, acknowledged, httpVersions, ipVersions, partialErrors := stats.summary()
	result.Bytes = int64Pointer(bytes)
	result.ElapsedMS = int64Pointer(elapsed.Milliseconds())
	result.ActiveTimeMS = floatPointer(totalActiveMS)
	result.Requests = requests
	result.HTTPVersions = httpVersions
	result.IPVersions = ipVersions
	result.PartialErrors = partialErrors
	result.Workers.Final = last.workers
	result.StopReason = last.stopReason
	result.Stable = last.stable
	result.acknowledgedBytes = acknowledged
	if last.hasSpeed {
		result.BitsPerSecond = floatPointer(last.bitsPerSecond)
	}
	if finalErr != nil {
		result.StopReason = "error"
		result.Stable = false
	}
	if ctx.Err() != nil {
		finalErr = ctx.Err()
		result.StopReason = "cancelled"
		result.Stable = false
	}

	latency := unavailableLatency("min-of-worker-p75-linear", "not_requested")
	if !r.cfg.NoLatency {
		value, samples, eligible, ok := reduceLoaded(allSamples)
		latency.Samples = samples
		latency.EligibleWorkers = eligible
		if eligible == 0 {
			latency.Reducer = "min-of-worker-p75-linear-all-worker-fallback"
		}
		if ok {
			latency.ValueMS = floatPointer(value)
			latency.Reason = nil
		} else {
			latency.Reason = stringPointer("no_successful_samples")
		}
	}
	status := shared.StatusComplete
	if finalErr != nil {
		status = shared.StatusError
	}
	stopReason := result.StopReason
	switch stopReason {
	case "cancelled":
		stopReason = shared.StopReasonCanceled
	case "error":
		stopReason = shared.StopReasonMeasurementError
	}
	r.snapshotTransfer(direction, status, 1, result.BitsPerSecond, latency.ValueMS, 0, stopReason)
	return result, latency, finalErr
}

func (r *runner) runTransferAttempt(parent context.Context, direction budgetDirection, attempt int, stats *phaseStats) attemptResult {
	phase := "download"
	if direction == budgetUpload {
		phase = "upload"
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	intervals := make(chan interval, r.cfg.MaxConnections*128)
	failures := make(chan workerFailure, r.cfg.MaxConnections)
	budgetSignal := make(chan struct{}, 1)
	builder := newSnapshotBuilder()
	aggregator := newPeakAggregator()
	sizer := newRequestSizer(r.cfg.RequestSize)
	sizer.attempt = attempt
	var sizerMu sync.Mutex
	var workers sync.WaitGroup
	var activeWorkers atomic.Int64
	samples := make([][]float64, r.cfg.MaxConnections)
	attemptStart := time.Now()
	result := attemptResult{stopReason: "max_duration", samples: samples}

	var sequence uint64
	var sequenceMu sync.Mutex

	startWorker := func(workerID int) {
		workers.Add(2)
		activeWorkers.Add(1)
		go func() {
			defer workers.Done()
			defer activeWorkers.Add(-1)
			r.transferWorker(ctx, attemptStart, direction, phase, workerID, stats, sizer, &sizerMu, intervals, failures, budgetSignal, &sequence, &sequenceMu, &activeWorkers)
		}()
		if !r.cfg.NoLatency {
			go func() {
				defer workers.Done()
				r.loadedPinger(ctx, direction, phase, workerID, stats, samples, budgetSignal)
			}()
		} else {
			workers.Done()
		}
	}

	currentActive := r.cfg.MinConnections
	currentDesired := currentActive
	for worker := 0; worker < currentActive; worker++ {
		startWorker(worker)
	}
	result.workers = currentActive
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	history := make([]float64, 0)
	var activeMS float64
	var currentSpeed float64
	var hasSpeed bool
	outputErr := error(nil)
	stopping := false

	publishInstrumentation := func(elapsed time.Duration) {
		progress := min(1.0, float64(elapsed)/float64(r.cfg.MaxDuration))
		var rate *float64
		if hasSpeed {
			rate = floatPointer(currentSpeed)
		}
		r.snapshotTransfer(direction, shared.StatusRunning, progress, rate, nil, int(activeWorkers.Load()), "")
	}
	publishInstrumentation(0)

	publishProgress := func() {
		if !r.progress {
			return
		}
		progress := map[string]any{
			"bits_per_second": currentSpeed,
			"bytes":           r.budget.phaseBytes(direction),
			"elapsed_ms":      time.Since(attemptStart).Milliseconds(),
			"workers":         currentActive,
		}
		switch r.writer.Format {
		case shared.JSONL:
			outputErr = writeEvent(r.writer, "progress", phase, progress)
		case shared.Human:
			outputErr = r.writer.Progress("%s: %s (%d workers)", phase, formatSpeed(currentSpeed), currentActive)
		}
	}

	for !stopping {
		select {
		case value := <-intervals:
			builder.publish(value)
		case failure := <-failures:
			result.failure = failure.err
			result.stopReason = "error"
			stopping = true
		case <-budgetSignal:
			result.stopReason = "byte_budget"
			stopping = true
		case <-parent.Done():
			result.stopReason = "cancelled"
			result.failure = parent.Err()
			stopping = true
		case <-ticker.C:
			elapsed := time.Since(attemptStart)
			if elapsed > r.cfg.MaxDuration {
				publishInstrumentation(elapsed)
				result.stopReason = "max_duration"
				stopping = true
				break
			}
			snapshot, ok := builder.snapshot()
			if !ok {
				publishInstrumentation(elapsed)
				if r.budget.actualExhausted(direction) {
					result.stopReason = "byte_budget"
					stopping = true
				}
				break
			}
			activeMS += snapshot.activeTimeMS
			speed, ok := aggregator.add(snapshot)
			if !ok {
				publishInstrumentation(elapsed)
				break
			}
			currentSpeed, hasSpeed = speed, true
			publishInstrumentation(elapsed)
			publishProgress()
			if outputErr != nil {
				result.failure = &exitError{code: 6, err: outputErr}
				result.stopReason = "error"
				stopping = true
				break
			}
			if stableStop(history, speed, elapsed, elapsed, r.cfg.MinDuration) {
				result.stopReason = "stable"
				result.stable = true
				stopping = true
				break
			}
			history = append(history, speed)
			if r.budget.actualExhausted(direction) {
				result.stopReason = "byte_budget"
				stopping = true
				break
			}
			desired := desiredConnections(speed, currentDesired, r.cfg.MaxConnections)
			currentDesired = desired
			for currentActive < desired {
				startWorker(currentActive)
				currentActive++
			}
			result.workers = currentActive
		}
	}

	cancel()
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	draining := true
	for draining {
		select {
		case value := <-intervals:
			builder.publish(value)
		case <-done:
			draining = false
		}
	}
	for {
		select {
		case value := <-intervals:
			builder.publish(value)
		default:
			goto drained
		}
	}

drained:
	if snapshot, ok := builder.snapshotThrough(true); ok {
		activeMS += snapshot.activeTimeMS
		if speed, valid := aggregator.add(snapshot); valid {
			currentSpeed, hasSpeed = speed, true
		}
	}
	result.bitsPerSecond = currentSpeed
	result.hasSpeed = hasSpeed
	result.activeMS = activeMS
	return result
}

func (r *runner) transferWorker(ctx context.Context, attemptStart time.Time, direction budgetDirection, phase string, workerID int, stats *phaseStats, sizer *requestSizer, sizerMu *sync.Mutex, intervals chan<- interval, failures chan<- workerFailure, budgetSignal chan<- struct{}, sequence *uint64, sequenceMu *sync.Mutex, activeWorkers *atomic.Int64) {
	requester := &requester{transport: r.transport}
	hadProgress := false
	var lastEnd time.Duration
	for ctx.Err() == nil {
		if r.budget.actualExhausted(direction) {
			signalBudget(budgetSignal)
			return
		}
		target, acquireErr := r.selector.acquire(ctx)
		if acquireErr != nil {
			select {
			case failures <- workerFailure{err: acquireErr}:
			case <-ctx.Done():
			}
			return
		}
		sizerMu.Lock()
		plan := sizer.next(target, int(activeWorkers.Load()), r.cfg.MaxConnections, true)
		sizerMu.Unlock()
		reserved := r.budget.reserve(direction, plan.size)
		if reserved == 0 {
			if r.budget.actualExhausted(direction) {
				signalBudget(budgetSignal)
				return
			}
			if !waitContext(ctx, 10*time.Millisecond) {
				return
			}
			continue
		}
		if reserved != plan.size {
			stats.addError(phase, &target, errBudgetTruncated)
			plan.size = reserved
			plan.upper = reserved - 1
			plan.whole = false
		}
		stats.startedRequest()
		r.dashboard.startRequest()
		sequenceMu.Lock()
		localSequence := *sequence
		*sequence = *sequence + 1
		sequenceMu.Unlock()
		progress := func(requestStart, observedAt time.Time, count int64) {
			if count <= 0 {
				return
			}
			r.dashboard.observeTransfer(direction, count)
			hadProgress = true
			start := max(requestStart.Sub(attemptStart), lastEnd)
			end := max(observedAt.Sub(attemptStart), start+time.Nanosecond)
			lastEnd = end
			intervals <- interval{workerID: workerID, sequence: localSequence, start: start, end: end, bytes: float64(count)}
		}
		var observation transferObservation
		var err error
		if direction == budgetDownload {
			observation, err = requester.download(ctx, target, plan, progress)
		} else {
			observation, err = requester.upload(ctx, target, plan, progress)
		}
		r.budget.settle(direction, reserved, observation.bytes, observation.control)
		if err != nil && ctx.Err() != nil {
			err = errRequestStopped
		}
		stats.completeRequest(observation, err)
		if errors.Is(err, errRequestStopped) {
			return
		}
		if err == nil {
			sizerMu.Lock()
			sizer.complete(target)
			sizerMu.Unlock()
		} else {
			r.selector.fail(target, err)
			stats.addError(phase, &target, err)
			if isRefusal(err) || !hadProgress {
				select {
				case failures <- workerFailure{err: err}:
				case <-ctx.Done():
				}
				return
			}
			if !waitContext(ctx, 150*time.Millisecond) {
				return
			}
		}
		if observation.bytes == 0 && !waitContext(ctx, 150*time.Millisecond) {
			return
		}
	}
}

func signalBudget(signal chan<- struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func isRefusal(err error) bool {
	var status *httpStatusError
	return errors.As(err, &status) && status.refusal()
}

func isOutputError(err error) bool {
	var exit *exitError
	return errors.As(err, &exit) && exit.code == 6
}
