package cloudflare

import (
	"math"
	"sort"
)

func percentile(values []float64, fraction float64) (float64, bool) {
	if len(values) == 0 || fraction < 0 || fraction > 1 || math.IsNaN(fraction) {
		return 0, false
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	h := float64(len(sorted)-1) * fraction
	floor := math.Floor(h)
	ceil := math.Ceil(h)
	lower := sorted[int(floor)]
	if floor == ceil {
		return lower, true
	}
	return lower + (sorted[int(ceil)]-lower)*(h-floor), true
}

func jitter(values []float64) (float64, bool) {
	if len(values) < 2 {
		return 0, false
	}
	var total float64
	for index := 1; index < len(values); index++ {
		total += math.Abs(values[index] - values[index-1])
	}
	return total / float64(len(values)-1), true
}

func usableTransfer(sample Sample) bool {
	return sample.DiscardReason == "" && sample.DurationMS != nil && *sample.DurationMS >= 10 &&
		!math.IsNaN(*sample.DurationMS) && !math.IsInf(*sample.DurationMS, 0)
}

func directionSummary(samples []Sample) DirectionSummary {
	var payload, adjusted []float64
	for _, sample := range samples {
		if !usableTransfer(sample) {
			continue
		}
		if sample.PayloadBPS != nil && *sample.PayloadBPS > 0 && !math.IsNaN(*sample.PayloadBPS) && !math.IsInf(*sample.PayloadBPS, 0) {
			payload = append(payload, *sample.PayloadBPS)
		}
		if sample.BrowserLikeAdjustedBPS != nil && *sample.BrowserLikeAdjustedBPS > 0 && !math.IsNaN(*sample.BrowserLikeAdjustedBPS) && !math.IsInf(*sample.BrowserLikeAdjustedBPS, 0) {
			adjusted = append(adjusted, *sample.BrowserLikeAdjustedBPS)
		}
	}
	summary := DirectionSummary{SampleCount: len(adjusted)}
	if value, ok := percentile(payload, 0.9); ok {
		summary.PayloadP90BPS = floatPointer(value)
	}
	if value, ok := percentile(adjusted, 0.9); ok {
		summary.BrowserLikeAdjustedP90BPS = floatPointer(value)
	}
	return summary
}

type loadedBucket struct {
	bytes    uint64
	parallel int
	minimum  float64
	pings    []float64
}

// loadedLatency sorts total-byte buckets, excludes buckets below 250ms,
// flattens settled side probes in bucket order, and retains the latest 20.
func loadedLatency(samples []Sample, direction Direction) []float64 {
	buckets := make(map[[2]uint64]*loadedBucket)
	for _, sample := range samples {
		if sample.Direction != direction {
			continue
		}
		if sample.Loaded {
			key := [2]uint64{sample.BucketBytes, uint64(max(sample.BucketParallel, 0))}
			bucket := buckets[key]
			if bucket == nil {
				bucket = &loadedBucket{bytes: sample.BucketBytes, parallel: sample.BucketParallel, minimum: math.Inf(1)}
				buckets[key] = bucket
			}
			if sample.DiscardReason == "" && sample.PingMS != nil {
				bucket.pings = append(bucket.pings, *sample.PingMS)
			}
			continue
		}
		if sample.DiscardReason != "" || sample.DurationMS == nil || math.IsNaN(*sample.DurationMS) || math.IsInf(*sample.DurationMS, 0) {
			continue
		}
		key := [2]uint64{sample.Bytes, uint64(max(sample.Parallel, 0))}
		bucket := buckets[key]
		if bucket == nil {
			bucket = &loadedBucket{bytes: sample.Bytes, parallel: sample.Parallel, minimum: math.Inf(1)}
			buckets[key] = bucket
		}
		bucket.minimum = math.Min(bucket.minimum, *sample.DurationMS)
	}
	ordered := make([]*loadedBucket, 0, len(buckets))
	for _, bucket := range buckets {
		if !math.IsInf(bucket.minimum, 1) && bucket.minimum >= 250 && len(bucket.pings) > 0 {
			ordered = append(ordered, bucket)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].bytes == ordered[j].bytes {
			return ordered[i].parallel < ordered[j].parallel
		}
		return ordered[i].bytes < ordered[j].bytes
	})
	pings := make([]float64, 0)
	for _, bucket := range ordered {
		pings = append(pings, bucket.pings...)
	}
	if len(pings) > 20 {
		pings = append([]float64(nil), pings[len(pings)-20:]...)
	}
	return pings
}

