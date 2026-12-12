package live

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

func TestConntrackAndNATViewsAreSeparate(t *testing.T) {
	snapshot := probe.ConntrackSnapshot{
		Total:    2,
		NATCount: 1,
		Flows: []probe.ConntrackFlow{
			{Protocol: "TCP", State: "ESTABLISHED", Src: "192.0.2.20:52646", Dst: "198.51.100.80:443", NAT: "SNAT → 203.0.113.42:52646", Path: "Hardware"},
			{Protocol: "UDP", State: "ASSURED", Src: "192.0.2.12:50253", Dst: "198.51.100.53:53", Path: "Software"},
		},
	}

	conntrack := conntrackView(snapshot, true)
	if conntrack.Title != "conntrack" || len(conntrack.Sections[0].Records) != 2 {
		t.Fatalf("unexpected conntrack view: %+v", conntrack)
	}
	for _, column := range conntrack.Sections[0].Columns {
		if column == "NAT" {
			t.Fatal("conntrack view still includes a NAT column")
		}
	}

	nat := natView(snapshot)
	if nat.Title != "nat" || len(nat.Sections[0].Records) != 1 {
		t.Fatalf("unexpected NAT view: %+v", nat)
	}
	record := nat.Sections[0].Records[0]
	if record.Name != "SNAT" || record.Values[4] != "203.0.113.42:52646" {
		t.Fatalf("translation details missing from NAT view: %+v", record)
	}
}

func TestMetaHidesConntrackAndNATWithoutSource(t *testing.T) {
	p := NewProvider(ring.NewStore(10))
	meta := p.Meta(context.Background())
	for _, path := range []string{"/conntrack", "/nat"} {
		if !meta.HiddenPaths[path] {
			t.Errorf("%s is visible without a connection-tracking source", path)
		}
	}
}

func TestDiagnosticContextMinimizesAndOmitsUnavailableEvidence(t *testing.T) {
	store := ring.NewStore(10)
	p := NewProvider(store)
	p.ConfigRoot = fstest.MapFS{"config/config.boot": {Data: []byte(`firewall {
 ipv4 {
  input {
   filter {
    default-action drop
   }
  }
 }
}
system {
 host-name private-sentinel
}
`)}}
	now := time.Now()
	sys := system.Snapshot{
		Hostname: "private-sentinel", CPUModel: "private-sentinel",
		CPUs:       []system.CPUStat{{Name: "cpu", Idle: 100}},
		Memory:     &system.Memory{TotalBytes: 1024, AvailableBytes: 512},
		Thermals:   []system.ThermalSensor{{Name: "private-sentinel", TempC: 0}},
		Fans:       []system.FanSensor{{Name: "private-sentinel", RPM: 0}},
		PowerRails: []system.PowerSensor{{Name: "private-sentinel", Watts: 0}},
	}
	ifaces := collect.InterfaceSnapshot{Interfaces: []collect.Interface{{
		Name: "private-sentinel", Description: "private-sentinel", MAC: "02:00:00:00:00:01",
		Addresses: []collect.Address{{CIDR: "192.0.2.9/24"}}, HasStats: true,
		AdminUp: true, LinkUp: true, MTU: 1500,
	}}}
	store.Record(now, sys, ifaces)
	sys.CPUs[0].Idle++
	store.Record(now.Add(time.Second), sys, ifaces)
	data, err := p.DiagnosticContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-sentinel", "192.0.2.9", "02:00:00:00:00:01"} {
		if strings.Contains(string(raw), private) {
			t.Errorf("context leaked %q", private)
		}
	}
	if data.CPUPercent == nil || *data.CPUPercent != 0 || data.Thermals[0].Celsius != 0 ||
		data.FanRPM[0] != 0 || data.PowerWatts[0] != 0 || data.Interfaces[0].Rates == nil ||
		data.Interfaces[0].Counters == nil || data.Firewall.BaseHooks[0].DefaultAction != "drop" {
		t.Fatalf("measured zero or firewall evidence lost: %s", raw)
	}
	store.Record(now.Add(2*time.Second), system.Snapshot{}, collect.InterfaceSnapshot{})
	p.ConfigRoot = nil
	data, err = p.DiagnosticContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if data.CPUPercent != nil || data.Memory != nil || len(data.Thermals) != 0 || len(data.FanRPM) != 0 ||
		len(data.PowerWatts) != 0 || len(data.Interfaces) != 0 || data.Firewall != nil ||
		data.ASK2Flows != nil || data.DPAAPorts != nil || data.CAAMDrivers != nil {
		t.Fatalf("unavailable evidence retained: %+v", data)
	}
}

