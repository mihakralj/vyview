package live

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/diag"
	"github.com/mihakralj/vyview/internal/logs"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/routing"
	"github.com/mihakralj/vyview/internal/services"
	"github.com/mihakralj/vyview/internal/sse"
	"github.com/mihakralj/vyview/internal/system"
)

func TestLiveProviderHTTPViews(t *testing.T) {
	store := ring.NewStore(60)
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	uptime := 90061.0
	crit := 95.0

	sys0 := system.Snapshot{
		Hostname:     "vyos-mono",
		OSPrettyName: "VyOS 1.5-rolling",
		Kernel:       "6.18.2-vyos",
		CPUModel:     "Mono Gateway LS1046A",
		UptimeSeconds: &uptime,
		Load:         &[3]float64{0.25, 0.20, 0.15},
		Memory:       &system.Memory{TotalBytes: 8 << 30, AvailableBytes: 6 << 30},
		CPUs: []system.CPUStat{
			{Name: "cpu", User: 100, Idle: 900},
			{Name: "cpu0", User: 50, Idle: 450},
			{Name: "cpu1", User: 50, Idle: 450},
		},
		Thermals:   []system.ThermalSensor{{Name: "tmp431 #1 · remote", TempC: 54.5, CritC: &crit}},
		PowerRails: []system.PowerSensor{{Name: "USB Power Delivery", Watts: 10.8, Volts: 1.25, Amps: 0.033}},
		Storage:    []system.BlockWear{{Device: "mmcblk0", Model: "BGND3R", LifeTimeRaw: "0x02 0x03", TypeAPct: "10–20%", TypeBPct: "20–30%", MaxPct: 30, PreEOL: "Normal"}},
		Conntrack: &system.ConntrackCount{Count: 4200, Max: 262144},
	}
	sys1 := sys0
	sys1.CPUs = []system.CPUStat{
		{Name: "cpu", User: 120, Idle: 980},
		{Name: "cpu0", User: 65, Idle: 485},
		{Name: "cpu1", User: 55, Idle: 495},
	}

	makeNet := func(rxB, txB, rxErr uint64) collect.InterfaceSnapshot {
		return collect.InterfaceSnapshot{
			DefaultRoute: &collect.DefaultRoute{Family: 4, Gateway: "10.99.50.1", IfIndex: 25, IfName: "pppoe10"},
			Interfaces: []collect.Interface{
				{
					Index: 3, Name: "eth0", Kind: "Ethernet", Group: "Physical & L2",
					Description: "MGMT", AltName: "end1", AdminUp: true, LinkUp: true, State: "Up", SL: "u/u",
					MTU: 1500, MAC: "e8:f6:d7:00:16:00", SpeedMbps: 1000, Duplex: "full", VRF: "default",
					Addresses: []collect.Address{{CIDR: "192.168.1.185/16", Scope: "IPv4", Meta: "DHCP · 22h"}},
					HasStats:  true, Counters: collect.Counters{RxBytes: rxB / 10, TxBytes: txB / 10},
				},
				{
					Index: 5, Name: "eth3", Kind: "Ethernet", Group: "Physical & L2",
					Description: "SFP+ left", AdminUp: true, LinkUp: true, State: "Up", SL: "u/u",
					MTU: 1500, MAC: "e8:f6:d7:00:16:02", SpeedMbps: 10000, Duplex: "full", VRF: "default",
					HasStats: true, Counters: collect.Counters{RxBytes: rxB, TxBytes: txB, RxErrors: rxErr},
				},
				{
					Index: 25, Name: "pppoe10", Kind: "PPPoE", Group: "Physical & L2",
					Parent: "eth3", Depth: 1, AdminUp: true, LinkUp: true, State: "Up", SL: "u/u",
					MTU: 1492, MAC: "n/a", VRF: "default",
					Addresses: []collect.Address{{CIDR: "10.99.50.16", Scope: "IPv4", Peer: "10.99.50.1/32"}},
					HasStats:  true, Counters: collect.Counters{RxBytes: rxB, TxBytes: txB},
				},
				{
					Index: 7, Name: "pim6reg", Kind: "Kernel", Group: "Loopback & Control", KernelInternal: true,
					AdminUp: true, LinkUp: true, State: "Up", SL: "u/u", MTU: 1452, VRF: "default",
				},
			},
		}
	}

	store.Record(t0, sys0, makeNet(1_000_000, 500_000, 0))
	store.Record(t0.Add(time.Second), sys1, makeNet(13_500_000, 3_000_000, 2))
	store.Record(t0.Add(2*time.Second), sys1, makeNet(26_000_000, 5_500_000, 2))

	handler, err := demo.HandlerWithProvider(NewProvider(store))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path        string
		want        []string
		forbid      []string
	}{
		{
			path:   "/",
			want:   []string{"vyos-mono", "Live", "Interfaces", "eth0", "eth3", "pppoe10", "54 °C", "10.8 W"},
			forbid: []string{"Demo data", "Example gateway", "demo-router", "WAN · pppoe10", "WAN · eth0"},
		},
		{
			path:   "/interfaces",
			want:   []string{"eth0", "192.168.1.185/16", "DHCP · 22h", "pppoe10", "10.99.50.1/32", "2 rx err"},
			forbid: []string{"pim6reg", "Demo data"},
		},
		{
			path:   "/interfaces/eth3",
			want:   []string{"eth3", "10G full · SFP&#43;", "rx_bytes"},
			forbid: []string{"Fixture ·"},
		},
		{
			path:   "/system",
			want:   []string{"tmp431 #1 · remote", "54.5 °C", "USB Power Delivery", "10.80 W", "Per-core CPU utilization"},
			forbid: []string{"Example core utilization"},
		},
		{
			path:   "/system?tab=storage",
			want:   []string{"mmcblk0", "20–30%", "VyOS 1.5-rolling"},
			forbid: []string{"Example EXT_CSD"},
		},
		{
			path:   "/health",
			want:   []string{"Interface faults · eth3", "2 rx err"},
			forbid: []string{"phone peer"},
		},
		{
			path:   "/conntrack",
			want:   []string{"vyview-probe"},
			forbid: []string{"Flow 41"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", tc.path, rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("GET %s: missing expected substring %q", tc.path, w)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(body, f) {
					t.Errorf("GET %s: found forbidden demo/internal substring %q", tc.path, f)
				}
			}
		})
	}
}

