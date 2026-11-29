package storage

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRingFilePersistenceWrapAndRecovery(t *testing.T) {
	p := filepath.Join(t.TempDir(), "vyview.ring")
	rf, err := Open(Options{Path: p, Profile: ProfileLean, T2Slots: 8, SkipSpaceCheck: true})
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	// Write 10 slots into an 8-slot ring to test wraparound!
	for i := 0; i < 10; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		err := rf.WriteT2Slot(ts.Unix(), map[string]Aggregate{
			"iface:eth3:rx_bps": {Min: float32(i * 100), Avg: float32(i * 1000), Max: float32(i * 1200), P95: float32(i * 1100), Valid: true},
			"sys:cpu:total_pct": {Min: 5, Avg: float32(10 + i), Max: float32(15 + i), P95: float32(14 + i), Valid: true},
		})
		if err != nil {
			t.Fatalf("write slot %d: %v", i, err)
		}
	}
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate corrupting Superblock A + tearing the next slot to test ping-pong SB + torn-slot recovery!
	f, err := os.OpenFile(p, os.O_RDWR, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt Superblock A (B must take over!)
	if _, err := f.WriteAt([]byte("XXXX"), superblockOffsetA+100); err != nil {
		t.Fatal(err)
	}
	// Write a torn slot right at head (slot index 10 % 8 = 2)
	tornOff := int64(regionT2Offset) + 2*int64(slotBytesLean)
	torn := make([]byte, slotBytesLean)
	torn[0], torn[1] = 0x53, 0x56 // slotMagic little-endian
	torn[16] = 11                 // bogus seq with bad CRC
	if _, err := f.WriteAt(torn, tornOff); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Reopen and verify recovery!
	rf2, err := Open(Options{Path: p, Profile: ProfileLean, T2Slots: 8, SkipSpaceCheck: true})
	if err != nil {
		t.Fatalf("reopen after SB A corruption: %v", err)
	}
	defer rf2.Close()

	h := rf2.Health()
	if h.SuperblockAOK || !h.SuperblockBOK {
		t.Fatalf("expected SB A bad / SB B healthy, got A=%v B=%v", h.SuperblockAOK, h.SuperblockBOK)
	}
	if h.SeriesCount != 2 {
		t.Fatalf("expected 2 recovered series, got %d", h.SeriesCount)
	}
	if h.T2SlotsWritten != 10 {
		t.Fatalf("expected T2 seq 10 recovered, got %d", h.T2SlotsWritten)
	}
	if h.TornSlots < 1 {
		t.Fatalf("expected torn slot detected, got %d", h.TornSlots)
	}

	res := rf2.ReadRange([]string{"iface:eth3:rx_bps", "sys:cpu:total_pct"}, base, base.Add(15*time.Minute), 12)
	pts := res["iface:eth3:rx_bps"]
	// Ring capacity 8 minus 1 torn slot (slot 2 was overwritten with torn data) = 7 valid slots!
	if len(pts) != 7 {
		t.Fatalf("expected 7 surviving valid slots after torn slot, got %d", len(pts))
	}
	last := pts[len(pts)-1]
	if math.Abs(last.Avg-9000) > 1 {
		t.Fatalf("expected newest slot avg=9000, got %.2f", last.Avg)
	}
}

func TestMultiTierRollupsT3T4(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "multi.ring")
	rf, err := Open(Options{Path: path, Profile: ProfileLean, T2Slots: 16, T3Slots: 32, T4Slots: 16, SkipSpaceCheck: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Write 65 minutes of T2 slots across 2 hours -> flushes >= 12 T3 (5m) slots and >= 2 T4 (1h) slots on Close.
	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for m := 0; m < 65; m++ {
		ts := base.Add(time.Duration(m) * time.Minute)
		if err := rf.WriteT2Slot(ts.Unix(), map[string]Aggregate{
			"iface:all:rx_bps": {Min: 100, Avg: float32(1000 + m*10), Max: float32(2000 + m*10), P95: float32(1900 + m*10), Valid: true},
		}); err != nil {
			t.Fatalf("WriteT2Slot(%d): %v", m, err)
		}
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rf2, err := Open(Options{Path: path, SkipSpaceCheck: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer rf2.Close()

	h := rf2.Health()
	if h.T3SlotsWritten < 12 || h.T4SlotsWritten < 2 {
		t.Fatalf("expected T3>=12 and T4>=2 written, got T3=%d T4=%d", h.T3SlotsWritten, h.T4SlotsWritten)
	}

	// Query 30d window (>14d -> reads T3 5m slots) and 120d window (>90d -> reads T4 1h slots).
	r30 := rf2.ReadRange([]string{"iface:all:rx_bps"}, base.Add(-29*24*time.Hour), base.Add(2*time.Hour), 100)
	if len(r30["iface:all:rx_bps"]) < 12 {
		t.Fatalf("expected >= 12 T3 points in 30d query, got %d", len(r30["iface:all:rx_bps"]))
	}
	r120 := rf2.ReadRange([]string{"iface:all:rx_bps"}, base.Add(-119*24*time.Hour), base.Add(2*time.Hour), 100)
	if len(r120["iface:all:rx_bps"]) < 2 {
		t.Fatalf("expected >= 2 T4 points in 120d query, got %d", len(r120["iface:all:rx_bps"]))
	}
}
