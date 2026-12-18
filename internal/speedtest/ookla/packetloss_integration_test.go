package ookla

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lossMock struct {
	address   string
	listener  net.Listener
	udp       *net.UDPConn
	helper    *mockNativeServer
	initError bool
	initDelay time.Duration
	meDelay   time.Duration
	polls     atomic.Int64
	datagrams atomic.Int64
	me        atomic.Int64
	wg        sync.WaitGroup
	errMu     sync.Mutex
	err       error
}

func newLossMock(t *testing.T, initError bool) *lossMock {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	mock := &lossMock{address: listener.Addr().String(), listener: listener, udp: udp, helper: &mockNativeServer{}, initError: initError}
	mock.wg.Add(2)
	go mock.serveTCP()
	go mock.serveUDP()
	t.Cleanup(mock.close)
	return mock
}

func (m *lossMock) setError(err error) {
	m.errMu.Lock()
	if m.err == nil {
		m.err = err
	}
	m.errMu.Unlock()
}

func (m *lossMock) serveTCP() {
	defer m.wg.Done()
	conn, err := m.listener.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	codec := newCommandCodec()
	stream := newNativeStream(conn, codec)
	for {
		raw, err := stream.readRawFrame()
		if err != nil {
			return
		}
		plain, err := codec.decode(raw)
		if err != nil {
			m.setError(err)
			return
		}
		fields := strings.Fields(string(plain))
		if len(fields) == 0 {
			return
		}
		switch fields[0] {
		case "HI":
			m.helper.sendCommand(conn, codec, "HELLO loss 1.2.3 synthetic\n")
		case "INITPLOSS":
			if m.initDelay > 0 {
				time.Sleep(m.initDelay)
			}
			if m.initError {
				m.helper.sendCommand(conn, codec, "ERROR initialize\n")
			} else {
				m.helper.sendCommand(conn, codec, "OK\n")
			}
		case "ME":
			if m.meDelay > 0 {
				time.Sleep(m.meDelay)
			}
			if len(fields) != 3 || fields[1] != fields[2] {
				m.setError(fmt.Errorf("ME fields differ: %v", fields))
				return
			}
			m.me.Add(1)
			m.helper.sendCommand(conn, codec, "OK\n")
		case "PLOSS":
			m.polls.Add(1)
			m.helper.sendCommand(conn, codec, "PLOSS 1 0 0\n")
		default:
			m.helper.sendCommand(conn, codec, "ERROR unknown\n")
		}
	}
}

func (m *lossMock) serveUDP() {
	defer m.wg.Done()
	buffer := make([]byte, 1024)
	for {
		m.udp.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := m.udp.Read(buffer)
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				<-time.After(time.Millisecond)
				continue
			}
			return
		}
		if !strings.HasPrefix(string(buffer[:n]), "LOSS ") || !strings.HasSuffix(string(buffer[:n]), "\n") || len(strings.Fields(string(buffer[:n]))) != 4 {
			m.setError(errors.New("invalid four-field LOSS datagram"))
			return
		}
		m.datagrams.Add(1)
	}
}

func (m *lossMock) close() {
	m.listener.Close()
	m.udp.Close()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(1200 * time.Millisecond):
	}
}

func TestPacketLossSendCutoffKeepsControlIndependent(t *testing.T) {
	mock := newLossMock(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	session, err := startPacketLoss(ctx, Server{Host: "127.0.0.1", Port: mock.listener.Addr().(*net.TCPAddr).Port}, nil, time.Second, 5*time.Millisecond, false, strings.NewReader(string(make([]byte, 20))), nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for mock.datagrams.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	session.stopSending()
	session.stopSending() // idempotent cutoff
	sent := session.sent.Load()
	time.Sleep(30 * time.Millisecond)
	if session.sent.Load() != sent {
		t.Fatalf("datagrams continued after cutoff: %d -> %d", sent, session.sent.Load())
	}
	result := session.close()
	if result.Err != nil {
		t.Fatalf("normal close recorded an error: %v", result.Err)
	}
	if result.Snapshot.Sent != sent || mock.datagrams.Load() == 0 {
		t.Fatalf("cutoff snapshot=%+v datagrams=%d", result.Snapshot, mock.datagrams.Load())
	}
}

func TestPacketLossLoopbackLifecycle(t *testing.T) {
	for _, initError := range []bool{false, true} {
		t.Run(fmt.Sprintf("ME=%v", initError), func(t *testing.T) {
			mock := newLossMock(t, initError)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			session, err := startPacketLoss(ctx, Server{Host: "127.0.0.1", Port: mock.listener.Addr().(*net.TCPAddr).Port}, nil, time.Second, 5*time.Millisecond, false, strings.NewReader(string(make([]byte, 20))), nil)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				session.mu.Lock()
				received := session.latest.Received
				session.mu.Unlock()
				if mock.datagrams.Load() > 0 && mock.polls.Load() > 0 && received >= 1 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			result := session.close()
			if result.Err != nil {
				t.Fatalf("normal close recorded an error: %v", result.Err)
			}
			if result.Snapshot.Sent <= 0 || result.Snapshot.Received != 1 || result.Snapshot.MaxID != 0 {
				t.Fatalf("packet-loss final snapshot = %+v, err=%v", result.Snapshot, result.Err)
			}
			if mock.datagrams.Load() == 0 || mock.polls.Load() == 0 {
				t.Fatalf("missing UDP/PLOSS traffic: datagrams=%d polls=%d", mock.datagrams.Load(), mock.polls.Load())
			}
			if initError && mock.me.Load() != 1 || !initError && mock.me.Load() != 0 {
				t.Fatalf("conditional ME count = %d", mock.me.Load())
			}
			pollsAfterClose := mock.polls.Load()
			time.Sleep(20 * time.Millisecond)
			if mock.polls.Load() != pollsAfterClose {
				t.Fatal("close performed an additional final PLOSS query")
			}
			mock.errMu.Lock()
			defer mock.errMu.Unlock()
			if mock.err != nil {
				t.Fatal(mock.err)
			}
		})
	}
}

func TestStartPacketLossRefreshesDeadlineBeforeME(t *testing.T) {
	mock := newLossMock(t, true)
	mock.initDelay = 60 * time.Millisecond
	mock.meDelay = 60 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Per-operation timeout is 100ms while INITPLOSS + ME take 120ms combined.
	// Refreshing setDeadline(ctx) before ME allows both to succeed cleanly.
	session, err := startPacketLoss(ctx, Server{Host: "127.0.0.1", Port: mock.listener.Addr().(*net.TCPAddr).Port}, nil, 100*time.Millisecond, 5*time.Millisecond, false, strings.NewReader(string(make([]byte, 20))), nil)
	if err != nil {
		t.Fatalf("startPacketLoss with ME deadline refresh: %v", err)
	}
	defer session.close()
	if mock.me.Load() != 1 {
		t.Fatalf("ME count = %d, want 1", mock.me.Load())
	}
}
