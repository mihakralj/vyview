package diag

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	// non-cryptographic probe jitter
	mathrand "math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/ring"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	defaultInterval = 15 * time.Second
	maxSamples      = 120 // 30 minutes at 15 s cadence
	maxHistory      = 40
	defaultUpstream = "1.1.1.1"
	// DefaultUpstream is the fixed external anchor probed beside the gateway.
	DefaultUpstream = defaultUpstream
	icmpInterval    = 200 * time.Millisecond
	icmpTimeout     = time.Second
)

// ProbeResult holds the latest RTT and loss stats for one diagnostic target.
type ProbeResult struct {
	Name         string
	Target       string
	Method       string // "ICMP", "DNS UDP", "TCP"
	Reachable    bool
	HasData      bool
	AvgMS        float64
	MinMS        float64
	MaxMS        float64
	LossPct      float64
	LossMeasured bool
	Detail       string
	CheckedAt    time.Time
}

// ProbeEvent records a single timestamped probe run in the recent diagnostic log.
type ProbeEvent struct {
	Time    time.Time
	Target  string
	Status  string // "OK", "Degraded", "Failed"
	Summary string
	Detail  string
}

// Snapshot is an immutable point-in-time diagnostic summary.
type Snapshot struct {
	Timestamp time.Time
	Gateway   ProbeResult
	DNS       ProbeResult
	Upstream  ProbeResult
	History   []ProbeEvent
	HasRun    bool
}

type rttPoint struct {
	ts       float64
	gw       float64
	upstream float64
	dns      float64
}

// Collector runs lightweight periodic WAN/gateway/DNS reachability probes in the
// background and keeps a bounded in-RAM history (zero flash writes).
type Collector struct {
	store    *ring.Store
	interval time.Duration
	root     fs.FS

	// Overridable probe hooks for unit tests.
	ProbeFn func(ctx context.Context, ip string, count int) ProbeResult
	DNSFn   func(ctx context.Context, serverIP string) ProbeResult
	// HelperICMP, when set, asks vyview-probe for an ICMP echo measurement if
	// this process may not open an ICMP socket itself.
	HelperICMP func(ctx context.Context, ip string, count int) (ProbeResult, error)

	mu      sync.RWMutex
	latest  Snapshot
	series  []rttPoint
	history []ProbeEvent
}

// NewCollector creates a scheduled diagnostics collector bound to store.
func NewCollector(store *ring.Store) *Collector {
	c := &Collector{
		store:    store,
		interval: defaultInterval,
		root:     os.DirFS("/"),
	}
	c.ProbeFn = c.probeIP
	c.DNSFn = probeDNSUDP
	return c
}

// Run performs an immediate probe cycle and repeats at interval until ctx is canceled.
func (c *Collector) Run(ctx context.Context) {
	// Wait briefly on startup for the first netlink snapshot to land so the default gateway is known.
	select {
	case <-ctx.Done():
		return
	case <-time.After(1500 * time.Millisecond):
	}
	c.ProbeOnce(ctx)
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.ProbeOnce(ctx)
		}
	}
}

