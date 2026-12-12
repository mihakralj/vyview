package ring

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/storage"
	"github.com/mihakralj/vyview/internal/system"
)

func TestCurrentReadingsDisappearAndRequireFreshBaseline(t *testing.T) {
	store := NewStore(10)
	start := time.Now()
	for i, available := range []bool{true, true, false, true, true} {
		var sys system.Snapshot
		var net collect.InterfaceSnapshot
		if available {
			sys.CPUs = []system.CPUStat{{Name: "cpu", Idle: uint64(100 + i*10)}}
			net.Interfaces = []collect.Interface{{Name: "eth0", Kind: "Ethernet", HasStats: true}}
		}
		store.Record(start.Add(time.Duration(i)*time.Second), sys, net)
		snap, _ := store.Latest()
		want := i == 1 || i == 4
		if snap.HasCPU != want || snap.Rates["eth0"].HasRate != want || snap.HasThroughput != want {
			t.Errorf("sample %d: CPU=%v, interface=%v, aggregate=%v; want %v", i, snap.HasCPU, snap.Rates["eth0"].HasRate, snap.HasThroughput, want)
		}
		tick, _ := store.LatestTick()
		_, hasInterface := tick.Metrics["iface:eth0"]
		if hasInterface != want {
			t.Errorf("sample %d: stale streaming interface reading: %v", i, hasInterface)
		}
	}
}

func TestStoreRatesDeltasWrapAndSpark(t *testing.T) {
	store := NewStore(10)
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

	makeSys := func(cpuIdle, core0Idle, core1Idle uint64) system.Snapshot {
		return system.Snapshot{
			Hostname: "vyos-test",
			Memory:   &system.Memory{TotalBytes: 8 << 30, AvailableBytes: 6 << 30},
			CPUs: []system.CPUStat{
				{Name: "cpu", User: 100, Idle: cpuIdle},
				{Name: "cpu0", User: 50, Idle: core0Idle},
				{Name: "cpu1", User: 50, Idle: core1Idle},
			},
		}
	}
	makeNet := func(rxB, txB, rxP, txP, rxE, rxD uint64) collect.InterfaceSnapshot {
		return collect.InterfaceSnapshot{
			Interfaces: []collect.Interface{
				{
					Name:     "eth3",
					HasStats: true,
					Counters: collect.Counters{
						RxBytes:   rxB,
						TxBytes:   txB,
						RxPackets: rxP,
						TxPackets: txP,
						RxErrors:  rxE,
						RxDropped: rxD,
					},
				},
			},
		}
	}

	// First sample establishes baseline (no rate yet).
	store.Record(t0, makeSys(900, 450, 450), makeNet(1000, 500, 10, 5, 0, 0))
	snap, ok := store.Latest()
	if !ok || snap.Rates["eth3"].HasRate {
		t.Fatalf("expected baseline without rate yet: ok=%v rates=%+v", ok, snap.Rates)
	}

	// Second sample 1s later: +125,000 bytes RX = 1,000,000 bps (1 Mb/s), +2 rx errors.
	sys1 := system.Snapshot{
		Hostname: "vyos-test",
		Memory:   &system.Memory{TotalBytes: 8 << 30, AvailableBytes: 6 << 30},
		CPUs: []system.CPUStat{
			{Name: "cpu", User: 120, Idle: 980},
			{Name: "cpu0", User: 65, Idle: 485},
			{Name: "cpu1", User: 55, Idle: 495},
		},
	}
	store.Record(t0.Add(time.Second), sys1, makeNet(126000, 25500, 110, 55, 2, 1))
	snap, ok = store.Latest()
	if !ok {
		t.Fatal("expected snapshot")
	}
	r := snap.Rates["eth3"]
	if !r.HasRate || math.Abs(r.RxBps-1_000_000) > 1 || math.Abs(r.TxBps-200_000) > 1 {
		t.Fatalf("unexpected rates: %+v", r)
	}
	if r.RxErrWin != 2 || r.RxDropWin != 1 {
		t.Fatalf("unexpected window faults: %+v", r)
	}
	if !snap.HasCPU || math.Abs(snap.CPUTotal-20.0) > 0.1 || len(snap.CPUCores) != 2 {
		t.Fatalf("unexpected CPU: has=%v total=%.2f cores=%v", snap.HasCPU, snap.CPUTotal, snap.CPUCores)
	}

	// Counter reset (curr < prev) must yield 0 delta without underflow.
	store.Record(t0.Add(2*time.Second), sys1, makeNet(100, 100, 1, 1, 0, 0))
	snap, _ = store.Latest()
	if snap.Rates["eth3"].RxBps != 0 || snap.Rates["eth3"].TxBps != 0 {
		t.Fatalf("expected 0 bps on counter reset, got %+v", snap.Rates["eth3"])
	}

	// Push more samples past ring capacity (10) and verify downsampling to 4 buckets.
	rxB := uint64(100)
	for i := 3; i <= 15; i++ {
		rxB += 50000
		store.Record(t0.Add(time.Duration(i)*time.Second), sys1, makeNet(rxB, rxB/2, uint64(i*10), uint64(i*5), 0, 0))
	}
	rxBars, txBars := store.InterfaceSpark("eth3", 4)
	if len(rxBars) != 4 || len(txBars) != 4 {
		t.Fatalf("expected 4 spark bars, got rx=%v tx=%v", rxBars, txBars)
	}
	if rxBars[3] != 400 || txBars[3] != 200 { // 50kB/s = 400 kbps
		t.Fatalf("expected 400/200 kbps bars, got %d/%d", rxBars[3], txBars[3])
	}
}

