package ookla

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest/netutil"
)

type lossSnapshot struct {
	Sent     int64
	Received int64
	Dupes    int64
	MaxID    int64
	Progress float64
}

func formatLoss(nonce, sequence int64, uuid string, timestamp *int64) ([]byte, error) {
	if nonce < 0 || nonce > 2147483647 || sequence < 0 || uuid == "" || strings.ContainsAny(uuid, " \t\r\n") {
		return nil, errors.New("invalid LOSS fields")
	}
	text := fmt.Sprintf("LOSS %d %d %s", nonce, sequence, uuid)
	if timestamp != nil {
		text += fmt.Sprintf(" %d", *timestamp)
	}
	text += "\n"
	if len(text) > 1024 {
		return nil, errors.New("LOSS datagram exceeds local limit")
	}
	return []byte(text), nil
}

func parsePLoss(response []byte) (lossSnapshot, error) {
	fields := strings.Fields(string(response))
	if len(fields) != 2 && len(fields) != 4 || fields[0] != "PLOSS" {
		return lossSnapshot{}, errors.New("PLOSS requires one or three counters")
	}
	snapshot := lossSnapshot{Dupes: -1, MaxID: -1}
	values := []*int64{&snapshot.Received}
	if len(fields) == 4 {
		values = append(values, &snapshot.Dupes, &snapshot.MaxID)
	}
	for i, destination := range values {
		value, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil {
			return lossSnapshot{}, fmt.Errorf("PLOSS counter %d: %w", i, err)
		}
		*destination = value
	}
	return snapshot, nil
}

func parseRecv(datagram []byte) (sequence, timestamp, received, maxID, dupes int64, err error) {
	// STATIC: RECV bracket order is received, maxId, dupes (not PLOSS order).
	// The native scanf grammar requires five conversions and permits trailing text.
	count, err := fmt.Sscanf(string(datagram), "RECV %d %d [%d %d %d]", &sequence, &timestamp, &received, &maxID, &dupes)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	if count != 5 {
		return 0, 0, 0, 0, 0, errors.New("RECV requires five conversions")
	}
	return sequence, timestamp, received, maxID, dupes, nil
}

func packetLossPercentage(sent, received, dupes, maxID int64, progress float64) float64 {
	if sent <= 0 || received <= 0 {
		return -1
	}
	denominator := sent
	if progress < 1 && maxID >= 0 {
		if maxID == math.MaxInt64 {
			// maxId+1 is not representable in the recovered signed counter path.
			return -1
		}
		denominator = maxID + 1
	}
	if denominator <= 0 {
		return -1
	}
	loss := float64(denominator-received) * 100 / float64(denominator)
	if loss < 0 {
		return 0
	}
	if loss > 100 {
		return 100
	}
	_ = dupes // diagnostic only; STATIC native calculator never subtracts it
	return loss
}

func newSessionUUID(random io.Reader) (string, error) {
	var value [16]byte
	if _, err := io.ReadFull(random, value[:]); err != nil {
		return "", err
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	return strings.ToUpper(fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(value[0:4]), binary.BigEndian.Uint16(value[4:6]),
		binary.BigEndian.Uint16(value[6:8]), binary.BigEndian.Uint16(value[8:10]),
		value[10:16])), nil
}

type packetLossResult struct {
	Snapshot lossSnapshot
	Loss     float64
	Err      error
}

type packetLossSession struct {
	control      *nativeConn
	udp          *net.UDPConn
	nonce        int64
	uuid         string
	loaded       bool
	delay        time.Duration
	sent         atomic.Int64
	mu           sync.Mutex
	latest       lossSnapshot
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	sendWG       sync.WaitGroup
	errMu        sync.Mutex
	err          error
	loadedStats  *loadedAggregator
	sendDone     chan struct{}
	stopSendOnce sync.Once
}

func (p *packetLossSession) setError(err error) {
	p.errMu.Lock()
	if p.err == nil {
		p.err = err
	}
	p.errMu.Unlock()
}

func (p *packetLossSession) update(snapshot lossSnapshot) {
	p.mu.Lock()
	snapshot.Sent = p.sent.Load()
	p.latest = snapshot
	p.mu.Unlock()
}

