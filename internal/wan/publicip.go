package wan

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const maxPublicIPBody = 64

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// PublicIP is the address an external echo service reports for this router.
type PublicIP struct {
	Addr   string
	Source string // host of the endpoint that answered
	Err    string
}

// PublicIPLookup asks plain-text "what is my IP" endpoints over a forced address family.
type PublicIPLookup struct {
	V4, V6  []string
	Timeout time.Duration // per endpoint
	Client  func(network string) *http.Client
}

// DefaultPublicIPLookup uses ipify, ident.me, and SeeIP, in that order.
func DefaultPublicIPLookup() *PublicIPLookup {
	return &PublicIPLookup{
		V4:      []string{"https://api.ipify.org", "https://4.ident.me", "https://ipv4.seeip.org"},
		V6:      []string{"https://api6.ipify.org", "https://6.ident.me", "https://ipv6.seeip.org"},
		Timeout: 3 * time.Second,
		Client:  familyClient,
	}
}

func familyClient(network string) *http.Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout:    3 * time.Second,
			ResponseHeaderTimeout:  3 * time.Second,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Lookup returns the first valid public address of the given family (4 or 6).
func (l *PublicIPLookup) Lookup(ctx context.Context, family int) PublicIP {
	if l == nil {
		return PublicIP{Err: "Not checked"}
	}
	endpoints, network := l.V4, "tcp4"
	if family == 6 {
		endpoints, network = l.V6, "tcp6"
	}
	if len(endpoints) == 0 || l.Client == nil {
		return PublicIP{Err: "Not checked"}
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	client := l.Client(network)
	var last string
	unreachable := 0
	for _, endpoint := range endpoints {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" {
			last = "invalid endpoint"
			continue
		}
		addr, err := fetchPublicIP(ctx, client, endpoint, timeout, family)
		if err == nil {
			return PublicIP{Addr: addr.String(), Source: u.Host}
		}
		if noRoute(err) {
			unreachable++
		}
		last = u.Host + ": " + err.Error()
	}
	if unreachable == len(endpoints) {
		return PublicIP{Err: fmt.Sprintf("No IPv%d connectivity", family)}
	}
	return PublicIP{Err: last}
}

func fetchPublicIP(ctx context.Context, client *http.Client, endpoint string, timeout time.Duration, family int) (netip.Addr, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("User-Agent", "vyview")
	req.Header.Set("Accept", "text/plain")
	resp, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPublicIPBody+1))
	if err != nil {
		return netip.Addr{}, err
	}
	if len(body) > maxPublicIPBody {
		return netip.Addr{}, fmt.Errorf("unexpected response")
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(string(body)))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("unexpected response")
	}
	addr = addr.WithZone("")
	if (family == 4) != addr.Is4() || addr.Is4In6() {
		return netip.Addr{}, fmt.Errorf("answered with the wrong address family")
	}
	if !IsPublicAddr(addr) {
		return netip.Addr{}, fmt.Errorf("answered with non-public %s", addr)
	}
	return addr, nil
}

// IsPublicAddr reports whether addr is globally routable unicast space.
func IsPublicAddr(addr netip.Addr) bool {
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() && !cgnatPrefix.Contains(addr)
}

// IsSharedAddr reports whether addr is in the RFC 6598 carrier-grade NAT range.
func IsSharedAddr(addr netip.Addr) bool { return cgnatPrefix.Contains(addr) }

func noRoute(err error) bool {
	msg := err.Error()
	for _, s := range []string{"network is unreachable", "no route to host", "cannot assign requested address", "address family not supported"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}