func TestStorePersistsMinuteRollupsAcrossRestart(t *testing.T) {
	ringPath := filepath.Join(t.TempDir(), "vyview.ring")
	rf, err := storage.Open(storage.Options{Path: ringPath, Profile: storage.ProfileLean, T2Slots: 16, SkipSpaceCheck: true})
	if err != nil {
		t.Fatal(err)
	}

	store := NewStore(60)
	store.AttachStorage(rf, "")

	now := time.Now().UTC().Truncate(time.Minute)
	t0 := now.Add(-2 * time.Minute)
	makeNet := func(rxB, txB uint64) collect.InterfaceSnapshot {
		return collect.InterfaceSnapshot{
			Interfaces: []collect.Interface{{
				Name: "eth3", HasStats: true,
				Counters: collect.Counters{RxBytes: rxB, TxBytes: txB},
			}},
		}
	}
	sys := system.Snapshot{Memory: &system.Memory{TotalBytes: 8 << 30, AvailableBytes: 6 << 30}}

	// Minute 1 baseline + rate
	store.Record(t0, sys, makeNet(0, 0))
	store.Record(t0.Add(time.Second), sys, makeNet(125_000, 62_500))
	// Minute 2 triggers flush of Minute 1
	store.Record(t0.Add(time.Minute), sys, makeNet(250_000, 125_000))
	store.Record(t0.Add(time.Minute+time.Second), sys, makeNet(500_000, 250_000))
	if err := store.FlushStorage(); err != nil {
		t.Fatal(err)
	}
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen in a brand new empty RAM Store and confirm persisted 24h series is available immediately!
	rf2, err := storage.Open(storage.Options{Path: ringPath, Profile: storage.ProfileLean, T2Slots: 16, SkipSpaceCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	defer rf2.Close()

	store2 := NewStore(60)
	store2.AttachStorage(rf2, "")
	pts := store2.InterfaceSeriesRange("eth3", "24h", 12)
	if len(pts) < 2 {
		t.Fatalf("expected >= 2 persisted points after restart, got %d", len(pts))
	}
}

func TestTotalInterfacesSumNoDoubleCount(t *testing.T) {
	store := NewStore(60)
	t0 := time.Now().UTC().Add(-4 * time.Second)

	snapAt := func(rx0, tx0, rx3, tx3 uint64) collect.InterfaceSnapshot {
		return collect.InterfaceSnapshot{
			Interfaces: []collect.Interface{
				{Name: "eth0", Kind: "Ethernet", HasStats: true, Counters: collect.Counters{RxBytes: rx0, TxBytes: tx0}},
				{Name: "eth3", Kind: "Ethernet", HasStats: true, Counters: collect.Counters{RxBytes: rx3, TxBytes: tx3}},
				// VLAN subinterface, bridge, WireGuard overlay, and loopback must NOT double-count physical NICs.
				{Name: "eth3.10", Kind: "VLAN", Parent: "eth3", HasStats: true, Counters: collect.Counters{RxBytes: rx3, TxBytes: tx3}},
				{Name: "br0", Kind: "Bridge", HasStats: true, Counters: collect.Counters{RxBytes: rx0 + rx3, TxBytes: tx0 + tx3}},
				{Name: "wg0", Kind: "WireGuard", HasStats: true, Counters: collect.Counters{RxBytes: rx3 / 2, TxBytes: tx3 / 2}},
				{Name: "lo", Kind: "Loopback", HasStats: true, Counters: collect.Counters{RxBytes: 999999, TxBytes: 999999}},
			},
		}
	}

	store.Record(t0, system.Snapshot{}, snapAt(0, 0, 0, 0))
	// +1s: eth0 rx=1000B (8000 bps), tx=2000B (16000 bps); eth3 rx=3000B (24000 bps), tx=4000B (32000 bps)
	store.Record(t0.Add(1*time.Second), system.Snapshot{}, snapAt(1000, 2000, 3000, 4000))
	store.Record(t0.Add(2*time.Second), system.Snapshot{}, snapAt(2000, 4000, 6000, 8000))

	tick, ok := store.LatestTick()
	if !ok {
		t.Fatal("expected LatestTick")
	}
	got, ok := tick.Metrics["iface:all"]
	if !ok || len(got) != 2 {
		t.Fatalf("expected iface:all in LatestTick, got %#v", tick.Metrics["iface:all"])
	}
	// Order is [TX, RX]: TX = 16000 + 32000 = 48000 bps, RX = 8000 + 24000 = 32000 bps.
	if got[0] != 48000 || got[1] != 32000 {
		t.Fatalf("iface:all tick mismatch: got TX=%v RX=%v, want TX=48000 RX=32000", got[0], got[1])
	}

	col, ok := store.QueryColumnar("iface:all", "live")
	if !ok || col.Mode != "btop" || len(col.Timestamps) != 2 || len(col.Values) != 2 {
		t.Fatalf("unexpected QueryColumnar(iface:all): ok=%v %#v", ok, col)
	}
	if col.Values[0][1] != 48000 || col.Values[1][1] != 32000 {
		t.Fatalf("iface:all columnar mismatch: got TX=%v RX=%v, want TX=48000 RX=32000", col.Values[0][1], col.Values[1][1])
	}
}
