package fastly

import (
	"math"
	"sort"
	"time"
)

func correctedLatency(elapsed time.Duration, appMS float64) float64 {
	corrected := float64(elapsed)/float64(time.Millisecond) - appMS
	if corrected < 0 || math.IsNaN(corrected) {
		return 0
	}
	return corrected
}

func correctedDuration(elapsed time.Duration, appMS float64) time.Duration {
	if elapsed <= time.Nanosecond {
		return time.Nanosecond
	}
	if math.IsNaN(appMS) || appMS <= 0 {
		return elapsed
	}
	appNS := appMS * 1e6
	if appNS >= float64(elapsed) {
		return time.Nanosecond
	}
	corrected := elapsed - time.Duration(appNS)
	if corrected < time.Nanosecond {
		return time.Nanosecond
	}
	return corrected
}

func throughputMbps(bytes uint64, elapsed time.Duration, appMS float64) float64 {
	seconds := correctedDuration(elapsed, appMS).Seconds()
	return float64(bytes) * 8 / seconds / 1_000_000
}

func floatPointer(value float64) *float64 {
	return &value
}

// percentile implements the pinned linearly interpolated percentile. Empty,
// NaN, or infinite inputs are unavailable rather than numeric zero.
func percentile(values []float64, p float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sorted := append([]float64(nil), values...)
	for _, value := range sorted {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
	}
	sort.Float64s(sorted)
	rank := p / 100 * float64(len(sorted)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	fraction := rank - float64(lo)
	return floatPointer(sorted[lo] + fraction*(sorted[hi]-sorted[lo]))
}

func latencySummary(values []float64) *LatencySummary {
	if len(values) == 0 {
		return nil
	}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
	}
	minimum := values[0]
	total := 0.0
	jitterTotal := 0.0
	for index, value := range values {
		if value < minimum {
			minimum = value
		}
		total += value
		if index > 0 {
			jitterTotal += math.Abs(value - values[index-1]) //nolint:gosec // G602: guarded by index > 0
		}
	}
	median := percentile(values, 50)
	if median == nil {
		return nil
	}
	jitter := 0.0
	if len(values) > 1 {
		jitter = jitterTotal / float64(len(values)-1)
	}
	return &LatencySummary{
		Min:    minimum,
		Avg:    total / float64(len(values)),
		Median: *median,
		Jitter: jitter,
	}
}

func activeBudgetExceeded(active time.Duration) bool {
	return active > activeTimeBudget
}

func failureBudgetExceeded(maxFailures, failures int) bool {
	if maxFailures == 0 {
		return failures >= 1
	}
	return failures >= maxFailures
}
