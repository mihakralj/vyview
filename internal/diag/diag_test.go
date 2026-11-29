package diag

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/system"
)

func TestParsePingOutput(t *testing.T) {
	raw := `PING 192.168.1.1 (192.168.1.1) 56(84) bytes of data.
64 bytes from 192.168.1.1: icmp_seq=1 ttl=64 time=0.512 ms
64 bytes from 192.168.1.1: icmp_seq=2 ttl=64 time=0.618 ms
64 bytes from 192.168.1.1: icmp_seq=3 ttl=64 time=0.410 ms

--- 192.168.1.1 ping statistics ---
3 packets transmitted, 3 received, 0% packet loss, time 404ms
rtt min/avg/max/mdev = 0.410/0.513/0.618/0.085 ms
`
	res, ok := ParsePingOutput(raw)
	if !ok || !res.Reachable || res.LossPct != 0 || res.AvgMS != 0.513 {
		t.Fatalf("unexpected ping parse: ok=%v %+v", ok, res)
	}

	lossRaw := `--- 192.168.1.1 ping statistics ---
3 packets transmitted, 0 received, 100% packet loss, time 2050ms
`
	res2, ok := ParsePingOutput(lossRaw)
	if !ok || res2.Reachable || res2.LossPct != 100 {
		t.Fatalf("unexpected 100%% loss parse: ok=%v %+v", ok, res2)
	}
}

func TestCollectorProbeOnceAndSeries(t *testing.T) {
	store := ring.NewStore(16)
	store.Record(time.Now(), system.Snapshot{Hostname: "vyos"}, collect.InterfaceSnapshot{
		DefaultRoute: &collect.DefaultRoute{Family: 4, Gateway: "192.168.1.1", IfName: "eth0"},
	})

	c := NewCollector(store)
	c.root = fstest.MapFS{
		"etc/resolv.conf": {Data: []byte("nameserver 192.168.1.1\n")},
	}
	c.PingFn = func(_ context.Context, ip string, _ int) ProbeResult {
		if ip == "192.168.1.1" {
			return ProbeResult{Target: ip, Method: "ICMP", Reachable: true, HasData: true, AvgMS: 0.8, MinMS: 0.7, MaxMS: 0.9, LossPct: 0}
		}
		return ProbeResult{Target: ip, Method: "ICMP", Reachable: true, HasData: true, AvgMS: 8.4, MinMS: 8.0, MaxMS: 9.0, LossPct: 0}
	}
	c.DNSFn = func(_ context.Context, ip string) ProbeResult {
		return ProbeResult{Target: ip, Method: "DNS UDP", Reachable: true, HasData: true, AvgMS: 12.2, MinMS: 12.2, MaxMS: 12.2, LossPct: 0}
	}

	c.ProbeOnce(context.Background())
	c.ProbeOnce(context.Background())

	snap := c.Latest()
	if !snap.HasRun || !snap.Gateway.Reachable || snap.Gateway.AvgMS != 0.8 || snap.DNS.AvgMS != 12.2 || snap.Upstream.AvgMS != 8.4 {
		t.Fatalf("unexpected diag snapshot: %+v", snap)
	}
	if len(snap.History) != 2 {
		t.Fatalf("expected 2 history events, got %d", len(snap.History))
	}
	ts, gw, up, dns := c.QueryRTT()
	if len(ts) != 2 || gw[1] != 0.8 || up[1] != 8.4 || dns[1] != 12.2 {
		t.Fatalf("unexpected RTT series: ts=%v gw=%v up=%v dns=%v", ts, gw, up, dns)
	}
}