// ProbeOnce runs one full gateway + DNS + upstream probe cycle and records results.
func (c *Collector) ProbeOnce(ctx context.Context) {
	now := time.Now().UTC()

	var gwIP string
	if c.store != nil {
		if snap, ok := c.store.Latest(); ok && snap.Interfaces.DefaultRoute != nil {
			gwIP = snap.Interfaces.DefaultRoute.Gateway
		}
	}
	dnsIP := readFirstNameserver(c.root)
	if dnsIP == "" {
		dnsIP = defaultUpstream
	}

	var gwRes, dnsRes, upRes ProbeResult
	var wg sync.WaitGroup

	if gwIP != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gwRes = c.ProbeFn(ctx, gwIP, 3)
			gwRes.Name = "Default gateway"
			gwRes.Target = gwIP
			gwRes.CheckedAt = now
		}()
	} else {
		gwRes = ProbeResult{
			Name:      "Default gateway",
			Target:    "—",
			Method:    "ICMP",
			Reachable: false,
			Detail:    "No IPv4/IPv6 default gateway present in kernel routing table.",
			CheckedAt: now,
		}
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		dnsRes = c.DNSFn(ctx, dnsIP)
		dnsRes.Name = "DNS resolver"
		dnsRes.Target = dnsIP
		dnsRes.CheckedAt = now
	}()
	go func() {
		defer wg.Done()
		upRes = c.ProbeFn(ctx, defaultUpstream, 3)
		upRes.Name = "Upstream internet"
		upRes.Target = defaultUpstream
		upRes.CheckedAt = now
	}()
	wg.Wait()

	// Append bounded RTT point & event log.
	pt := rttPoint{
		ts:       float64(now.UnixMilli()) / 1000.0,
		gw:       math.NaN(),
		upstream: math.NaN(),
		dns:      math.NaN(),
	}
	if gwRes.Reachable {
		pt.gw = gwRes.AvgMS
	}
	if upRes.Reachable {
		pt.upstream = upRes.AvgMS
	}
	if dnsRes.Reachable {
		pt.dns = dnsRes.AvgMS
	}

	evStatus := "OK"
	var parts []string
	if gwRes.Reachable {
		part := fmt.Sprintf("GW %.1f ms", gwRes.AvgMS)
		if gwRes.LossMeasured {
			part = fmt.Sprintf("%s (%.0f%% loss)", part, gwRes.LossPct)
		}
		parts = append(parts, part)
	} else if gwIP != "" {
		evStatus = "Failed"
		if gwRes.HasData {
			parts = append(parts, "GW unreachable")
		} else {
			parts = append(parts, "GW probe unavailable")
		}
	}
	if dnsRes.Reachable {
		parts = append(parts, fmt.Sprintf("DNS %.1f ms", dnsRes.AvgMS))
	} else {
		if evStatus == "OK" {
			evStatus = "Degraded"
		}
		parts = append(parts, "DNS failed")
	}
	if upRes.Reachable {
		part := fmt.Sprintf("1.1.1.1 %.1f ms", upRes.AvgMS)
		if upRes.LossMeasured {
			part = fmt.Sprintf("%s (%.0f%% loss)", part, upRes.LossPct)
		}
		parts = append(parts, part)
	} else {
		if evStatus == "OK" {
			evStatus = "Degraded"
		}
		if upRes.HasData {
			parts = append(parts, "Upstream unreachable")
		} else {
			parts = append(parts, "Upstream probe unavailable")
		}
	}
	if (gwRes.LossMeasured && gwRes.LossPct > 0) || (upRes.LossMeasured && upRes.LossPct > 0) {
		if evStatus == "OK" {
			evStatus = "Degraded"
		}
	}

	ev := ProbeEvent{
		Time:    now,
		Target:  "WAN connectivity check",
		Status:  evStatus,
		Summary: strings.Join(parts, " · "),
		Detail:  fmt.Sprintf("Gateway %s (%s), DNS %s (%s), Upstream %s (%s).", gwRes.Target, gwRes.Method, dnsRes.Target, dnsRes.Method, upRes.Target, upRes.Method),
	}

	c.mu.Lock()
	c.series = append(c.series, pt)
	if len(c.series) > maxSamples {
		c.series = c.series[len(c.series)-maxSamples:]
	}
	c.history = append([]ProbeEvent{ev}, c.history...)
	if len(c.history) > maxHistory {
		c.history = c.history[:maxHistory]
	}
	histCopy := append([]ProbeEvent(nil), c.history...)
	c.latest = Snapshot{
		Timestamp: now,
		Gateway:   gwRes,
		DNS:       dnsRes,
		Upstream:  upRes,
		History:   histCopy,
		HasRun:    true,
	}
	c.mu.Unlock()
}

// Latest returns the most recent probe snapshot.
func (c *Collector) Latest() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	snap := c.latest
	snap.History = append([]ProbeEvent(nil), c.latest.History...)
	return snap
}

// QueryRTT returns columnar uPlot-ready timestamps and RTT values (ms) for Gateway, Upstream, and DNS.
func (c *Collector) QueryRTT() (ts, gw, upstream, dns []float64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := len(c.series)
	if n == 0 {
		return nil, nil, nil, nil
	}
	ts = make([]float64, n)
	gw = make([]float64, n)
	upstream = make([]float64, n)
	dns = make([]float64, n)
	for i, pt := range c.series {
		ts[i] = pt.ts
		gw[i] = nanToZero(pt.gw)
		upstream[i] = nanToZero(pt.upstream)
		dns[i] = nanToZero(pt.dns)
	}
	return ts, gw, upstream, dns
}

