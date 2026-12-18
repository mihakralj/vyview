package waveform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errMaxTotalBytes = errors.New("maximum total payload bytes reached")
	errBodyStalled   = errors.New("response body made no progress before request timeout")
)

// transferStatusError is a throughput response outside 2xx. Its body is not
// payload, so the transfer counts as failed rather than as throughput.
type transferStatusError int

func (e transferStatusError) Error() string {
	return fmt.Sprintf("transfer response HTTP status %d (expected 2xx)", int(e))
}

func classifyError(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, errMaxTotalBytes):
		return "max_total_bytes"
	case errors.Is(err, errBodyStalled):
		return "request_timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "request_timeout"
	}
	var transferStatus transferStatusError
	if errors.As(err, &transferStatus) {
		if transferStatus == http.StatusTooManyRequests {
			return "rate_limited"
		}
		return "http_status"
	}
	var statusError latencyStatusError
	if errors.As(err, &statusError) {
		return "http_status"
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "request_timeout"
	}
	return "request_failed"
}

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

type stallWatchdog struct {
	stalled  atomic.Bool
	activity chan struct{}
	done     chan struct{}
	exited   chan struct{}
	stopOnce sync.Once
}

func startStallWatchdog(ctx context.Context, cancel context.CancelFunc, timeout time.Duration) *stallWatchdog {
	w := &stallWatchdog{
		activity: make(chan struct{}, 1),
		done:     make(chan struct{}),
		exited:   make(chan struct{}),
	}
	if timeout <= 0 {
		close(w.exited)
		return w
	}
	go func() {
		defer close(w.exited)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case <-w.activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			case <-timer.C:
				w.stalled.Store(true)
				cancel()
				return
			case <-ctx.Done():
				return
			case <-w.done:
				return
			}
		}
	}()
	return w
}

func (w *stallWatchdog) Reset() {
	select {
	case w.activity <- struct{}{}:
	default:
	}
}

func (w *stallWatchdog) Stop() {
	w.stopOnce.Do(func() { close(w.done) })
	<-w.exited
}

func (w *stallWatchdog) Stalled() bool {
	return w.stalled.Load()
}

// drainResponse fully reads and closes a response. A stall watchdog resets
// after each successful read while the parent context supplies global
// cancellation and wall-clock limits.
func drainResponse(ctx context.Context, cancel context.CancelFunc, response *http.Response, timeout time.Duration, budget *byteBudget) (int64, error) {
	if response == nil || response.Body == nil {
		return 0, fmt.Errorf("missing response body")
	}
	defer func() { _ = response.Body.Close() }()

	watchdog := startStallWatchdog(ctx, cancel, timeout)
	defer watchdog.Stop()

	buffer := make([]byte, 32*1024)
	var total int64
	for {
		readBuffer, commit, budgetErr := budget.prepareRead(ctx, download, buffer)
		if budgetErr != nil {
			if watchdog.Stalled() && !errors.Is(budgetErr, errMaxTotalBytes) {
				return total, errBodyStalled
			}
			return total, budgetErr
		}
		n, err := response.Body.Read(readBuffer)
		total += int64(n)
		if budgetErr := commit(n); budgetErr != nil {
			return total, budgetErr
		}
		if n > 0 {
			watchdog.Reset()
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			if watchdog.Stalled() {
				return total, errBodyStalled
			}
			return total, err
		}
	}
}