func TestLiveSSEPatchStream(t *testing.T) {
	store := ring.NewStore(10)
	hub := sse.NewHub()
	store.Record(time.Now(), system.Snapshot{Hostname: "vyos-sse"}, collect.InterfaceSnapshot{
		Interfaces: []collect.Interface{
			{Index: 1, Name: "eth0", Kind: "Ethernet", Group: "Physical & L2", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true, MTU: 1500, VRF: "default"},
		},
	})
	handler, err := demo.HandlerWithProvider(NewProviderWithHub(store, hub))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/events?path=/interfaces", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(rec, req)
		close(done)
	}()

	time.Sleep(30 * time.Millisecond)
	hub.Notify()
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done

	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	body := rec.Body.String()
	if strings.Count(body, "event: tick") < 2 || !strings.Contains(body, "event: patch") || !strings.Contains(body, "eth0") {
		t.Fatalf("expected SSE patch + tick events containing eth0, got: %q", body[:min(len(body), 400)])
	}

	// Verify /api/series and /api/export (CSV & JSON) including 30d/90d ranges.
	for _, metric := range []string{"iface:eth0", "iface:all"} {
		serRec := httptest.NewRecorder()
		handler.ServeHTTP(serRec, httptest.NewRequest("GET", "/api/series?metric="+metric+"&range=live", nil))
		if serRec.Code != http.StatusOK || !strings.Contains(serRec.Body.String(), `"metric":"`+metric+`"`) || !strings.Contains(serRec.Body.String(), `"unit":"bps"`) || !strings.Contains(serRec.Body.String(), `"mode":"btop"`) {
			t.Fatalf("unexpected /api/series(%s) response: %d %s", metric, serRec.Code, serRec.Body.String())
		}
	}
	csvRec := httptest.NewRecorder()
	handler.ServeHTTP(csvRec, httptest.NewRequest("GET", "/api/export?metric=iface:all&range=30d&format=csv", nil))
	if csvRec.Code != http.StatusOK || !strings.Contains(csvRec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(csvRec.Body.String(), "timestamp_utc,TX_bps,RX_bps") {
		t.Fatalf("unexpected CSV export: %d %q %s", csvRec.Code, csvRec.Header().Get("Content-Type"), csvRec.Body.String())
	}
	jsonRec := httptest.NewRecorder()
	handler.ServeHTTP(jsonRec, httptest.NewRequest("GET", "/api/export?metric=iface:all&range=90d&format=json", nil))
	if jsonRec.Code != http.StatusOK || !strings.Contains(jsonRec.Header().Get("Content-Type"), "application/json") || !strings.Contains(jsonRec.Body.String(), `"range":"90d"`) {
		t.Fatalf("unexpected JSON export: %d %s", jsonRec.Code, jsonRec.Body.String())
	}
}

