package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/output"
)

const (
	// One HTTP/1.1 stream to speed.cloudflare.com tops out far below a
	// multi-gigabit link, so the load runs over separate connections.
	capacityConnections = MaxParallel
	// The window bounds volume: speed.cloudflare.com refuses large downloads
	// for about an hour after several gigabytes in a burst.
	capacityWindow     = 6 * time.Second
	capacityIdleProbes = 20
	// Short requests keep the uncredited in-flight upload at the window end
	// small; each request also costs one round trip.
	capacityRequestTarget = 250 * time.Millisecond
)

// capacitySizes are request sizes from the service's own schedule; it
// answers some other sizes, such as 16 MB and 100 MB, with HTTP 403.
var capacitySizes = []uint64{1_000_000, 10_000_000, 25_000_000}

// nextCapacitySize picks the largest listed size that the connection's last
// rate moves within the request target.
func nextCapacitySize(bytesPerSecond float64) uint64 {
	size := capacitySizes[0]
	for _, candidate := range capacitySizes {
		if float64(candidate) <= bytesPerSecond*capacityRequestTarget.Seconds() {
			size = candidate
		}
	}
	return size
}

// measureCapacity measures idle latency, then download and upload goodput as
// the bytes all connections move inside one fixed window per direction.
func measureCapacity(ctx context.Context, t *transport, sink output.Sink, window time.Duration) (err error) {
	snapshot := output.Instrumentation{Phase: output.PhaseLatency, Status: output.StatusRunning}
	emit := func() {
		if sink != nil {
			sink.Snapshot(snapshot)
		}
	}
	defer func() {
		snapshot.Phase, snapshot.Status, snapshot.Workers = output.PhaseComplete, output.StatusComplete, nil
		if err != nil {
			snapshot.Phase, snapshot.Status = output.PhaseError, output.StatusError
			snapshot.DownloadBPS, snapshot.UploadBPS = nil, nil
			snapshot.StopReason = capacityStopReason(ctx, err)
		}
		emit()
	}()
	emit()

	var pings []float64
	var requests uint64
	for range capacityIdleProbes + 1 {
		sample, probeErr := t.single(ctx, Latency, 0, "")
		requests++
		if probeErr == nil {
			probeErr = finalizeSample(&sample, t.cfg.EstimatedServer, 0)
		}
		if probeErr != nil {
			return probeErr
		}
		// The first probe also opens the connection.
		if requests > 1 {
			pings = append(pings, *sample.PingMS)
		}
	}
	median, _ := percentile(pings, 0.5)
	spread, _ := jitter(pings)
	snapshot.LatencyMS, snapshot.JitterMS = floatPointer(median), floatPointer(spread)
	snapshot.Requests = &requests

	for _, direction := range []Direction{Download, Upload} {
		snapshot.Phase = string(direction)
		workers := capacityConnections
		snapshot.Workers = &workers
		var moved uint64
		if direction == Download {
			snapshot.DownloadBytes = &moved
		} else {
			snapshot.UploadBytes = &moved
		}
		emit()
		base := requests
		credited, total, count, directionErr := t.capacityDirection(ctx, direction, window, func(bytes, count uint64) {
			moved, requests = bytes, base+count
			emit()
		})
		moved, requests = total, base+count
		if directionErr != nil {
			return directionErr
		}
		if credited == 0 {
			return fmt.Errorf("%s moved no complete payload in %s", direction, window)
		}
		rate := floatPointer(float64(credited) * 8 / window.Seconds())
		if direction == Download {
			snapshot.DownloadBPS = rate
		} else {
			snapshot.UploadBPS = rate
		}
		emit()
	}
	return nil
}

func capacityStopReason(ctx context.Context, err error) string {
	var httpError *HTTPError
	switch {
	case errors.As(err, &httpError) && httpError.Status == http.StatusTooManyRequests:
		return "rate_limited"
	case errors.As(err, &httpError) && httpError.Status == http.StatusForbidden:
		return "refused"
	case errors.Is(err, errLocalByteBudget):
		return "local_byte_budget"
	case ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded):
		return output.StopReasonTimeout
	case ctx.Err() != nil:
		return output.StopReasonCanceled
	default:
		return output.StopReasonMeasurementError
	}
}