func summarize(samples []Sample, includeDownload, includeUpload bool, durationMS float64) (Summary, RawSampleSummary) {
	raw := RawSampleSummary{
		IdlePingMS:           make([]float64, 0),
		Download:             make([]Sample, 0),
		Upload:               make([]Sample, 0),
		LoadedDownloadPingMS: make([]float64, 0),
		LoadedUploadPingMS:   make([]float64, 0),
	}
	for _, sample := range samples {
		if sample.Loaded {
			continue
		}
		switch sample.Direction {
		case Latency:
			if sample.DiscardReason == "" && sample.PingMS != nil {
				raw.IdlePingMS = append(raw.IdlePingMS, *sample.PingMS)
			}
		case Download:
			raw.Download = append(raw.Download, sample)
		case Upload:
			raw.Upload = append(raw.Upload, sample)
		}
	}
	summary := Summary{TotalDurationMS: durationMS}
	if value, ok := percentile(raw.IdlePingMS, 0.5); ok {
		summary.Latency.P50MS = floatPointer(value)
	}
	if value, ok := jitter(raw.IdlePingMS); ok {
		summary.Latency.JitterMS = floatPointer(value)
	}
	summary.Latency.SampleCount = len(raw.IdlePingMS)
	if includeDownload {
		direction := directionSummary(raw.Download)
		raw.LoadedDownloadPingMS = loadedLatency(samples, Download)
		if value, ok := percentile(raw.LoadedDownloadPingMS, 0.5); ok {
			direction.LoadedP50MS = floatPointer(value)
		}
		if value, ok := jitter(raw.LoadedDownloadPingMS); ok {
			direction.LoadedJitterMS = floatPointer(value)
		}
		summary.Download = &direction
	}
	if includeUpload {
		direction := directionSummary(raw.Upload)
		raw.LoadedUploadPingMS = loadedLatency(samples, Upload)
		if value, ok := percentile(raw.LoadedUploadPingMS, 0.5); ok {
			direction.LoadedP50MS = floatPointer(value)
		}
		if value, ok := jitter(raw.LoadedUploadPingMS); ok {
			direction.LoadedJitterMS = floatPointer(value)
		}
		summary.Upload = &direction
	}
	summary.LoadedLatencyIncreaseMS = loadedLatencyIncrease(summary)
	return summary, raw
}

func loadedLatencyIncrease(summary Summary) *float64 {
	if summary.Latency.P50MS == nil || *summary.Latency.P50MS == 0 {
		return nil
	}
	var loaded []float64
	if summary.Download != nil && summary.Download.LoadedP50MS != nil && *summary.Download.LoadedP50MS != 0 {
		loaded = append(loaded, *summary.Download.LoadedP50MS)
	}
	if summary.Upload != nil && summary.Upload.LoadedP50MS != nil && *summary.Upload.LoadedP50MS != 0 {
		loaded = append(loaded, *summary.Upload.LoadedP50MS)
	}
	if len(loaded) == 0 {
		return nil
	}
	maximum := loaded[0]
	for _, value := range loaded[1:] {
		maximum = math.Max(maximum, value)
	}
	return floatPointer(maximum - *summary.Latency.P50MS)
}

func roundShouldStop(samples []Sample) bool {
	minimum := math.Inf(1)
	found := false
	for _, sample := range samples {
		if sample.DiscardReason != "" || sample.DurationMS == nil || math.IsNaN(*sample.DurationMS) || math.IsInf(*sample.DurationMS, 0) {
			continue
		}
		found = true
		minimum = math.Min(minimum, *sample.DurationMS)
	}
	return found && minimum > 1000
}