// LatestTickValues returns the latest [gwMS, upstreamMS, dnsMS] triple for SSE ticks.
func (c *Collector) LatestTickValues() ([]float64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.series) == 0 {
		return nil, false
	}
	last := c.series[len(c.series)-1]
	return []float64{nanToZero(last.gw), nanToZero(last.upstream), nanToZero(last.dns)}, true
}

func nanToZero(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func (c *Collector) probeIP(ctx context.Context, ip string, count int) ProbeResult {
	return probeIPWith(ctx, ip, count, withHelperICMP(probeICMP, c.HelperICMP), probeTCPFallback)
}

// withHelperICMP asks the privileged helper only when this process may not open
// an ICMP socket, so routers that allow unprivileged ping never use the helper.
func withHelperICMP(
	local, helper func(context.Context, string, int) (ProbeResult, error),
) func(context.Context, string, int) (ProbeResult, error) {
	if helper == nil {
		return local
	}
	return func(ctx context.Context, ip string, count int) (ProbeResult, error) {
		res, err := local(ctx, ip, count)
		if err == nil || !isPermissionError(err) || ctx.Err() != nil {
			return res, err
		}
		res, helperErr := helper(ctx, ip, count)
		if helperErr == nil {
			return res, nil
		}
		return ProbeResult{}, fmt.Errorf("%w; vyview-probe ICMP: %w", err, helperErr)
	}
}

func isPermissionError(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
}

func probeIPWith(
	ctx context.Context,
	ip string,
	count int,
	icmpProbe func(context.Context, string, int) (ProbeResult, error),
	tcpProbe func(context.Context, string) (ProbeResult, bool),
) ProbeResult {
	res, err := icmpProbe(ctx, ip, count)
	if err == nil {
		res.Target = ip
		if res.Method == "" {
			res.Method = "ICMP"
		}
		return res
	}

	detail := "ICMP probe failed: " + err.Error()
	if isPermissionError(err) {
		detail = "ICMP not permitted for vyview: " + err.Error()
	}
	if ctx.Err() != nil {
		return ProbeResult{Target: ip, Method: "ICMP", Detail: detail}
	}
	if tcpRes, ok := tcpProbe(ctx, ip); ok {
		tcpRes.Target = ip
		return tcpRes
	} else if tcpRes.Detail != "" {
		detail += "; " + tcpRes.Detail
	} else {
		detail += "; TCP fallback failed"
	}
	return ProbeResult{Target: ip, Method: "ICMP", Detail: detail}
}

func probeICMP(ctx context.Context, target string, count int) (ProbeResult, error) {
	return echoICMP(ctx, target, count, false)
}

// ProbeICMPRaw measures echo RTT over a raw ICMP socket, which needs CAP_NET_RAW.
// Only vyview-probe calls it, for targets it has validated.
func ProbeICMPRaw(ctx context.Context, target string, count int) (ProbeResult, error) {
	return echoICMP(ctx, target, count, true)
}

func echoICMP(ctx context.Context, target string, count int, raw bool) (ProbeResult, error) {
	addr, err := netip.ParseAddr(target)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("invalid ICMP target %q: %w", target, err)
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if count <= 0 {
		count = 3
	}
	if count > 5 {
		count = 5
	}
	if err := ctx.Err(); err != nil {
		return ProbeResult{}, err
	}

	network, bindAddr, protocol := "udp4", "0.0.0.0", 1
	var echoType, replyType icmp.Type = ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply
	if addr.Is6() {
		network, bindAddr, protocol = "udp6", "::", 58
		echoType, replyType = ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	if raw {
		network = map[string]string{"udp4": "ip4:icmp", "udp6": "ip6:ipv6-icmp"}[network]
	}
	conn, err := icmp.ListenPacket(network, bindAddr)
	if err != nil {
		if raw {
			return ProbeResult{}, fmt.Errorf("open raw ICMP socket: %w", err)
		}
		return ProbeResult{}, fmt.Errorf("open unprivileged ICMP socket: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	var targetAddr net.Addr
	switch conn.LocalAddr().(type) {
	case *net.UDPAddr:
		targetAddr = &net.UDPAddr{IP: net.IP(addr.AsSlice()), Zone: addr.Zone()}
	case *net.IPAddr:
		targetAddr = &net.IPAddr{IP: net.IP(addr.AsSlice()), Zone: addr.Zone()}
	default:
		return ProbeResult{}, fmt.Errorf("unexpected ICMP socket address %T", conn.LocalAddr())
	}
	// Linux ping sockets replace the identifier with their own and deliver only
	// their replies. A raw socket sees every echo reply, so it must match a
	// random identifier to keep concurrent probes apart.
	icmpID := os.Getpid() & 0xffff
	if raw {
		icmpID = 1 + mathrand.IntN(0xfffe) //nolint:gosec // G404: non-cryptographic ICMP echo identifier
	}
	var rtts []float64
	var lastSent time.Time
	buffer := make([]byte, 512)
	for seq := 1; seq <= count; seq++ {
		if !lastSent.IsZero() {
			if err := waitUntil(ctx, lastSent.Add(icmpInterval)); err != nil {
				return ProbeResult{}, err
			}
		}
		sentAt := time.Now()
		packet, err := (&icmp.Message{
			Type: echoType,
			Code: 0,
			Body: &icmp.Echo{ID: icmpID, Seq: seq, Data: []byte("vyview")},
		}).Marshal(nil)
		if err != nil {
			return ProbeResult{}, fmt.Errorf("marshal ICMP echo request: %w", err)
		}
		if _, err := conn.WriteTo(packet, targetAddr); err != nil {
			if ctx.Err() != nil {
				return ProbeResult{}, ctx.Err()
			}
			return ProbeResult{}, fmt.Errorf("send ICMP echo request: %w", err)
		}
		lastSent = sentAt

		deadline := sentAt.Add(icmpTimeout)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
			deadline = ctxDeadline
		}
		if err := conn.SetReadDeadline(deadline); err != nil {
			return ProbeResult{}, fmt.Errorf("set ICMP read deadline: %w", err)
		}
		for {
			n, source, err := conn.ReadFrom(buffer)
			if err != nil {
				if ctx.Err() != nil {
					return ProbeResult{}, ctx.Err()
				}
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					break
				}
				return ProbeResult{}, fmt.Errorf("read ICMP echo reply: %w", err)
			}
			if !sameIPAddr(source, addr) {
				continue
			}
			reply, err := icmp.ParseMessage(protocol, buffer[:n])
			if err != nil || reply.Type != replyType {
				continue
			}
			echo, ok := reply.Body.(*icmp.Echo)
			if !ok || echo.Seq != seq || (raw && echo.ID != icmpID) {
				continue
			}
			rtts = append(rtts, float64(time.Since(sentAt).Microseconds())/1000)
			break
		}
	}

	res := ProbeResult{
		Method:       "ICMP",
		HasData:      true,
		LossMeasured: true,
		LossPct:      100 * float64(count-len(rtts)) / float64(count),
		Reachable:    len(rtts) > 0,
	}
	if len(rtts) > 0 {
		res.MinMS, res.MaxMS = rtts[0], rtts[0]
		var total float64
		for _, rtt := range rtts {
			total += rtt
			if rtt < res.MinMS {
				res.MinMS = rtt
			}
			if rtt > res.MaxMS {
				res.MaxMS = rtt
			}
		}
		res.AvgMS = total / float64(len(rtts))
		res.Detail = fmt.Sprintf("ICMP min %.2f / avg %.2f / max %.2f ms (%.0f%% loss)", res.MinMS, res.AvgMS, res.MaxMS, res.LossPct)
	} else {
		res.Detail = "ICMP 100% packet loss (no echo replies received)"
	}
	return res, nil
}

func sameIPAddr(source net.Addr, target netip.Addr) bool {
	var ip net.IP
	var zone string
	switch source := source.(type) {
	case *net.IPAddr:
		ip, zone = source.IP, source.Zone
	case *net.UDPAddr:
		ip, zone = source.IP, source.Zone
	default:
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if zone != "" {
		addr = addr.WithZone(zone)
	}
	return addr == target
}

func waitUntil(ctx context.Context, deadline time.Time) error {
	delay := time.Until(deadline)
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func probeTCPFallback(ctx context.Context, ip string) (ProbeResult, bool) {
	ports := []string{"443", "53", "80"}
	var failures []string
	for _, port := range ports {
		addr := net.JoinHostPort(ip, port)
		t0 := time.Now()
		d := net.Dialer{Timeout: 800 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) {
				return ProbeResult{
					Target:    ip,
					Method:    "TCP :" + port,
					Reachable: true,
					HasData:   true,
					AvgMS:     elapsed,
					MinMS:     elapsed,
					MaxMS:     elapsed,
					Detail:    fmt.Sprintf("Host %s replied RST in %.2f ms.", ip, elapsed),
				}, true
			}
			failures = append(failures, fmt.Sprintf("TCP :%s: %v", port, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		_ = conn.Close()
		return ProbeResult{
			Target:    ip,
			Method:    "TCP :" + port,
			Reachable: true,
			HasData:   true,
			AvgMS:     elapsed,
			MinMS:     elapsed,
			MaxMS:     elapsed,
			Detail:    fmt.Sprintf("TCP connect to %s succeeded in %.2f ms.", addr, elapsed),
		}, true
	}
	return ProbeResult{Target: ip, Method: "TCP", Detail: "TCP fallback failed: " + strings.Join(failures, "; ")}, false
}

// probeDNSUDP sends a minimal 25-byte RFC 1035 DNS A query for "vyos.io" over UDP/53
// and verifies a valid DNS response header (QR=1, matching txID, RCODE=0).
func probeDNSUDP(ctx context.Context, serverIP string) ProbeResult {
	addr := net.JoinHostPort(serverIP, "53")
	d := net.Dialer{Timeout: 1500 * time.Millisecond}
	t0 := time.Now()
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return ProbeResult{
			Target:    serverIP,
			Method:    "DNS UDP",
			Reachable: false,
			HasData:   true,
			LossPct:   100,
			Detail:    "DNS dial failed: " + err.Error(),
		}
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))

	// Minimal RFC 1035 DNS query: ID=0x7679 ("vy"), RD=1, QDCOUNT=1, QNAME=vyos.io, QTYPE=A(1), QCLASS=IN(1)
	query := []byte{
		0x76, 0x79, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x04, 'v', 'y', 'o', 's', 0x02, 'i', 'o', 0x00,
		0x00, 0x01, 0x00, 0x01,
	}
	if _, err := conn.Write(query); err != nil {
		return ProbeResult{
			Target:    serverIP,
			Method:    "DNS UDP",
			Reachable: false,
			HasData:   true,
			LossPct:   100,
			Detail:    "DNS send failed: " + err.Error(),
		}
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
	if err != nil || n < 12 {
		return ProbeResult{
			Target:    serverIP,
			Method:    "DNS UDP",
			Reachable: false,
			HasData:   true,
			LossPct:   100,
			Detail:    "DNS query timed out against " + addr,
		}
	}
	rxID := binary.BigEndian.Uint16(buf[0:2])
	flags := binary.BigEndian.Uint16(buf[2:4])
	rcode := flags & 0x000f
	if rxID != 0x7679 || (flags&0x8000) == 0 || rcode != 0 {
		return ProbeResult{
			Target:    serverIP,
			Method:    "DNS UDP",
			Reachable: false,
			HasData:   true,
			AvgMS:     elapsed,
			LossPct:   100,
			Detail:    fmt.Sprintf("DNS %s returned error RCODE=%d in %.2f ms", serverIP, rcode, elapsed),
		}
	}
	return ProbeResult{
		Target:    serverIP,
		Method:    "DNS UDP",
		Reachable: true,
		HasData:   true,
		AvgMS:     elapsed,
		MinMS:     elapsed,
		MaxMS:     elapsed,
		LossPct:   0,
		Detail:    fmt.Sprintf("Resolved vyos.io via %s in %.2f ms (NOERROR)", serverIP, elapsed),
	}
}

func readFirstNameserver(root fs.FS) string {
	if root == nil {
		return ""
	}
	f, err := root.Open("etc/resolv.conf")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			if addr, err := netip.ParseAddr(fields[1]); err == nil {
				return addr.String()
			}
		}
	}
	return ""
}
