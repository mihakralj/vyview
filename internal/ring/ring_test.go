package ring

import (
	"math"
	"testing"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/system"
)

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
