package ookla

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/netutil"
)

type connectionState uint8

const (
	stateConnected connectionState = iota
	stateHelloWait
	stateReady
	stateDownload
	stateUpload
	stateClosed
)

type helloInfo struct {
	Response string
	Product  string
	Version  [3]int
	Build    string
}

func parseHello(response []byte) (helloInfo, error) {
	var hello helloInfo
	fields := strings.FieldsFunc(string(response), func(r rune) bool { return r == ' ' || r == '\n' })
	if len(fields) < 4 {
		return hello, errors.New("native HELLO requires at least four tokens")
	}
	version := strings.Trim(fields[2], "()")
	parts := strings.Split(version, ".")
	if len(parts) < 3 {
		return hello, errors.New("native HELLO version requires three integer components")
	}
	for i := 0; i < 3; i++ {
		value, err := strconv.Atoi(parts[i])
		if err != nil {
			return hello, fmt.Errorf("native HELLO version component %d: %w", i, err)
		}
		hello.Version[i] = value
	}
	hello.Response = fields[0]
	hello.Product = fields[1]
	hello.Build = fields[3]
	return hello, nil
}

func parsePong(response []byte, strict bool) error {
	trimmed := strings.TrimSpace(string(response))
	if strings.HasPrefix(trimmed, "ERROR") {
		return errors.New("native PING returned ERROR")
	}
	if !strict {
		return nil
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 1 || len(fields) > 2 || fields[0] != "PONG" {
		return fmt.Errorf("unexpected native PING response %q", trimmed)
	}
	if len(fields) == 2 {
		if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil {
			return fmt.Errorf("native PONG timestamp: %w", err)
		}
	}
	return nil
}

type nativeConn struct {
	ctx        context.Context
	conn       net.Conn
	stream     *nativeStream
	timeout    time.Duration
	state      connectionState
	strictPONG bool
	random     io.Reader
	now        func() time.Time
	stopCancel func() bool
	closeOnce  sync.Once
	hello      helloInfo
	caps       map[string]bool
}

var nativeClockEpoch = time.Now()

func nativeMicroseconds() int64 { return time.Since(nativeClockEpoch).Microseconds() }

func newNativeConn(ctx context.Context, conn net.Conn, timeout time.Duration) *nativeConn {
	codec := newCommandCodec()
	n := &nativeConn{
		ctx: ctx, conn: conn, timeout: timeout, state: stateConnected, strictPONG: true,
		random: rand.Reader, now: time.Now,
	}
	n.stream = newNativeStream(conn, codec)
	if ctx != nil {
		n.stopCancel = context.AfterFunc(ctx, func() { _ = conn.Close() })
	}
	return n
}

func dialNative(ctx context.Context, address string, sourceIP net.IP, timeout time.Duration) (*nativeConn, error) {
	dialer := &net.Dialer{Timeout: timeout}
	if sourceIP != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: sourceIP}
	}
	conn, err := netutil.SafeDialContext(dialer, "tcp")(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("native TCP dial %s: %w", address, err)
	}
	return newNativeConn(ctx, conn, timeout), nil
}

func (n *nativeConn) setDeadline(ctx context.Context) error {
	// timeout is an inactivity/response bound, not a whole-transfer deadline.
	// The stage context supplies the overall cutoff and closes this socket.
	deadline := time.Now().Add(n.timeout)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	return n.conn.SetDeadline(deadline)
}

func (n *nativeConn) refreshDeadline(ctx context.Context, previous *error) {
	if *previous == nil {
		if err := n.setDeadline(ctx); err != nil {
			*previous = err
		}
	}
}

func (n *nativeConn) fail(ctx context.Context, err error) error {
	_ = n.Close()
	for _, c := range []context.Context{ctx, n.ctx} {
		if c == nil {
			continue
		}
		if ctxErr := c.Err(); ctxErr != nil {
			if errors.Is(err, ctxErr) {
				return err
			}
			return ctxErr
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			if deadline, ok := c.Deadline(); ok && !time.Now().Before(deadline) {
				return context.DeadlineExceeded
			}
		}
	}
	return err
}

