package cloudflare

import (
	"math"

	"github.com/mihakralj/vyview/internal/speedtest/output"
)

type instrumentationSink interface {
	Snapshot(output.Instrumentation)
}

// snapshotInstrumentation captures only common dashboard measurements. Provider
// credentials, targets, metadata, and error messages deliberately stay out of it.
func (r *Runner) snapshotInstrumentation(phase string) {
	r.snapshotInstrumentationState(phase, "", "")
}

func (r *Runner) snapshotInstrumentationState(phase, status, stopReason string) {
	if r.instrumentation == nil {
		return
	}
	r.resultMu.Lock()
	defer r.resultMu.Unlock()
	if r.result == nil {
		return
	}

	if status == "" {
		status = instrumentationStatus(r.result.Status)
	}
	if stopReason == "" {
		stopReason = instrumentationStopReason(r.stopReason)
		if status != output.StatusRunning {
			stopReason = instrumentationStopReason(r.result.Stop.Reason)
		}
	}
	downloadBytes := r.result.Budgets.ObservedDownloadPayloadBytes
	uploadBytes := r.result.Budgets.ObservedUploadPayloadBytes
	requests := r.instrumentationRequestCount.Load()
	snapshot := output.Instrumentation{
		Phase:         phase,
		Status:        status,
		StopReason:    stopReason,
		DownloadBytes: &downloadBytes,
		UploadBytes:   &uploadBytes,
		Requests:      &requests,
	}
	if r.instrumentationWorkers > 0 {
		workers := r.instrumentationWorkers
		snapshot.Workers = &workers
	}
	if progress, ok := r.instrumentationProgress(); ok {
		snapshot.Progress = &progress
	}

	// Current rates use the latest usable payload measurement in each direction;
	// latency uses the latest usable ping, including loaded-latency side probes.
	// Jitter comes from the idle pings only, matching the summary.
	var idlePings []float64
	for index := range r.result.Samples {
		sample := &r.result.Samples[index]
		if sample.Direction == Latency && !sample.Loaded && sample.DiscardReason == "" && finiteMetric(sample.PingMS) {
			idlePings = append(idlePings, *sample.PingMS)
		}
	}
	if value, ok := jitter(idlePings); ok {
		snapshot.JitterMS = floatPointer(value)
	}
	for index := len(r.result.Samples) - 1; index >= 0; index-- {
		sample := &r.result.Samples[index]
		if sample.DiscardReason != "" {
			continue
		}
		if snapshot.LatencyMS == nil && finiteMetric(sample.PingMS) {
			snapshot.LatencyMS = floatPointer(*sample.PingMS)
		}
		if !sample.Loaded && finiteMetric(sample.PayloadBPS) {
			switch sample.Direction {
			case Download:
				if snapshot.DownloadBPS == nil {
					snapshot.DownloadBPS = floatPointer(*sample.PayloadBPS)
				}
			case Upload:
				if snapshot.UploadBPS == nil {
					snapshot.UploadBPS = floatPointer(*sample.PayloadBPS)
				}
			}
		}
		if snapshot.LatencyMS != nil && snapshot.DownloadBPS != nil && snapshot.UploadBPS != nil {
			break
		}
	}
	if status == output.StatusComplete || status == output.StatusPartial {
		summary, _ := summarize(r.result.Samples, !r.cfg.UploadOnly, !r.cfg.DownloadOnly, 0)
		snapshot.DownloadBPS, snapshot.UploadBPS = nil, nil
		if summary.Download != nil {
			snapshot.DownloadBPS = summary.Download.PayloadP90BPS
		}
		if summary.Upload != nil {
			snapshot.UploadBPS = summary.Upload.PayloadP90BPS
		}
		snapshot.LatencyMS = summary.Latency.P50MS
	}
	if stopReason == "rate_limited" {
		snapshot.Status = output.StatusError
		snapshot.DownloadBPS, snapshot.UploadBPS = nil, nil
	}
	r.instrumentation.Snapshot(snapshot)
}

func instrumentationStatus(status string) string {
	switch status {
	case "", output.StatusRunning:
		return output.StatusRunning
	case output.StatusComplete, "completed":
		return output.StatusComplete
	case output.StatusPartial:
		return output.StatusPartial
	default:
		return output.StatusError
	}
}

func instrumentationStopReason(reason string) string {
	switch reason {
	case "cancelled", "interrupted", output.StopReasonCanceled:
		return output.StopReasonCanceled
	case "max_duration", "request_timeout", output.StopReasonTimeout:
		return output.StopReasonTimeout
	case output.StopReasonOutputError:
		return output.StopReasonOutputError
	case output.StopReasonRenderFailed:
		return output.StopReasonRenderFailed
	case "error", "failed", output.StopReasonMeasurementError:
		return output.StopReasonMeasurementError
	default:
		return reason
	}
}

func finiteMetric(value *float64) bool {
	return value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0)
}

func (r *Runner) instrumentationProgress() (float64, bool) {
	if r.plannedSamples == 0 {
		return 0, false
	}
	if instrumentationStatus(r.result.Status) == output.StatusComplete {
		return 1, true
	}
	progress := float64(len(r.completedSamples)) / float64(r.plannedSamples)
	return min(progress, 1), true
}