func TestLiveHardwareSensors(t *testing.T) {
	if os.Getenv("VYVIEW_HARDWARE_SMOKE") != "1" {
		t.Skip("set VYVIEW_HARDWARE_SMOKE=1 on a test router")
	}
	store := ring.NewStore(10)
	sampler := ring.NewHostSampler(store, time.Second)
	sampler.SampleOnce()
	time.Sleep(time.Second)
	sampler.SampleOnce()
	snap, ok := store.Latest()
	if !ok || !snap.HasCPU || snap.System.Memory == nil || len(snap.Interfaces.Interfaces) == 0 {
		t.Fatal("expected current CPU, memory, and interface readings")
	}
	t.Logf("architecture=%s uid=%d cpu=%t memory=%t thermals=%d fans=%d power_rails=%d interfaces=%d",
		runtime.GOARCH, os.Geteuid(), snap.HasCPU, snap.System.Memory != nil,
		len(snap.System.Thermals), len(snap.System.Fans), len(snap.System.PowerRails), len(snap.Interfaces.Interfaces))

	sock := filepath.Join(t.TempDir(), "probe.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: (&probe.Server{}).Handler(), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	p := NewProvider(store)
	p.Probe = probe.NewClient(sock)
	p.ConfigRoot = fstest.MapFS{}
	p.JournalFn = func(context.Context, int, string) (logs.Snapshot, error) { return logs.Snapshot{}, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dp, dpOK := p.loadDataplaneCached(ctx)
	if !dpOK {
		t.Fatal("local read-only probe did not respond")
	}
	t.Logf("dataplane ask2=%t dpaa_ports=%d wgfp=%t caam=%t",
		dp.ASK2 != nil, len(dp.Ports), dp.WGFP != nil, dp.CAAM != nil && dp.CAAM.Available)
	handler, err := demo.HandlerWithProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/interfaces", "/system", "/search", "/dataplane"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil).WithContext(ctx))
		want := http.StatusOK
		if path == "/dataplane" && p.Meta(ctx).HiddenPaths[path] {
			want = http.StatusNotFound
		}
		if rec.Code != want {
			t.Fatalf("GET %s: got %d, want %d", path, rec.Code, want)
		}
		if path == "/system" {
			for metric, available := range map[string]bool{
				"sys:cpu": snap.HasCPU, "sys:power": len(snap.System.PowerRails) > 0, "sys:temp": len(snap.System.Thermals) > 0,
			} {
				if strings.Contains(rec.Body.String(), `data-metric="`+metric+`"`) != available {
					t.Errorf("rendered %s availability does not match the host source", metric)
				}
			}
		}
		t.Logf("GET %s status=%d", path, rec.Code)
	}
	// Remove readings only in the in-memory snapshot, never on the router.
	store.Record(time.Now(), system.Snapshot{}, collect.InterfaceSnapshot{})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/system", nil).WithContext(ctx))
	for _, metric := range []string{"sys:cpu", "sys:power", "sys:temp"} {
		if strings.Contains(rec.Body.String(), `data-metric="`+metric+`"`) {
			t.Errorf("lost %s reading remained visible", metric)
		}
	}
}

func TestLiveSSEClearsLostSensorReadings(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{PowerRails: []system.PowerSensor{{Name: "Input", Watts: 0}}}, collect.InterfaceSnapshot{})
	hub := sse.NewHub()
	p := NewProviderWithHub(store, hub)
	p.ConfigRoot = fstest.MapFS{}
	handler, err := demo.HandlerWithProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/events?path=/system", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	readPatch := func() (html, rail string) {
		t.Helper()
		isPatch := false
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event: ") {
				isPatch = line == "event: patch"
			}
			if isPatch && strings.HasPrefix(line, "data: ") {
				var patch struct{ HTML, Rail string }
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &patch); err != nil {
					t.Fatal(err)
				}
				return patch.HTML, patch.Rail
			}
		}
		t.Fatalf("missing patch: %v", scanner.Err())
		return "", ""
	}
	before, _ := readPatch()
	if !strings.Contains(before, `data-metric="sys:power"`) {
		t.Fatal("measured zero power was not streamed")
	}
	time.Sleep(2100 * time.Millisecond)
	store.Record(time.Now(), system.Snapshot{}, collect.InterfaceSnapshot{})
	hub.Notify()
	after, rail := readPatch()
	if strings.Contains(after, `data-metric="sys:power"`) || strings.Contains(after, "Input") {
		t.Fatal("unavailable power reading remained in the streamed view")
	}
	if !strings.Contains(rail, "Main navigation") || strings.Contains(rail, `href="/dataplane`) {
		t.Fatal("stream did not update capability-filtered navigation")
	}
}