func (n *nativeConn) handshake(ctx context.Context, token string) (helloInfo, error) {
	if n.state != stateConnected {
		return helloInfo{}, errors.New("native HELLO requires a fresh connection")
	}
	for attempt := 0; attempt < 3; attempt++ {
		if err := n.setDeadline(ctx); err != nil {
			return helloInfo{}, n.fail(ctx, err)
		}
		command := "HI\n"
		if token != "" {
			command = "HI " + token + "\n"
		}
		n.state = stateHelloWait
		if _, err := n.stream.writeCommand(command); err != nil {
			return helloInfo{}, n.fail(ctx, fmt.Errorf("send HI: %w", err))
		}
		raw, err := n.stream.readRawFrame()
		if err != nil {
			return helloInfo{}, n.fail(ctx, fmt.Errorf("read HELLO: %w", err))
		}
		// STATIC: raw ERROR causes AES or legacy to downgrade on this same
		// socket. DESIGN: the formerly recursive retry is capped at two retries.
		if bytes.HasPrefix(raw, []byte("ERROR")) {
			if n.stream.codec.mode == modePlaintext {
				return helloInfo{}, n.fail(ctx, errors.New("native plaintext HELLO returned ERROR"))
			}
			if attempt == 2 {
				return helloInfo{}, n.fail(ctx, errors.New("native HELLO downgrade retry limit reached"))
			}
			if err := n.stream.codec.downgrade(); err != nil {
				return helloInfo{}, n.fail(ctx, err)
			}
			continue
		}
		decoded, err := n.stream.codec.decode(raw)
		if err != nil {
			return helloInfo{}, n.fail(ctx, fmt.Errorf("decode HELLO: %w", err))
		}
		hello, err := parseHello(decoded)
		if err != nil {
			return helloInfo{}, n.fail(ctx, err)
		}
		n.hello = hello
		n.state = stateReady
		return hello, nil
	}
	return helloInfo{}, n.fail(ctx, errors.New("native HELLO failed"))
}

func (n *nativeConn) getIP(ctx context.Context) (string, error) {
	if n.state != stateReady {
		return "", errors.New("GETIP requires READY state")
	}
	if err := n.setDeadline(ctx); err != nil {
		return "", n.fail(ctx, err)
	}
	if _, err := n.stream.writeCommand("GETIP\n"); err != nil {
		return "", n.fail(ctx, err)
	}
	response, err := n.stream.readCommand()
	if err != nil {
		return "", n.fail(ctx, err)
	}
	fields := strings.Fields(string(response))
	if len(fields) < 2 || fields[0] != "YOURIP" {
		return "", n.fail(ctx, fmt.Errorf("unexpected GETIP response %q", strings.TrimSpace(string(response))))
	}
	return fields[1], nil
}

func (n *nativeConn) capabilities(ctx context.Context) (map[string]bool, error) {
	if n.state != stateReady {
		return nil, errors.New("CAPABILITIES requires READY state")
	}
	if err := n.setDeadline(ctx); err != nil {
		return nil, n.fail(ctx, err)
	}
	if _, err := n.stream.writeCommand("CAPABILITIES\n"); err != nil {
		return nil, n.fail(ctx, err)
	}
	response, err := n.stream.readCommand()
	if err != nil {
		return nil, n.fail(ctx, err)
	}
	if strings.HasPrefix(string(response), "ERROR") {
		return nil, n.fail(ctx, errors.New("CAPABILITIES returned ERROR"))
	}
	caps := make(map[string]bool)
	for _, field := range strings.Fields(string(response)) {
		if field != "CAPABILITIES" {
			caps[field] = true
		}
	}
	n.caps = caps
	return caps, nil
}

func (n *nativeConn) ping(ctx context.Context) (float64, error) {
	if n.state != stateReady {
		return 0, errors.New("PING requires READY state")
	}
	if err := n.setDeadline(ctx); err != nil {
		return 0, n.fail(ctx, err)
	}
	start := time.Now()
	command := fmt.Sprintf("PING %d\n", nativeMicroseconds())
	if _, err := n.stream.writeCommand(command); err != nil {
		return 0, n.fail(ctx, err)
	}
	response, err := n.stream.readCommand()
	if err != nil {
		return 0, n.fail(ctx, err)
	}
	elapsed := time.Since(start)
	if err := parsePong(response, n.strictPONG); err != nil {
		return 0, n.fail(ctx, err)
	}
	return float64(elapsed.Microseconds()) / 1000.0, nil
}

