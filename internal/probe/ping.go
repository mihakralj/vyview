package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/diag"
)

const (
	maxPingCount = 5
	// pingMinGap bounds how often one target is pinged, whatever the caller asks.
	pingMinGap = 2 * time.Second
)

// kernelDefaultGateways returns the gateways of the main table's default routes.
func kernelDefaultGateways() ([]netip.Addr, error) {
	buf, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	v4, v6 := collect.ParseDefaultRoutes(buf, nil)
	for _, route := range []*collect.DefaultRoute{v4, v6} {
		if route == nil {
			continue
		}
		if addr, err := netip.ParseAddr(route.Gateway); err == nil {
			out = append(out, addr.Unmap())
		}
	}
	return out, nil
}

// pingTargetAllowed admits only the current default gateways and vyview's fixed
// upstream anchor, so the probe's raw socket cannot be aimed anywhere else.
// When a gateway or target carries an IPv6 zone ID, both zones must match
// strictly so callers cannot steer probes to arbitrary interfaces or bypass
// rate limiting with fabricated zone suffixes.
func pingTargetAllowed(target netip.Addr, gateways []netip.Addr) bool {
	if target.Zone() == "" && target == netip.MustParseAddr(diag.DefaultUpstream) {
		return true
	}
	for _, gw := range gateways {
		if target == gw {
			return true
		}
		// Allow an unzoned link-local gateway match only if the kernel gateway
		// itself had no zone recorded and the target also has no zone.
		if target.Zone() == "" && gw.Zone() == "" && gw == target {
			return true
		}
	}
	return false
}

const maxPingLimiterEntries = 128

type pingLimiter struct {
	mu   sync.Mutex
	last map[netip.Addr]time.Time
}

func (l *pingLimiter) allow(target netip.Addr, now time.Time) bool {
	key := target.WithZone("")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[netip.Addr]time.Time{}
	}
	if last, ok := l.last[key]; ok && now.Sub(last) < pingMinGap {
		return false
	}
	if len(l.last) >= maxPingLimiterEntries {
		for k, ts := range l.last {
			if now.Sub(ts) >= pingMinGap {
				delete(l.last, k)
			}
		}
		if len(l.last) >= maxPingLimiterEntries {
			return false
		}
	}
	l.last[key] = now
	return true
}

func (s *Server) handlePing(limiter *pingLimiter) http.HandlerFunc {
	pingFn := s.PingFn
	if pingFn == nil {
		pingFn = diag.ProbeICMPRaw
	}
	gatewaysFn := s.GatewaysFn
	if gatewaysFn == nil {
		gatewaysFn = kernelDefaultGateways
	}
	return func(w http.ResponseWriter, r *http.Request) {
		target, err := netip.ParseAddr(r.URL.Query().Get("target"))
		if err != nil {
			http.Error(w, "invalid target", http.StatusBadRequest)
			return
		}
		target = target.Unmap()
		count, err := strconv.Atoi(r.URL.Query().Get("count"))
		if err != nil || count < 1 || count > maxPingCount {
			http.Error(w, "invalid count", http.StatusBadRequest)
			return
		}
		gateways, err := gatewaysFn()
		if err != nil {
			http.Error(w, "routes unavailable", http.StatusServiceUnavailable)
			return
		}
		if !pingTargetAllowed(target, gateways) {
			http.Error(w, "target is not a default gateway", http.StatusForbidden)
			return
		}
		if !limiter.allow(target, time.Now()) {
			http.Error(w, "too frequent", http.StatusTooManyRequests)
			return
		}
		res, err := pingFn(r.Context(), target.String(), count)
		if err != nil {
			http.Error(w, "icmp unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(res)
	}
}

// Ping asks vyview-probe for an ICMP echo measurement of a default gateway or
// the fixed upstream anchor.
func (c *Client) Ping(ctx context.Context, target string, count int) (diag.ProbeResult, error) {
	var out diag.ProbeResult
	// count echoes at most 1 s apart, plus the socket round trip.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(count+2)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://probe/v1/ping?"+url.Values{"target": {target}, "count": {strconv.Itoa(count)}}.Encode(), nil)
	if err != nil {
		return out, err
	}
	resp, err := c.ping.Do(req)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, errors.Join(ErrUnavailable, err)
	}
	return out, nil
}