func TestLiveSensorVisibilityFollowsCurrentReadings(t *testing.T) {
	store := ring.NewStore(10)
	p := NewProvider(store)
	p.ConfigRoot = fstest.MapFS{}
	p.JournalFn = func(context.Context, int, string) (logs.Snapshot, error) { return logs.Snapshot{}, nil }
	handler, err := demo.HandlerWithProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, available := range []bool{true, false, true} {
		sys := system.Snapshot{Hostname: "generic-vyos"}
		if available {
			sys.Memory = &system.Memory{TotalBytes: 1024, AvailableBytes: 1024}
			sys.Thermals = []system.ThermalSensor{{Name: "Board sensor", TempC: 0}}
			sys.PowerRails = []system.PowerSensor{{Name: "Input rail", Watts: 0}}
		}
		store.Record(time.Now().Add(time.Duration(i)*time.Second), sys, collect.InterfaceSnapshot{})
		overview, err := p.Overview(context.Background(), "live", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Memory", "Temperature", "Power"} {
			found := false
			for _, kpi := range overview.KPIs {
				if kpi.Name == name {
					found = true
				}
			}
			if found != available {
				t.Errorf("sample %d: %s visibility = %v, want %v", i, name, found, available)
			}
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/system", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("system: %d", rec.Code)
		}
		for _, metric := range []string{"sys:power", "sys:temp"} {
			shown := strings.Contains(rec.Body.String(), `data-metric="`+metric+`"`)
			if shown != available {
				t.Errorf("sample %d: chart %s visibility = %v, want %v", i, metric, shown, available)
			}
			if _, found := p.QuerySeries(context.Background(), metric, "live"); found != available {
				t.Errorf("sample %d: live series %s availability = %v, want %v", i, metric, found, available)
			}
		}
		for _, unsupported := range []string{`data-metric="sys:cpu"`, "USB Power Delivery", "No hwmon sensor"} {
			if strings.Contains(rec.Body.String(), unsupported) {
				t.Errorf("sample %d: unsupported reading %q displayed", i, unsupported)
			}
		}
	}
}

func TestLiveDataplaneOnlyShowsAvailableSources(t *testing.T) {
	for _, mode := range []string{"unsupported", "software", "hardware"} {
		t.Run(mode, func(t *testing.T) {
			store := ring.NewStore(10)
			sys := system.Snapshot{Hostname: "generic-vyos"}
			if mode == "software" {
				sys.Conntrack = &system.ConntrackCount{Count: 0, Max: 100}
			}
			store.Record(time.Now(), sys, collect.InterfaceSnapshot{})
			p := NewProvider(store)
			p.ConfigRoot = fstest.MapFS{}
			p.Probe = probe.NewClient(filepath.Join(t.TempDir(), "missing.sock"))
			p.hasDPCache, p.dpCachedAt = true, time.Now()
			if mode == "hardware" {
				p.dpCache.ASK2 = &probe.ASK2Info{DriverVersion: "test", MaxFlows: 100}
			}
			page, err := p.Page(context.Background(), "/dataplane", "live", "")
			if mode == "unsupported" {
				if !errors.Is(err, demo.ErrNotFound) {
					t.Fatalf("unsupported dataplane should not render, got %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				for _, section := range page.Sections {
					if len(section.Records) == 0 {
						t.Errorf("empty capability tab %s exposed", section.ID)
					}
					if mode == "software" && section.ID != "offload" {
						t.Errorf("hardware tab %s exposed on software-only router", section.ID)
					}
				}
			}
			handler, err := demo.HandlerWithProvider(p)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest("GET", "/search", nil))
			shown := strings.Contains(rec.Body.String(), `href="/dataplane`)
			if shown != (mode != "unsupported") {
				t.Errorf("dataplane navigation visibility = %v", shown)
			}
		})
	}
}