func TestLiveConfigAndLogsPages(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{Hostname: "vyos-cfg"}, collect.InterfaceSnapshot{})

	priorCfg := "interfaces {\n  ethernet eth0 {\n    description \"Old\"\n  }\n}\nsystem {\n  login {\n    user vyos {\n      authentication {\n        encrypted-password \"OLD-SECRET\"\n      }\n    }\n  }\n}\n"
	activeCfg := "interfaces {\n  ethernet eth0 {\n    description \"New\"\n  }\n}\nsystem {\n  login {\n    user vyos {\n      authentication {\n        encrypted-password \"NEW-SECRET\"\n      }\n    }\n  }\n}\n"
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(priorCfg))
	_ = gw.Close()

	prov := NewProvider(store)
	prov.ConfigRoot = fstest.MapFS{
		"config/config.boot":              {Data: []byte(activeCfg)},
		"config/archive/commits":          {Data: []byte("|1795752057|vyos|cli|Update description|\n|1795751707|root|vyos-boot-config-loader|commit|\n")},
		"config/archive/config.boot.1.gz": {Data: gzBuf.Bytes()},
	}
	prov.JournalFn = func(_ context.Context, _ int, _ string) (logs.Snapshot, error) {
		return logs.ParseJSONLines([]byte(`{"PRIORITY":"4","__REALTIME_TIMESTAMP":"1795840300000000","_SYSTEMD_UNIT":"kea-dhcp4.service","MESSAGE":"Pool warning"}`+"\n"), time.Now().UTC()), nil
	}

	handler, err := demo.HandlerWithProvider(prov)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path   string
		want   []string
		forbid []string
	}{
		{"/config", []string{"Running configuration tree", "[REDACTED]", "/interfaces/eth0"}, []string{"NEW-SECRET", "OLD-SECRET"}},
		{"/config?tab=set", []string{"set interfaces ethernet eth0 description", "[REDACTED]"}, []string{"NEW-SECRET"}},
		{"/config?tab=diff", []string{"Old", "New", "•••••• (changed)"}, []string{"NEW-SECRET", "OLD-SECRET"}},
		{"/config?tab=history", []string{"Revision r0", "vyos", "CLI", "Update description"}, nil},
		{"/logs", []string{"kea-dhcp4", "Pool warning", "Journal entries per bucket"}, nil},
		{"/logs?tab=events", []string{"Commit r0", "Pool warning"}, nil},
		{"/", []string{"Commit r0", "kea-dhcp4"}, nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", tc.path, rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("GET %s: missing %q", tc.path, w)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(body, f) {
					t.Errorf("GET %s: leaked forbidden %q", tc.path, f)
				}
			}
		})
	}
}

func TestLiveRoutingClientsServicesFirewallDataplane(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{
		Hostname:  "vyos-rt",
		Conntrack: &system.ConntrackCount{Count: 1500, Max: 262144},
	}, collect.InterfaceSnapshot{
		DefaultRoute: &collect.DefaultRoute{Family: 4, Gateway: "192.168.1.1", IfIndex: 3, IfName: "eth0"},
		Interfaces: []collect.Interface{
			{Index: 3, Name: "eth0", Kind: "Ethernet", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true, SpeedMbps: 1000, MTU: 1500, VRF: "default"},
		},
		Neighbors: []collect.Neighbor{
			{IP: "192.168.1.165", Family: 4, MAC: "be:85:68:c5:ca:8b", RandomizedMAC: true, IfName: "eth0", State: "Delay"},
		},
	})

	prov := NewProvider(store)
	prov.ConfigRoot = fstest.MapFS{
		"config/config.boot": {Data: []byte("firewall {\n  flowtable FT {\n    interface \"eth3\"\n    offload \"hardware\"\n  }\n  ipv4 {\n    forward {\n      filter {\n        rule 10 {\n          action \"offload\"\n          offload-target \"FT\"\n        }\n      }\n    }\n  }\n}\n")},
	}
	prov.RoutingFn = func(_ context.Context) (routing.Snapshot, error) {
		return routing.Snapshot{
			Routes: []routing.Route{{Prefix: "10.99.20.0/24", Family: 4, Protocol: "CONNECTED", VRF: "default", NextHop: "On-link", Interface: "eth4.20", Installed: true}},
		}, nil
	}
	prov.ServicesFn = func(_ context.Context) services.Snapshot {
		return services.Snapshot{
			Chrony: &services.ChronyStatus{Reference: "216.239.35.8", Stratum: 2, OffsetMs: -0.03, Leap: "Normal"},
			Units:  []services.UnitStatus{{Unit: "frr.service", DisplayName: "FRR routing suite", Active: "active", SubState: "running"}},
		}
	}

	handler, err := demo.HandlerWithProvider(prov)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/routing?tab=routes&ip=10.99.20.113", []string{"10.99.20.0/24", "CONNECTED", "eth4.20"}},
		{"/clients?tab=neighbors", []string{"192.168.1.165", "Private MAC (LAA)", "eth0"}},
		{"/topology", []string{"vyos-rt", "Default gateway (192.168.1.1)", "1 neighbors"}},
		{"/services", []string{"NTP (chrony)", "216.239.35.8", "FRR routing suite"}},
		{"/conntrack", []string{"vyview-probe"}},
		{"/firewall", []string{"Rule 10", "target FT", "offload"}},
		{"/firewall?tab=flowtables", []string{"Flowtable FT", "hardware", "eth3"}},
		{"/dataplane", []string{"Flowtable FT", "hardware offload", "1,500"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", tc.path, rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("GET %s: missing %q", tc.path, w)
				}
			}
		})
	}
}

