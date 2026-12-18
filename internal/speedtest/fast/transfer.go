package fast

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	// non-cryptographic speedtest payload/jitter
	"math/rand" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

type httpStatusError struct {
	Status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("target returned HTTP %d", e.Status)
}

func (e *httpStatusError) refusal() bool {
	return e.Status == http.StatusForbidden || e.Status == http.StatusTooManyRequests
}

var errOverlongResponse = errors.New("download response exceeds requested inclusive range")

type transferObservation struct {
	bytes        int64
	acknowledged int64
	control      int64
	httpVersion  string
	ipVersion    string
}

type requester struct {
	transport *httpTransport
}

func (r *requester) download(ctx context.Context, target Target, plan requestPlan, onProgress func(time.Time, time.Time, int64)) (transferObservation, error) {
	address, err := rangeURL(target, plan.upper)
	if plan.whole {
		address, err = wholeURL(target)
	}
	if err != nil {
		return transferObservation{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return transferObservation{}, errors.New("construct download request failed")
	}
	request.Header.Set("User-Agent", r.transport.userAgent())
	started := time.Now()
	response, err := r.transport.do(ctx, request)
	if err != nil {
		return transferObservation{}, fmt.Errorf("%s download failed: %w", safeTargetName(target), err)
	}
	defer response.close()
	observation := transferObservation{httpVersion: response.Proto, ipVersion: addressFamily(response.remoteAddr)}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNotModified {
		observation.control, _ = drainResponse(response)
		return observation, &httpStatusError{Status: response.StatusCode}
	}
	defer func() { _ = response.Body.Close() }()
	expectedBytes := int64(0)
	if response.StatusCode == http.StatusOK {
		expectedBytes = plan.upper + 1
		if plan.whole {
			expectedBytes = maxObjectSize
		}
	}
	// Read at most one byte beyond the expected response. This detects an
	// overlong/chunked response without allowing an unbounded body into the
	// measurement or its byte accounting.
	reader := io.LimitReader(response.Body, expectedBytes+1)
	buffer := make([]byte, 32*1024)
	for {
		count, readErr := reader.Read(buffer)
		if count > 0 {
			response.watchdog.progress()
			remaining := expectedBytes - observation.bytes
			observation.bytes += int64(count)
			if onProgress != nil && remaining > 0 {
				onProgress(started, time.Now(), minInt64(int64(count), remaining))
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			if ctx.Err() != nil {
				return observation, ctx.Err()
			}
			if response.watchdog.timedOut.Load() || errors.Is(readErr, context.DeadlineExceeded) {
				return observation, errRequestTimeout
			}
			if errors.Is(readErr, io.ErrUnexpectedEOF) {
				return observation, io.ErrUnexpectedEOF
			}
			return observation, errors.New("download body ended with a transport error")
		}
	}
	if ctx.Err() != nil {
		return observation, ctx.Err()
	}
	if observation.bytes > expectedBytes {
		return observation, errOverlongResponse
	}
	if observation.bytes < expectedBytes {
		return observation, io.ErrUnexpectedEOF
	}
	return observation, nil
}

func (r *requester) upload(ctx context.Context, target Target, plan requestPlan, onProgress func(time.Time, time.Time, int64)) (transferObservation, error) {
	address, err := rangeURL(target, plan.upper)
	if plan.whole {
		address, err = wholeURL(target)
	}
	if err != nil {
		return transferObservation{}, err
	}
	started := time.Now()
	body, err := newUploadBody(plan.size, func(count int64) {
		if onProgress != nil && count > 0 {
			onProgress(started, time.Now(), count)
		}
	})
	if err != nil {
		return transferObservation{}, errors.New("initialize upload randomness failed")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, body)
	if err != nil {
		return transferObservation{}, errors.New("construct upload request failed")
	}
	request.ContentLength = plan.size
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("User-Agent", r.transport.userAgent())
	response, err := r.transport.do(ctx, request)
	observation := transferObservation{bytes: body.observed()}
	if err != nil {
		return observation, fmt.Errorf("%s upload failed: %w", safeTargetName(target), err)
	}
	defer response.close()
	observation.httpVersion = response.Proto
	observation.ipVersion = addressFamily(response.remoteAddr)
	if response.StatusCode < 200 || response.StatusCode > 299 && response.StatusCode != http.StatusNotModified {
		observation.control, _ = drainResponse(response)
		observation.bytes = body.observed()
		return observation, &httpStatusError{Status: response.StatusCode}
	}
	observation.control, err = drainResponse(response)
	observation.bytes = body.observed()
	if err != nil {
		return observation, err
	}
	if observation.bytes != plan.size {
		return observation, io.ErrUnexpectedEOF
	}
	observation.acknowledged = plan.size
	return observation, nil
}

type probeObservation struct {
	milliseconds float64
	control      int64
	httpVersion  string
	ipVersion    string
	reused       bool
}

func (r *requester) probe(ctx context.Context, target Target, controlLimit int64) (probeObservation, error) {
	address, err := rangeURL(target, 0)
	if err != nil {
		return probeObservation{}, err
	}
	var traceMu sync.Mutex
	var wroteRequest, firstResponseByte time.Time
	reused := false
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			traceMu.Lock()
			reused = info.Reused
			traceMu.Unlock()
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			traceMu.Lock()
			wroteRequest = time.Now()
			traceMu.Unlock()
		},
		GotFirstResponseByte: func() {
			traceMu.Lock()
			firstResponseByte = time.Now()
			traceMu.Unlock()
		},
	}
	requestContext := httptrace.WithClientTrace(ctx, trace)
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, address, http.NoBody)
	if err != nil {
		return probeObservation{}, errors.New("construct latency request failed")
	}
	request.ContentLength = 0
	request.Header.Set("User-Agent", r.transport.userAgent())
	response, err := r.transport.do(requestContext, request)
	if err != nil {
		return probeObservation{}, fmt.Errorf("%s latency probe failed: %w", safeTargetName(target), err)
	}
	defer response.close()
	observation := probeObservation{httpVersion: response.Proto, ipVersion: addressFamily(response.remoteAddr)}
	if response.StatusCode < 200 || response.StatusCode > 299 && response.StatusCode != http.StatusNotModified {
		observation.control, _ = drainResponseLimit(response, controlLimit)
		return observation, &httpStatusError{Status: response.StatusCode}
	}
	observation.control, err = drainResponseLimit(response, controlLimit)
	if err != nil {
		return observation, err
	}
	traceMu.Lock()
	wrote, first := wroteRequest, firstResponseByte
	observation.reused = reused
	traceMu.Unlock()
	if wrote.IsZero() || first.IsZero() || first.Before(wrote) {
		return observation, errors.New("latency trace lacks WroteRequest or GotFirstResponseByte")
	}
	// This is direct request-written-to-first-response-byte time. It is never
	// divided by two or replaced with a guessed round-trip fallback.
	observation.milliseconds = float64(first.Sub(wrote)) / float64(time.Millisecond)
	return observation, nil
}