func (n *nativeConn) download(ctx context.Context, size int64, progress func(int64)) (int64, error) {
	if n.state != stateReady {
		return 0, errors.New("DOWNLOAD requires READY state")
	}
	if size <= 0 || size > maxTransferSize {
		return 0, errors.New("DOWNLOAD size is outside local bounds")
	}
	if err := n.setDeadline(ctx); err != nil {
		return 0, n.fail(ctx, err)
	}
	if _, err := n.stream.writeCommand(fmt.Sprintf("DOWNLOAD %d\n", size)); err != nil {
		return 0, n.fail(ctx, err)
	}
	n.state = stateDownload
	var deadlineErr error
	read, err := n.stream.readRawExact(size, 32<<10, func(count int64) {
		if progress != nil {
			progress(count)
		}
		// Each successful body read restarts only the inactivity timer.
		n.refreshDeadline(ctx, &deadlineErr)
	})
	if deadlineErr != nil && err == nil {
		err = deadlineErr
	}
	if err != nil || read != size {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return read, n.fail(ctx, fmt.Errorf("DOWNLOAD counted body: %w", err))
	}
	n.state = stateReady
	return read, nil
}

func uploadArguments(durationSeconds int, configByte uint8) (int, int, error) {
	if durationSeconds < 0 || durationSeconds > math.MaxUint16 {
		return 0, 0, errors.New("upload duration cannot be represented natively")
	}
	m := durationSeconds * 1000
	t := 0
	if configByte != 0 {
		t = (1_000_000 / int(configByte)) / 1000
	}
	return m, t, nil
}

func uploadBodyRemaining(total, encodedCommandLength int64) (int64, error) {
	if total < 0 || encodedCommandLength < 0 {
		return 0, errors.New("upload sizes cannot be negative")
	}
	if encodedCommandLength > total {
		return 0, fmt.Errorf("encoded UPLOAD command length %d exceeds total %d", encodedCommandLength, total)
	}
	return total - encodedCommandLength, nil
}

type uploadAccount struct {
	CommandTextBytes  int64
	CommandWireBytes  int64
	BodyBytes         int64
	WarmupBodyBytes   int64
	MeasuredBodyBytes int64
	Writes            int64
	warming           bool
}

func (a *uploadAccount) recordBodyWrite(count int, elapsed time.Duration) int64 {
	a.Writes++
	a.BodyBytes += int64(count)
	if a.warming && elapsed <= 299999*time.Microsecond {
		a.WarmupBodyBytes += int64(count)
		return 0
	}
	a.warming = false
	a.MeasuredBodyBytes += int64(count)
	return int64(count)
}

type serverUploadSample struct {
	Bytes     int64
	ElapsedUs int64
	Sequence  int64
}

func serverUploadRate(sample serverUploadSample) (int64, error) {
	if sample.Bytes < 0 || sample.ElapsedUs <= 0 {
		return 0, errors.New("server upload sample requires nonnegative bytes and positive elapsed time")
	}
	if sample.Bytes > math.MaxInt64/1_000_000 {
		return 0, errors.New("server upload bandwidth multiplication overflows int64")
	}
	return sample.Bytes * 1_000_000 / sample.ElapsedUs, nil
}

const maxUploadStatsFrames = 256

var errUploadStatsServerError = errors.New("UPLOAD_STATS returned ERROR")

type uploadStatsProtocolError struct {
	err error
}

func (e *uploadStatsProtocolError) Error() string { return e.err.Error() }
func (e *uploadStatsProtocolError) Unwrap() error { return e.err }

func isTimeoutError(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isEligibleUploadStatsRetry(ctx context.Context, err error, hasSamples bool) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errUploadStatsServerError) {
		return false
	}
	if hasSamples && isTimeoutError(err) {
		return false
	}
	var protoErr *uploadStatsProtocolError
	return !errors.As(err, &protoErr)
}