func startPacketLoss(ctx context.Context, server Server, sourceIP net.IP, timeout time.Duration, delay time.Duration, loaded bool, random io.Reader, loadedStats *loadedAggregator) (*packetLossSession, error) {
	if loaded {
		// DESIGN: loaded UDP requires an independent session and aggregation
		// lifecycle. Never borrow packet-loss counters or overwrite its snapshots.
		return nil, errors.New("independent loaded UDP measurement is unsupported")
	}
	if random == nil {
		random = rand.Reader
	}
	if delay <= 0 {
		delay = 50 * time.Millisecond
	}
	uuid, err := newSessionUUID(random)
	if err != nil {
		return nil, err
	}
	control, err := dialNative(ctx, server.Address(), sourceIP, timeout)
	if err != nil {
		return nil, err
	}
	if _, err := control.handshake(ctx, uuid); err != nil {
		return nil, err
	}
	var nonceBytes [4]byte
	if _, err := io.ReadFull(random, nonceBytes[:]); err != nil {
		_ = control.Close()
		return nil, err
	}
	nonce := int64(1_000_000 + binary.BigEndian.Uint32(nonceBytes[:])%(2147483647-1_000_000+1))
	if err := control.setDeadline(ctx); err != nil {
		return nil, control.fail(ctx, err)
	}
	if _, err := control.stream.writeCommand("INITPLOSS\n"); err != nil {
		return nil, control.fail(ctx, err)
	}
	response, err := control.stream.readCommand()
	if err != nil {
		return nil, control.fail(ctx, err)
	}
	if strings.HasPrefix(string(response), "ERROR") {
		if err := control.setDeadline(ctx); err != nil {
			return nil, control.fail(ctx, err)
		}
		// STATIC: both ME fields and every datagram reuse this sender's nonce.
		if _, err := control.stream.writeCommand(fmt.Sprintf("ME %d %d\n", nonce, nonce)); err != nil {
			return nil, control.fail(ctx, err)
		}
		response, err = control.stream.readCommand()
		if err != nil {
			return nil, control.fail(ctx, err)
		}
		if strings.HasPrefix(string(response), "ERROR") {
			_ = control.Close()
			return nil, errors.New("packet-loss ME returned ERROR")
		}
	}
	remoteTCP, ok := control.conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		_ = control.Close()
		return nil, errors.New("native control remote address is not TCP")
	}
	remoteUDP := &net.UDPAddr{IP: remoteTCP.IP, Port: remoteTCP.Port, Zone: remoteTCP.Zone}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if sourceIP != nil {
		dialer.LocalAddr = &net.UDPAddr{IP: sourceIP}
	}
	udpConn, err := netutil.SafeDialContext(dialer, "udp")(ctx, "udp", remoteUDP.String())
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	udp := udpConn.(*net.UDPConn)
	lossCtx, cancel := context.WithCancel(ctx)
	session := &packetLossSession{
		control: control, udp: udp, nonce: nonce, uuid: uuid, loaded: loaded, delay: delay,
		cancel: cancel, loadedStats: loadedStats,
		latest: lossSnapshot{Dupes: -1, MaxID: -1}, sendDone: make(chan struct{}),
	}
	session.sendWG.Add(1)
	session.wg.Add(2)
	go session.sendLoop(lossCtx)
	go session.pollLoop(lossCtx)
	if loaded {
		session.wg.Add(1)
		go session.receiveLoop(lossCtx)
	}
	return session, nil
}

func (p *packetLossSession) sendLoop(ctx context.Context) {
	defer p.sendWG.Done()
	defer p.wg.Done()
	sequence := int64(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.sendDone:
			return
		default:
		}
		var timestamp *int64
		if p.loaded {
			value := nativeMicroseconds()
			timestamp = &value
		}
		datagram, err := formatLoss(p.nonce, sequence, p.uuid, timestamp)
		if err != nil {
			p.setError(err)
			return
		}
		n, err := p.udp.Write(datagram)
		if err == nil && n == len(datagram) {
			sequence++
			p.sent.Store(sequence)
		} else if err != nil && ctx.Err() == nil {
			p.setError(err)
			return
		}
		timer := time.NewTimer(p.delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.sendDone:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// stopSending applies the configured transfer cutoff without stopping PLOSS
// polling or issuing an extra final query.
func (p *packetLossSession) stopSending() {
	p.stopSendOnce.Do(func() { close(p.sendDone) })
	p.sendWG.Wait()
}

func (p *packetLossSession) pollLoop(ctx context.Context) {
	defer p.wg.Done()
	for {
		if err := p.control.setDeadline(ctx); err != nil {
			if ctx.Err() == nil {
				p.setError(err)
			}
			return
		}
		if _, err := p.control.stream.writeCommand("PLOSS\n"); err != nil {
			if ctx.Err() == nil {
				p.setError(err)
			}
			return
		}
		response, err := p.control.stream.readCommand()
		if err != nil {
			if ctx.Err() == nil {
				p.setError(err)
			}
			return
		}
		snapshot, err := parsePLoss(response)
		if err != nil {
			p.setError(err)
			return
		}
		if snapshot.Received >= 1 {
			snapshot.Progress = 0.5
			p.update(snapshot)
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (p *packetLossSession) receiveLoop(ctx context.Context) {
	defer p.wg.Done()
	buffer := make([]byte, 1024)
	for {
		_ = p.udp.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := p.udp.Read(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			p.setError(err)
			return
		}
		_, timestamp, received, maxID, dupes, err := parseRecv(buffer[:n])
		if err != nil {
			continue
		}
		p.update(lossSnapshot{Received: received, MaxID: maxID, Dupes: dupes, Progress: 0.5})
		if p.loadedStats != nil {
			p.loadedStats.add(loadedSample{RTTMs: float64(nativeMicroseconds()-timestamp) / 1000})
		}
	}
}

// close uses the last accepted snapshot. It deliberately performs no final
// drain or extra PLOSS query after cancellation.
func (p *packetLossSession) close() packetLossResult {
	p.cancel()
	_ = p.udp.Close()
	_ = p.control.Close()
	p.wg.Wait()
	p.mu.Lock()
	snapshot := p.latest
	p.mu.Unlock()
	snapshot.Sent = p.sent.Load()
	snapshot.Progress = 1
	p.errMu.Lock()
	err := p.err
	p.errMu.Unlock()
	return packetLossResult{Snapshot: snapshot, Loss: packetLossPercentage(snapshot.Sent, snapshot.Received, snapshot.Dupes, snapshot.MaxID, 1), Err: err}
}