func addressFamily(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return ""
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return ""
	}
	if ip.To4() != nil {
		return "IPv4"
	}
	return "IPv6"
}

type uploadBody struct {
	random        *rand.Rand
	remaining     int64
	observedBytes atomic.Int64
	onRead        func(int64)

	mu       sync.Mutex
	watchdog *requestWatchdog
}

func newUploadBody(size int64, onRead func(int64)) (*uploadBody, error) {
	var seed [8]byte
	if _, err := io.ReadFull(cryptorand.Reader, seed[:]); err != nil {
		return nil, err
	}
	return newUploadBodyWithSeed(size, int64(binary.LittleEndian.Uint64(seed[:])&(1<<63-1)), onRead), nil
}

func newUploadBodyWithSeed(size int64, seed int64, onRead func(int64)) *uploadBody {
	return &uploadBody{random: rand.New(rand.NewSource(seed)), remaining: size, onRead: onRead} //nolint:gosec // G404: non-cryptographic speedtest upload filler bytes
}

func (b *uploadBody) Read(buffer []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(buffer)) > b.remaining {
		buffer = buffer[:b.remaining]
	}
	count, err := b.random.Read(buffer)
	if count > 0 {
		b.remaining -= int64(count)
		b.observedBytes.Add(int64(count))
		if b.onRead != nil {
			b.onRead(int64(count))
		}
		b.mu.Lock()
		watchdog := b.watchdog
		b.mu.Unlock()
		if watchdog != nil {
			watchdog.progress()
		}
	}
	return count, err
}

func (b *uploadBody) Close() error { return nil }

func (b *uploadBody) observed() int64 { return b.observedBytes.Load() }

func (b *uploadBody) setWatchdog(watchdog *requestWatchdog) {
	b.mu.Lock()
	b.watchdog = watchdog
	b.mu.Unlock()
}
