package diag

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"math"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	vyexec "github.com/mihakralj/vyview/internal/exec"
	"github.com/mihakralj/vyview/internal/ring"
)

const (
	defaultInterval = 15 * time.Second
	maxSamples      = 120 // 30 minutes at 15 s cadence
	maxHistory      = 40
	defaultUpstream = "1.1.1.1"
)

// ProbeResult holds the latest RTT and loss stats for one diagnostic target.
type ProbeResult struct {
	Name      string
	Target    string
	Method    string  // "ICMP", "DNS UDP", "TCP"
	Reachable bool
	HasData   bool
	AvgMS     float64
	MinMS     float64
	MaxMS     float64
	LossPct   float64
	Detail    string
	CheckedAt time.Time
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
	PingFn func(ctx context.Context, ip string, count int) ProbeResult
	DNSFn  func(ctx context.Context, serverIP string) ProbeResult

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
	c.PingFn = c.probeIP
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
			gwRes = c.PingFn(ctx, gwIP, 3)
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
		upRes = c.PingFn(ctx, defaultUpstream, 3)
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
		parts = append(parts, fmt.Sprintf("GW %.1f ms (%.0f%% loss)", gwRes.AvgMS, gwRes.LossPct))
	} else if gwIP != "" {
		evStatus = "Failed"
		parts = append(parts, "GW unreachable")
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
		parts = append(parts, fmt.Sprintf("1.1.1.1 %.1f ms (%.0f%% loss)", upRes.AvgMS, upRes.LossPct))
	} else {
		if evStatus == "OK" {
			evStatus = "Degraded"
		}
		parts = append(parts, "Upstream unreachable")
	}
	if (gwRes.HasData && gwRes.LossPct > 0) || (upRes.HasData && upRes.LossPct > 0) {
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
	out, err := vyexec.RunPing(ctx, ip, count)
	if parsed, ok := ParsePingOutput(string(out)); ok {
		parsed.Target = ip
		return parsed
	}
	// If ICMP sockets are blocked (e.g., ping_group_range = "1 0"), fall back to a
	// lightweight TCP connect RTT probe so /diagnostics still measures real latency.
	if res, ok := probeTCPFallback(ctx, ip); ok {
		return res
	}
	detail := "ICMP ping failed"
	if err != nil {
		detail = err.Error()
	}
	return ProbeResult{
		Target:    ip,
		Method:    "ICMP",
		Reachable: false,
		HasData:   true,
		LossPct:   100,
		Detail:    detail,
	}
}

// ParsePingOutput decodes standard Linux iputils-ping summary lines.
func ParsePingOutput(raw string) (ProbeResult, bool) {
	var res ProbeResult
	res.Method = "ICMP"
	var sawStats bool
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "packets transmitted") {
			// e.g. "3 packets transmitted, 3 received, 0% packet loss, time 404ms"
			for _, part := range strings.Split(line, ",") {
				part = strings.TrimSpace(part)
				if strings.Contains(part, "packet loss") {
					fields := strings.Fields(part)
					if len(fields) > 0 {
						pctStr := strings.TrimSuffix(fields[0], "%")
						if pct, err := strconv.ParseFloat(pctStr, 64); err == nil {
							res.LossPct = pct
							sawStats = true
						}
					}
				}
			}
		}
		if strings.HasPrefix(line, "rtt ") || strings.HasPrefix(line, "round-trip ") {
			// e.g. "rtt min/avg/max/mdev = 0.412/0.518/0.629/0.088 ms"
			eq := strings.IndexByte(line, '=')
			if eq >= 0 {
				rhs := strings.TrimSpace(line[eq+1:])
				fields := strings.Fields(rhs)
				if len(fields) > 0 {
					vals := strings.Split(fields[0], "/")
					if len(vals) >= 3 {
						res.MinMS, _ = strconv.ParseFloat(vals[0], 64)
						res.AvgMS, _ = strconv.ParseFloat(vals[1], 64)
						res.MaxMS, _ = strconv.ParseFloat(vals[2], 64)
						res.Reachable = true
						sawStats = true
					}
				}
			}
		}
	}
	if !sawStats {
		return ProbeResult{}, false
	}
	res.HasData = true
	if res.Reachable {
		res.Detail = fmt.Sprintf("ICMP min %.2f / avg %.2f / max %.2f ms (%.0f%% loss)", res.MinMS, res.AvgMS, res.MaxMS, res.LossPct)
	} else {
		res.Detail = fmt.Sprintf("ICMP 100%% packet loss (no echo replies received)")
	}
	return res, true
}

func probeTCPFallback(ctx context.Context, ip string) (ProbeResult, bool) {
	ports := []string{"443", "53", "80"}
	for _, port := range ports {
		addr := net.JoinHostPort(ip, port)
		t0 := time.Now()
		d := net.Dialer{Timeout: 800 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
		if err == nil {
			_ = conn.Close()
			return ProbeResult{
				Target:    ip,
				Method:    "TCP :" + port,
				Reachable: true,
				HasData:   true,
				AvgMS:     elapsed,
				MinMS:     elapsed,
				MaxMS:     elapsed,
				LossPct:   0,
				Detail:    fmt.Sprintf("TCP connect to %s succeeded in %.2f ms (enable net.ipv4.ping_group_range for ICMP).", addr, elapsed),
			}, true
		}
		// Connection refused still proves host reachability at L3/L4 with exact RTT!
		if strings.Contains(err.Error(), "connection refused") {
			return ProbeResult{
				Target:    ip,
				Method:    "TCP :" + port,
				Reachable: true,
				HasData:   true,
				AvgMS:     elapsed,
				MinMS:     elapsed,
				MaxMS:     elapsed,
				LossPct:   0,
				Detail:    fmt.Sprintf("Host %s replied RST in %.2f ms (enable net.ipv4.ping_group_range for ICMP).", ip, elapsed),
			}, true
		}
	}
	return ProbeResult{}, false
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
	defer conn.Close()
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
	defer f.Close()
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
