// Package wan collects the on-demand WAN vitals shown at the top of /internet:
// public addresses, upstream DNS resolvers, NTP sources, and hourly bandwidth runs.
package wan

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	resolvConfPath   = "etc/resolv.conf"
	recursorConfPath = "run/pdns-recursor/recursor.conf"
	maxResolvers     = 16
)

// ForwardZone is one entry of a PowerDNS recursor forward-zones file.
type ForwardZone struct {
	Zone    string
	Recurse bool // '+' prefix: forward with RD set (forward-zones-recurse)
	Servers []netip.AddrPort
}

// Resolver is one DNS server the router depends on, with its probe result.
type Resolver struct {
	Role      string // Router recursor, System resolver, Forwarder, Zone forwarder
	Server    string // bare IP for port 53, otherwise ip:port
	Zone      string // "" for system resolvers, "." for the catch-all forwarder
	Protocol  string // DNS, DNS :<port>, DoT, Local proxy :<port>
	Addr      netip.AddrPort
	Answered  bool
	LatencyMs float64
	Probe     string // "query" or "TCP connect"
	Err       string
}

// DNSSetup is the router's resolver chain as configured on disk.
type DNSSetup struct {
	Mode      string // Forwarding, Full recursion, System resolvers
	Resolvers []Resolver
}

// ParseResolvConf returns the valid nameserver addresses in order.
func ParseResolvConf(raw []byte) []netip.Addr {
	var out []netip.Addr
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		if a, err := netip.ParseAddr(fields[1]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// ParseForwardZones parses `[+]zone=server[,;]server...` lines; servers are ip, ip:port, or [v6]:port.
func ParseForwardZones(raw []byte) []ForwardZone {
	var out []ForwardZone
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		zone, servers, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		z := ForwardZone{Zone: strings.TrimSpace(zone)}
		if strings.HasPrefix(z.Zone, "+") {
			z.Recurse = true
			z.Zone = strings.TrimSpace(z.Zone[1:])
		}
		if z.Zone == "" {
			continue
		}
		for _, s := range strings.FieldsFunc(servers, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' }) {
			if ap, ok := parseServer(s); ok {
				z.Servers = append(z.Servers, ap)
			}
		}
		if len(z.Servers) > 0 {
			out = append(out, z)
		}
	}
	return out
}

func parseServer(s string) (netip.AddrPort, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap, true
	}
	if a, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		return netip.AddrPortFrom(a, 53), true
	}
	return netip.AddrPort{}, false
}