func TestLiveTopTalkersAndDiagnostics(t *testing.T) {
	dir, err := os.MkdirTemp("", "vyp-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctFile := filepath.Join(dir, "ct")
	ctData := "ipv4 2 tcp 6 300 ESTABLISHED src=192.168.1.101 dst=1.1.1.1 sport=50000 dport=443 packets=120 bytes=64000 src=1.1.1.1 dst=203.0.113.5 sport=443 dport=50000 packets=400 bytes=512000 [ASSURED] [HW_OFFLOAD] mark=0 use=2\n"
	if err := os.WriteFile(ctFile, []byte(ctData), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "p.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := &probe.Server{ConntrackPath: ctFile}
	go func() { _ = srv.ListenAndServe(ctx, sock) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	store := ring.NewStore(16)
	store.Record(time.Now(), system.Snapshot{Hostname: "vyos-mono"}, collect.InterfaceSnapshot{
		DefaultRoute: &collect.DefaultRoute{Family: 4, Gateway: "192.168.1.1", IfIndex: 2, IfName: "eth0"},
		Interfaces: []collect.Interface{
			{Index: 2, Name: "eth0", Kind: "Ethernet", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true, SpeedMbps: 1000, MTU: 1500, VRF: "default", Addresses: []collect.Address{{CIDR: "192.168.1.185/24", Scope: "IPv4"}}},
		},
		Neighbors: []collect.Neighbor{
			{IP: "192.168.1.101", Family: 4, MAC: "aa:bb:cc:dd:ee:01", IfName: "eth0", State: "Reachable"},
		},
	})

	diagCol := diag.NewCollector(store)
	diagCol.PingFn = func(_ context.Context, ip string, _ int) diag.ProbeResult {
		if ip == "192.168.1.1" {
			return diag.ProbeResult{Target: ip, Method: "ICMP", Reachable: true, HasData: true, AvgMS: 0.7, MinMS: 0.5, MaxMS: 0.9, LossPct: 0, Detail: "ICMP OK"}
		}
		return diag.ProbeResult{Target: ip, Method: "ICMP", Reachable: true, HasData: true, AvgMS: 9.2, MinMS: 8.8, MaxMS: 9.6, LossPct: 0, Detail: "ICMP OK"}
	}
	diagCol.DNSFn = func(_ context.Context, ip string) diag.ProbeResult {
		return diag.ProbeResult{Target: ip, Method: "DNS UDP", Reachable: true, HasData: true, AvgMS: 4.5, MinMS: 4.5, MaxMS: 4.5, LossPct: 0, Detail: "DNS OK"}
	}
	diagCol.ProbeOnce(ctx)

	prov := NewProvider(store)
	prov.Probe = probe.NewClient(sock)
	prov.Diag = diagCol
	prov.ConfigRoot = fstest.MapFS{
		"run/kea/dhcp4-leases.csv": {Data: []byte("address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state\n192.168.1.101,aa:bb:cc:dd:ee:01,,3600,4102444800,1,0,0,workstation,0\n")},
	}

	handler, err := demo.HandlerWithProvider(prov)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/", []string{"workstation", "192.168.1.101", "500.0 KiB", "62.5 KiB", "0.7 ms", "0%"}},
		{"/clients", []string{"workstation", "192.168.1.101", "500.0 KiB", "1/1 offloaded"}},
		{"/clients?tab=neighbors", []string{"workstation", "aa:bb:cc:dd:ee:01"}},
		{"/diagnostics", []string{"1. Physical WAN link", "3. Default gateway", "0.7 ms", "4.5 ms", "9.2 ms", `data-metric="diag:rtt"`}},
		{"/diagnostics?tab=targets", []string{"Default gateway", "DNS resolver", "Upstream internet", "ICMP"}},
		{"/diagnostics?tab=history", []string{"WAN connectivity check", "GW 0.7 ms"}},
		{"/api/series?metric=diag:rtt&range=live", []string{`"metric":"diag:rtt"`, `"unit":"ms"`, `"Gateway"`, `"Upstream"`, `"DNS"`}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", tc.path, rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("GET %s: missing %q", tc.path, w)
				}
			}
		})
	}
}