func TestLivePartialOpticsDoesNotInventMeasurementsOrThresholds(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{}, collect.InterfaceSnapshot{Interfaces: []collect.Interface{
		{Name: "eth0", Kind: "Ethernet", SpeedMbps: 10000, State: "Up", LinkUp: true},
	}})
	p := NewProvider(store)
	p.Probe = probe.NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	p.modCache = map[string]cachedModule{
		"eth0": {info: probe.ParseEthtoolModule("eth0", "Module temperature : 0.0 degrees C\n"), ok: true, at: time.Now()},
	}
	page, err := p.Page(context.Background(), "/interfaces/eth0", "live", "")
	if err != nil {
		t.Fatal(err)
	}
	if page.InterfaceDetail.HasOptics {
		t.Error("optical gauges must not use unreported warning/alarm thresholds")
	}
	var optics []demo.Record
	for _, section := range page.Sections {
		if section.ID == "optics" {
			optics = section.Records
		}
		if section.ID == "counters" {
			t.Error("counters displayed without a stats source")
		}
	}
	if len(optics) != 1 || optics[0].ID != "dom-temp" || optics[0].Values[0] != "0.0 °C" {
		t.Fatalf("expected only the measured zero-degree temperature, got %+v", optics)
	}
	if strings.Contains(page.InterfaceDetail.Mode, "SFP") {
		t.Error("connector type inferred from link speed")
	}
}

func TestLiveProviderHTTPViews(t *testing.T) {
	store := ring.NewStore(60)
	t0 := time.Now().Add(-2 * time.Second)
	uptime := 90061.0
	crit := 95.0

	sys0 := system.Snapshot{
		Hostname:      "vyos-mono",
		OSPrettyName:  "VyOS 1.5-rolling",
		Kernel:        "6.18.2-vyos",
		CPUModel:      "Mono Gateway LS1046A",
		UptimeSeconds: &uptime,
		Load:          &[3]float64{0.25, 0.20, 0.15},
		Memory:        &system.Memory{TotalBytes: 8 << 30, AvailableBytes: 6 << 30},
		CPUs: []system.CPUStat{
			{Name: "cpu", User: 100, Idle: 900},
			{Name: "cpu0", User: 50, Idle: 450},
			{Name: "cpu1", User: 50, Idle: 450},
		},
		Thermals:   []system.ThermalSensor{{Name: "tmp431 #1 · remote", TempC: 54.5, CritC: &crit}},
		PowerRails: []system.PowerSensor{{Name: "USB Power Delivery", Watts: 10.8, Volts: 1.25, Amps: 0.033}},
		Storage:    []system.BlockWear{{Device: "mmcblk0", Model: "BGND3R", LifeTimeRaw: "0x02 0x03", TypeAPct: "10–20%", TypeBPct: "20–30%", MaxPct: 30, PreEOL: "Normal"}},
		Conntrack:  &system.ConntrackCount{Count: 4200, Max: 262144},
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
	sys2 := sys1
	sys2.CPUs = append([]system.CPUStat(nil), sys1.CPUs...)
	for i := range sys2.CPUs {
		sys2.CPUs[i].Idle += 100
	}
	store.Record(t0.Add(2*time.Second), sys2, makeNet(26_000_000, 5_500_000, 2))

	handler, err := demo.HandlerWithProvider(NewProvider(store))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path   string
		want   []string
		forbid []string
	}{
		{
			path:   "/",
			want:   []string{"vyos-mono", "Live", "Interfaces", "eth0", "eth3", "pppoe10", "54 °C", "10.8 W", `data-metric="iface:pppoe10"`},
			forbid: []string{"Demo data", "Example gateway", "demo-router", `data-metric="iface:all"`},
		},
		{
			path:   "/interfaces",
			want:   []string{"eth0", "192.168.1.185/16", "DHCP · 22h", "pppoe10", "10.99.50.1/32", "2 rx err"},
			forbid: []string{"pim6reg", "Demo data"},
		},
		{
			path:   "/interfaces/eth3",
			want:   []string{"eth3", "10G full", "rx_bytes"},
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
	start := time.Now()
	net := collect.InterfaceSnapshot{
		Interfaces: []collect.Interface{
			{Index: 1, Name: "eth0", Kind: "Ethernet", Group: "Physical & L2", State: "Up", SL: "u/u", LinkUp: true, AdminUp: true, MTU: 1500, VRF: "default", HasStats: true},
		},
	}
	store.Record(start, system.Snapshot{Hostname: "vyos-sse"}, net)
	store.Record(start.Add(time.Second), system.Snapshot{Hostname: "vyos-sse"}, net)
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
		{"/config", []string{"Saved configuration tree", "[REDACTED]", "/interfaces/eth0"}, []string{"NEW-SECRET", "OLD-SECRET"}},
		{"/config?node=system+login", []string{`data-config-path="system login user vyos"`, "[REDACTED]"}, []string{"NEW-SECRET", `data-config-path="interfaces"`}},
		{"/config?tab=set", []string{"set interfaces ethernet eth0 description", "\n\nset system login user vyos authentication encrypted-password", "[REDACTED]"}, []string{"NEW-SECRET", `id="records-title"`}},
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
