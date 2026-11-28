package collect

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

func TestParseNeighbors(t *testing.T) {
	makeNeigh := func(family byte, ifIdx int, state uint16, ip string, mac []byte) []byte {
		hdr := make([]byte, 12)
		hdr[0] = family
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(ifIdx))
		binary.LittleEndian.PutUint16(hdr[8:10], state)
		payload := append(hdr, buildAttr(ndaDst, netip.MustParseAddr(ip).AsSlice())...)
		if len(mac) > 0 {
			payload = append(payload, buildAttr(ndaLLAddr, mac)...)
		}
		return buildNLMsg(rtmNewNeigh, payload)
	}

	var buf []byte
	// Randomized MAC (0xbe has bit 1 set, bit 0 clear)
	buf = append(buf, makeNeigh(afInet, 3, nudDelay, "192.168.1.165", []byte{0xbe, 0x85, 0x68, 0xc5, 0xca, 0x8b})...)
	// Standard vendor MAC
	buf = append(buf, makeNeigh(afInet, 8, nudReachable, "10.99.20.113", []byte{0x3c, 0xfd, 0xfe, 0x2a, 0xec, 0x80})...)
	// Failed entry should be skipped
	buf = append(buf, makeNeigh(afInet, 3, nudFailed, "192.168.1.99", nil)...)
	// Multicast entry should be skipped
	buf = append(buf, makeNeigh(afInet6, 3, nudNoARP, "ff02::1", []byte{0x33, 0x33, 0x00, 0x00, 0x00, 0x01})...)

	neighs := ParseNeighbors(buf, map[int]string{3: "eth0", 8: "eth4.20"})
	if len(neighs) != 2 {
		t.Fatalf("expected 2 valid neighbors, got %d: %+v", len(neighs), neighs)
	}
	if neighs[0].IfName != "eth0" || !neighs[0].RandomizedMAC || neighs[0].State != "Delay" {
		t.Fatalf("unexpected eth0 neighbor: %+v", neighs[0])
	}
	if neighs[1].IfName != "eth4.20" || neighs[1].RandomizedMAC || neighs[1].State != "Reachable" {
		t.Fatalf("unexpected eth4.20 neighbor: %+v", neighs[1])
	}
}