func TestLiveFirewallMatrixSecurityAndServicesDepth(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{Hostname: "vyos-sec"}, collect.InterfaceSnapshot{
		Interfaces: []collect.Interface{
			{Index: 2, Name: "eth4", Kind: "Ethernet", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true, Addresses: []collect.Address{{CIDR: "192.168.10.1/24", Scope: "IPv4"}}},
			{Index: 3, Name: "vti0", Kind: "IPsec", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true},
		},
	})

	prov := NewProvider(store)
	prov.PodmanSock = "/nonexistent/podman.sock"
	prov.ConfigRoot = fstest.MapFS{
		"config/config.boot": {Data: []byte(`firewall {
  ipv4 {
    name LAN-TO-WAN {
      default-action "accept"
      rule 10 {
        action "drop"
      }
    }
  }
  zone WAN {
    default-action "drop"
    from LAN {
      firewall {
        name "LAN-TO-WAN"
      }
    }
  }
  zone LAN {
    default-action "drop"
  }
  zone LOCAL {
    local-zone
    default-action "drop"
  }
}
service {
  ssh {
    disable-password-authentication
    listen-address "192.168.10.1"
  }
  dhcp-server {
    shared-network-name LAN {
      subnet 192.168.10.0/24 {
        range 0 {
          start "192.168.10.100"
          stop "192.168.10.199"
        }
      }
    }
  }
}
container {
  name pihole {
    image "pihole/pihole:latest"
    network "lan-net"
  }
}
high-availability {
  vrrp {
    group LAN-GW {
      interface "eth4"
      vrid "10"
      priority "200"
      address "192.168.10.1/24"
    }
  }
}
vpn {
  ipsec {
    site-to-site {
      peer 198.51.100.10 {
        authentication {
          mode "pre-shared-secret"
          pre-shared-secret "DO-NOT-LEAK"
        }
        vti {
          bind "vti0"
        }
      }
    }
  }
}
`)},
		"run/kea/dhcp4-leases.csv": {Data: []byte("address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state\n192.168.10.101,aa:bb:cc:dd:ee:01,,3600,4102444800,1,0,0,laptop,0\n")},
	}
	prov.ServicesFn = func(_ context.Context) services.Snapshot {
		return services.Snapshot{
			Chrony: &services.ChronyStatus{Reference: "216.239.35.8", Stratum: 2, OffsetMs: 0.12, Leap: "Normal"},
			Units:  []services.UnitStatus{{Unit: "kea-dhcp4-server.service", DisplayName: "Kea DHCPv4", Active: "active", SubState: "running"}},
		}
	}

	handler, err := demo.HandlerWithProvider(prov)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path   string
		want   []string
		forbid []string
	}{
		{"/firewall", []string{"WAN", "LAN", "LOCAL", "mixed"}, nil},
		{"/firewall?tab=security", []string{"Router input protection", "Forwarding &amp; zone segmentation", "SSH management access", "Pass"}, nil},
		{"/health?tab=security", []string{"Security posture", "Router input protection", "Pass"}, nil},
		{"/services", []string{"Kea DHCPv4", "DHCP pools", "Containers / HA"}, nil},
		{"/services?tab=dhcp", []string{"192.168.10.0/24", "1 / 100", "1.0%"}, nil},
		{"/services?tab=containers", []string{"pihole", "pihole/pihole:latest", "lan-net"}, nil},
		{"/services?tab=ha", []string{"VRRP · LAN-GW", "MASTER", "IPsec · 198.51.100.10", "vti0"}, []string{"DO-NOT-LEAK"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", tc.path, rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("GET %s: missing %q", tc.path, w)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(body, f) {
					t.Errorf("GET %s: leaked forbidden %q", tc.path, f)
				}
			}
		})
	}
}