func isUploadStatsNonRecordTerminator(line []byte) bool {
	return bytes.Equal(line, []byte("OK")) || bytes.HasPrefix(line, []byte("OK ")) ||
		bytes.Equal(line, []byte("END")) || bytes.Equal(line, []byte("DONE"))
}

func parseUploadStatsLines(response []byte) ([]serverUploadSample, int64, bool, bool, error) {
	var samples []serverUploadSample
	var latest int64
	var hasLatest bool
	for _, line := range bytes.Split(response, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if bytes.HasPrefix(line, []byte("ERROR")) {
			return samples, latest, hasLatest, true, errUploadStatsServerError
		}
		if isUploadStatsNonRecordTerminator(line) {
			return samples, latest, hasLatest, true, nil
		}
		var record struct {
			T string `json:"t"`
			B *int64 `json:"b"`
			E *int64 `json:"e"`
			I *int64 `json:"i"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			return samples, latest, hasLatest, false, &uploadStatsProtocolError{err: fmt.Errorf("UPLOAD_STATS JSON: %w", err)}
		}
		if record.T == "done" || record.T == "end" || record.T == "complete" {
			return samples, latest, hasLatest, true, nil
		}
		if record.T != "u" {
			continue
		}
		if record.B == nil || record.E == nil || record.I == nil {
			return samples, latest, hasLatest, false, &uploadStatsProtocolError{err: errors.New("UPLOAD_STATS u record requires b, e, and i")}
		}
		if *record.B < 0 || *record.E < 0 || (*record.E > 0 && *record.E > math.MaxInt64/1000) {
			return samples, latest, hasLatest, false, &uploadStatsProtocolError{err: errors.New("UPLOAD_STATS counter outside local bounds")}
		}
		latest = *record.I
		hasLatest = true
		samples = append(samples, serverUploadSample{Bytes: *record.B, ElapsedUs: *record.E * 1000, Sequence: latest})
	}
	return samples, latest, hasLatest, false, nil
}

func (n *nativeConn) upload(ctx context.Context, size int64, durationSeconds int, configByte uint8, progress func(int64)) (uploadAccount, error) {
	var account uploadAccount
	if n.state != stateReady {
		return account, errors.New("UPLOAD requires READY state")
	}
	if size <= 0 || size > maxTransferSize {
		return account, errors.New("UPLOAD size is outside local bounds")
	}
	m, t, err := uploadArguments(durationSeconds, configByte)
	if err != nil {
		return account, err
	}
	if err := n.setDeadline(ctx); err != nil {
		return account, n.fail(ctx, err)
	}
	command := fmt.Sprintf("UPLOAD %d %d %d\n", size, m, t)
	account.CommandTextBytes = int64(len(command))
	account.warming = true
	start := n.now()
	wireLength, err := n.stream.writeCommand(command)
	account.CommandWireBytes = int64(wireLength)
	if err != nil {
		return account, n.fail(ctx, err)
	}
	// Body callbacks below contain measured post-warm-up increments only. The
	// coordinator adds CommandWireBytes exactly once, including partial uploads.
	remaining, err := uploadBodyRemaining(size, int64(wireLength))
	if err != nil {
		return account, n.fail(ctx, err)
	}
	if err := n.setDeadline(ctx); err != nil {
		return account, n.fail(ctx, err)
	}
	n.state = stateUpload
	bodyBuffer := make([]byte, 32<<10)
	random := n.random
	if random == nil {
		random = rand.Reader
	}
	// Pre-fill one random upload buffer per command instead of calling crypto/rand
	// on every 32 KiB chunk (saving hundreds of thousands of syscalls per run).
	initFill := int64(len(bodyBuffer))
	if remaining < initFill {
		initFill = remaining
	}
	if initFill > 0 {
		if _, err := io.ReadFull(random, bodyBuffer[:initFill]); err != nil {
			return account, n.fail(ctx, fmt.Errorf("generate upload body: %w", err))
		}
	}
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return account, n.fail(ctx, err)
		}
		chunk := int64(len(bodyBuffer))
		if chunk > remaining {
			chunk = remaining
		}
		written := int64(0)
		for written < chunk {
			count, writeErr := n.conn.Write(bodyBuffer[written:chunk])
			if count < 0 || int64(count) > chunk-written {
				return account, n.fail(ctx, errors.New("invalid upload write count"))
			}
			if count > 0 {
				measured := account.recordBodyWrite(count, n.now().Sub(start))
				written += int64(count)
				remaining -= int64(count)
				if progress != nil && measured > 0 {
					progress(measured)
				}
				// A progressing upload may legitimately outlast the response
				// timeout; only a stalled socket reaches this refreshed deadline.
				if err := n.setDeadline(ctx); err != nil {
					return account, n.fail(ctx, err)
				}
			}
			if writeErr != nil {
				return account, n.fail(ctx, writeErr)
			}
			if count == 0 {
				return account, n.fail(ctx, errNoWriteProgress)
			}
		}
	}
	if err := n.setDeadline(ctx); err != nil {
		return account, n.fail(ctx, err)
	}
	response, err := n.stream.readCommand()
	if err != nil {
		return account, n.fail(ctx, fmt.Errorf("UPLOAD response: %w", err))
	}
	if strings.HasPrefix(string(response), "ERROR") {
		return account, n.fail(ctx, errors.New("UPLOAD returned ERROR"))
	}
	// Native parity accepts any non-ERROR response; no strict OK grammar and no
	// extra final LF are introduced here.
	n.state = stateReady
	return account, nil
}

func (n *nativeConn) uploadStats(ctx context.Context, durationSeconds int, configByte uint8, resume int64) ([]serverUploadSample, int64, error) {
	if n.state != stateReady {
		return nil, resume, errors.New("UPLOAD_STATS requires READY state")
	}
	if !n.caps["UPLOAD_STATS"] {
		return nil, resume, errors.New("UPLOAD_STATS capability was not negotiated")
	}
	m, t, err := uploadArguments(durationSeconds, configByte)
	if err != nil {
		return nil, resume, err
	}
	if err := n.setDeadline(ctx); err != nil {
		return nil, resume, n.fail(ctx, err)
	}
	if _, err := n.stream.writeCommand(fmt.Sprintf("UPLOAD_STATS %d %d %d\n", m, t, resume)); err != nil {
		return nil, resume, n.fail(ctx, err)
	}
	latest := resume
	var samples []serverUploadSample
	receivedNonEmpty := false
	for frames := 0; frames < maxUploadStatsFrames; frames++ {
		if err := ctx.Err(); err != nil {
			return samples, latest, n.fail(ctx, err)
		}
		if !n.stream.hasBufferedFrame() {
			if err := n.setDeadline(ctx); err != nil {
				return samples, latest, n.fail(ctx, err)
			}
		}
		response, err := n.stream.readCommand()
		if err != nil {
			if ctx.Err() != nil {
				return samples, latest, n.fail(ctx, err)
			}
			if receivedNonEmpty && err == io.EOF { //nolint:errorlint // bare io.EOF means clean frame boundary; wrapped EOF means truncated frame
				_ = n.Close()
				return samples, latest, nil
			}
			return samples, latest, n.fail(ctx, err)
		}
		trimmed := bytes.TrimSpace(response)
		if len(trimmed) == 0 {
			if receivedNonEmpty {
				return samples, latest, nil
			}
			continue
		}
		receivedNonEmpty = true
		frameSamples, frameLatest, hasLatest, terminal, parseErr := parseUploadStatsLines(trimmed)
		if len(frameSamples) > 0 {
			samples = append(samples, frameSamples...)
		}
		if hasLatest {
			latest = frameLatest
		}
		if parseErr != nil {
			if errors.Is(parseErr, errUploadStatsServerError) {
				return samples, latest, parseErr
			}
			return samples, latest, n.fail(ctx, parseErr)
		}
		if terminal {
			return samples, latest, nil
		}
	}
	_ = n.Close()
	return samples, latest, nil
}

func (n *nativeConn) Close() error {
	var err error
	n.closeOnce.Do(func() {
		n.state = stateClosed
		if n.stopCancel != nil {
			n.stopCancel()
		}
		err = n.conn.Close()
	})
	return err
}
