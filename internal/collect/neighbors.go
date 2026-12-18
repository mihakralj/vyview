package collect

import (
	"encoding/binary"
	"net"
	"net/netip"
	"slices"
	"strings"
)

const (
	rtmNewNeigh = 28

	ndaDst    = 1
	ndaLLAddr = 2

	nudIncomplete = 0x01
	nudReachable  = 0x02
	nudStale      = 0x04
	nudDelay      = 0x08
	nudProbe      = 0x10
	nudFailed     = 0x20
	nudNoARP      = 0x40
	nudPermanent  = 0x80
)

// Neighbor represents one live kernel ARP / NDP cache entry (RTM_GETNEIGH).
type Neighbor struct {
	IP            string
	Family        int // 4 or 6
	MAC           string
	RandomizedMAC bool // IEEE 802 locally-administered (LAA) bit set
	IfIndex       int
	IfName        string
	State         string // "Reachable", "Stale", "Delay", "Probe", "Permanent"
}

// ParseNeighbors decodes Linux RTM_NEWNEIGH netlink messages into Neighbor records.
// Incomplete, failed, and NOARP entries are omitted.
func ParseNeighbors(buf []byte, indexToName map[int]string) []Neighbor {
	var out []Neighbor
	for _, msg := range splitNetlinkMessages(buf) {
		if msg.msgType != rtmNewNeigh || len(msg.payload) < 12 {
			continue
		}
		family := msg.payload[0]
		if family != afInet && family != afInet6 {
			continue
		}
		ifIndex := int(int32(binary.LittleEndian.Uint32(msg.payload[4:8]))) //nolint:gosec // G115: Linux rtnetlink ndm_ifindex is signed int32 on the wire
		stateBits := binary.LittleEndian.Uint16(msg.payload[8:10])
		stateName := nudStateName(stateBits)
		if stateName == "" {
			continue
		}

		var dstRaw, macRaw []byte
		for _, attr := range parseAttrs(msg.payload[12:]) {
			switch attr.attrType {
			case ndaDst:
				dstRaw = attr.data
			case ndaLLAddr:
				macRaw = attr.data
			}
		}
		addr, ok := netip.AddrFromSlice(dstRaw)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if addr.IsMulticast() || addr.IsLoopback() {
			continue
		}
		mac := "—"
		randomized := false
		if len(macRaw) == 6 {
			mac = net.HardwareAddr(macRaw).String()
			// Unicast locally-administered MAC: bit 1 set, multicast bit 0 clear.
			randomized = (macRaw[0]&0x02) != 0 && (macRaw[0]&0x01) == 0
		}
		fam := 4
		if family == afInet6 {
			fam = 6
		}
		out = append(out, Neighbor{
			IP:            addr.String(),
			Family:        fam,
			MAC:           mac,
			RandomizedMAC: randomized,
			IfIndex:       ifIndex,
			IfName:        indexToName[ifIndex],
			State:         stateName,
		})
	}
	slices.SortFunc(out, func(a, b Neighbor) int {
		if a.IfName != b.IfName {
			return naturalCompare(a.IfName, b.IfName)
		}
		if a.Family != b.Family {
			return a.Family - b.Family
		}
		return strings.Compare(a.IP, b.IP)
	})
	return out
}

func nudStateName(bits uint16) string {
	switch {
	case bits&nudReachable != 0:
		return "Reachable"
	case bits&nudPermanent != 0:
		return "Permanent"
	case bits&nudDelay != 0:
		return "Delay"
	case bits&nudProbe != 0:
		return "Probe"
	case bits&nudStale != 0:
		return "Stale"
	default:
		return ""
	}
}
