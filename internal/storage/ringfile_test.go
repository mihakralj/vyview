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