// capacityDirection loads one direction for window over separate
// connections. Download credit is every payload byte read inside the window;
// upload credit is every payload the server acknowledged inside it. Requests
// still in flight at the end are canceled, never credited, and the
// denominator is the whole window, including connection setup.
func (t *transport) capacityDirection(parent context.Context, direction Direction, window time.Duration, progress func(bytes, requests uint64)) (credited, total, requests uint64, err error) {
	until := time.Now().Add(window)
	ctx, cancel := context.WithDeadline(parent, until)
	defer cancel()
	var creditedBytes, totalBytes, requestCount atomic.Uint64
	done := make(chan error, capacityConnections)
	for range capacityConnections {
		go func() {
			size := capacitySizes[0]
			for ctx.Err() == nil {
				if reserveErr := t.ledger.reserve(size, 1); reserveErr != nil {
					done <- reserveErr
					return
				}
				requestCount.Add(1)
				started := time.Now()
				requestErr := t.capacityRequest(ctx, direction, size, until, &creditedBytes, &totalBytes)
				if requestErr != nil {
					if ctx.Err() != nil && parent.Err() == nil {
						requestErr = nil
					}
					done <- requestErr
					return
				}
				size = nextCapacitySize(float64(size) / time.Since(started).Seconds())
			}
			done <- nil
		}()
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for remaining := capacityConnections; remaining > 0; {
		select {
		case workerErr := <-done:
			remaining--
			if workerErr != nil && err == nil {
				err = workerErr
				cancel()
			}
		case <-tick.C:
			progress(totalBytes.Load(), requestCount.Load())
		}
	}
	if parentErr := parent.Err(); parentErr != nil && err == nil {
		err = parentErr
	}
	return creditedBytes.Load(), totalBytes.Load(), requestCount.Load(), err
}

func (t *transport) capacityRequest(ctx context.Context, direction Direction, size uint64, until time.Time, credited, total *atomic.Uint64) error {
	target, err := url.Parse(t.targets[0])
	if err != nil {
		return err
	}
	target.RawQuery = url.Values{"bytes": {strconv.FormatUint(size, 10)}}.Encode()
	method := http.MethodGet
	var body *countingReader
	target.Path = "/__down"
	if direction == Upload {
		if size > math.MaxInt64 {
			return errors.New("upload size exceeds limit")
		}
		method, target.Path = http.MethodPost, "/__up"
		body = &countingReader{reader: io.LimitReader(zeroReader{}, int64(size))}
	}
	var reader io.Reader
	if body != nil {
		reader = body
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = int64(size) //nolint:gosec // G115: size <= math.MaxInt64 verified above
	}
	resp, err := t.client.Do(req)
	if body != nil {
		defer func() { total.Add(body.consumed.Load()) }()
	}
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		return &HTTPError{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
	}
	if body != nil {
		if _, err := io.CopyN(io.Discard, resp.Body, int64(maxUploadResponseBytes)); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if consumed := body.consumed.Load(); consumed != size {
			return &BodyError{Kind: "short", Expected: size, Observed: consumed, Upload: true}
		}
		if time.Now().Before(until) {
			credited.Add(size)
		}
		return nil
	}
	if mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mediaType != "application/octet-stream" {
		return errors.New("download response Content-Type must be application/octet-stream")
	}
	buffer := make([]byte, 64<<10)
	var observed uint64
	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			observed += uint64(n)
			total.Add(uint64(n))
			if time.Now().Before(until) {
				credited.Add(uint64(n))
			}
		}
		if observed > size {
			return &BodyError{Kind: "overlong", Expected: size, Observed: observed}
		}
		if errors.Is(readErr, io.EOF) {
			if observed != size {
				return &BodyError{Kind: "short", Expected: size, Observed: observed}
			}
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