func parseKeyValues(raw []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// ReadDNSSetup reads /etc/resolv.conf and, when the VyOS DNS forwarding service
// (PowerDNS recursor) is running, its generated forward-zones file.
func ReadDNSSetup(root fs.FS) DNSSetup {
	resolvRaw, _ := fs.ReadFile(root, resolvConfPath)
	recursorRaw, recErr := fs.ReadFile(root, recursorConfPath)
	hasRecursor := recErr == nil

	setup := DNSSetup{Mode: "System resolvers"}
	for _, a := range ParseResolvConf(resolvRaw) {
		role := "System resolver"
		if a.IsLoopback() {
			role = "Local resolver"
			if hasRecursor {
				role = "Router recursor"
			}
		}
		setup.Resolvers = append(setup.Resolvers, newResolver(role, "", netip.AddrPortFrom(a, 53), true))
	}
	if !hasRecursor {
		if len(setup.Resolvers) > maxResolvers {
			setup.Resolvers = setup.Resolvers[:maxResolvers]
		}
		return setup
	}

	setup.Mode = "Full recursion"
	conf := parseKeyValues(recursorRaw)
	dot := !strings.EqualFold(conf["dot-to-port-853"], "no")
	if path := strings.TrimPrefix(conf["forward-zones-file"], "/"); path != "" && fs.ValidPath(path) {
		raw, _ := fs.ReadFile(root, path)
		for _, z := range ParseForwardZones(raw) {
			role := "Zone forwarder"
			if z.Zone == "." {
				role = "Forwarder"
				setup.Mode = "Forwarding"
			}
			for _, s := range z.Servers {
				setup.Resolvers = append(setup.Resolvers, newResolver(role, z.Zone, s, dot))
			}
		}
	}
	if len(setup.Resolvers) > maxResolvers {
		setup.Resolvers = setup.Resolvers[:maxResolvers]
	}
	return setup
}

func newResolver(role, zone string, ap netip.AddrPort, dot bool) Resolver {
	r := Resolver{Role: role, Zone: zone, Addr: ap, Server: ap.Addr().String(), Protocol: "DNS"}
	port := ap.Port()
	if port != 53 {
		r.Server = ap.String()
	}
	switch {
	case port == 853 && dot:
		r.Protocol = "DoT"
	case port != 53 && ap.Addr().IsLoopback():
		r.Protocol = "Local proxy :" + strconv.Itoa(int(port))
	case port != 53:
		r.Protocol = "DNS :" + strconv.Itoa(int(port))
	}
	return r
}

// ProbeResolver measures one resolver: a DNS query over UDP, or the TCP connect
// time for DoT (vyview does not hold the forwarder's TLS identity).
func ProbeResolver(ctx context.Context, r Resolver) (time.Duration, error) {
	const timeout = 2 * time.Second
	if r.Protocol == "DoT" {
		start := time.Now()
		d := net.Dialer{Timeout: timeout}
		conn, err := d.DialContext(ctx, "tcp", r.Addr.String())
		if err != nil {
			return 0, err
		}
		elapsed := time.Since(start)
		_ = conn.Close()
		return elapsed, nil
	}
	qname, qtype := "vyos.io", uint16(1)
	if r.Zone != "" && r.Zone != "." {
		qname, qtype = r.Zone, 6 // SOA of the forwarded zone apex
	}
	return QueryDNS(ctx, r.Addr, qname, qtype, timeout)
}

// QueryDNS sends one recursive query over UDP and returns the round-trip time.
// NOERROR and NXDOMAIN count as answers; other response codes are errors.
func QueryDNS(ctx context.Context, server netip.AddrPort, qname string, qtype uint16, timeout time.Duration) (time.Duration, error) {
	var idBuf [2]byte
	if _, err := rand.Read(idBuf[:]); err != nil {
		return 0, err
	}
	id := binary.BigEndian.Uint16(idBuf[:])
	query, err := buildQuery(id, qname, qtype)
	if err != nil {
		return 0, err
	}
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(server))
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	start := time.Now()
	if _, err := conn.Write(query); err != nil {
		return 0, err
	}
	buf := make([]byte, 1232)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return 0, errors.New("timeout")
			}
			return 0, err
		}
		if n < 12 || binary.BigEndian.Uint16(buf[0:2]) != id || buf[2]&0x80 == 0 {
			continue
		}
		elapsed := time.Since(start)
		switch rcode := buf[3] & 0x0f; rcode {
		case 0, 3:
			return elapsed, nil
		case 2:
			return 0, errors.New("SERVFAIL")
		case 5:
			return 0, errors.New("REFUSED")
		default:
			return 0, fmt.Errorf("rcode %d", rcode)
		}
	}
}

func buildQuery(id uint16, qname string, qtype uint16) ([]byte, error) {
	msg := make([]byte, 12, 12+len(qname)+6)
	binary.BigEndian.PutUint16(msg[0:2], id)
	binary.BigEndian.PutUint16(msg[2:4], 0x0100) // RD
	binary.BigEndian.PutUint16(msg[4:6], 1)
	for _, label := range strings.Split(strings.TrimSuffix(qname, "."), ".") {
		if label == "" || len(label) > 63 {
			return nil, fmt.Errorf("invalid query name %q", qname)
		}
		msg = append(msg, byte(len(label))) //nolint:gosec // G115: DNS label length checked <= 63 above
		msg = append(msg, label...)
	}
	msg = append(msg, 0, byte(qtype>>8), byte(qtype&0xff), 0, 1) //nolint:gosec // G115: explicit low-byte mask
	return msg, nil
}
