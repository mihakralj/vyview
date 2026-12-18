package collect

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Linux Netlink / RTNetlink constants (kept explicit so binary parsers work and
// are unit-testable on non-Linux hosts such as macOS).
const (
	nlmsgHdrLen = 16
	nlmsgDone   = 3
	nlmsgError  = 2

	rtmNewLink  = 16
	rtmNewAddr  = 20
	rtmNewRoute = 24

	afInet  = 2
	afInet6 = 10

	iffUp           = 0x1
	iffLoopback     = 0x8
	iffPointToPoint = 0x10
	iffRunning      = 0x40
	iffNoARP        = 0x80
	iffLowerUp      = 0x10000

	arphrdEther    = 1
	arphrdPPP      = 512
	arphrdLoopback = 772
	arphrdPIMReg   = 779
	arphrdNone     = 65534

	iflaAddress     = 1
	iflaIfName      = 3
	iflaMTU         = 4
	iflaLink        = 5
	iflaQdisc       = 6
	iflaMaster      = 10
	iflaOperState   = 16
	iflaLinkInfo    = 18
	iflaStats64     = 23
	iflaLinkNetNSID = 37 // set when IFLA_LINK is an index in another network namespace
	iflaPropList    = 52
	iflaAltIfName   = 53

	iflaInfoKind = 1
	iflaInfoData = 2
	iflaVlanID   = 1

	ifOperUnknown        = 0
	ifOperDown           = 2
	ifOperLowerLayerDown = 3
	ifOperUp             = 6

	ifaAddress   = 1
	ifaLocal     = 2
	ifaCacheInfo = 6
	ifaFlags     = 8

	ifaFDeprecated = 0x20
	ifaFTentative  = 0x40
	ifaFPermanent  = 0x80

	rtTableMain = 254
	rtnUnicast  = 1
	rtaOIF      = 4
	rtaGateway  = 5
	rtaPriority = 6
	rtaTable    = 15
)

type InterfaceSnapshot struct {
	Interfaces    []Interface
	DefaultRoute  *DefaultRoute // best IPv4 default, or the IPv6 default when no IPv4 default exists
	DefaultRoute6 *DefaultRoute // best IPv6 default, if any
	Neighbors     []Neighbor
}

type DefaultRoute struct {
	Family   int // 4 or 6
	Gateway  string
	IfIndex  int
	IfName   string
	Priority uint32
}

type Counters struct {
	RxPackets  uint64
	TxPackets  uint64
	RxBytes    uint64
	TxBytes    uint64
	RxErrors   uint64
	TxErrors   uint64
	RxDropped  uint64
	TxDropped  uint64
	RxCRCErr   uint64
	RxFifoErr  uint64
	Collisions uint64
}

type Address struct {
	CIDR      string
	Scope     string // "IPv4", "IPv6 GUA", "IPv6 ULA", "IPv6 LLA", "IPv6"
	Peer      string // optional P2P remote peer
	Meta      string // optional quiet tag, e.g. "DHCP · 22h"
	Tentative bool
	ValidLft  uint32 // 0xffffffff = forever
}

type Interface struct {
	Index             int
	Name              string
	AltName           string
	Description       string
	Kind              string // "Ethernet", "VLAN", "PPPoE", "Bridge", "Bond", "WireGuard", "IPsec", "Loopback", "Tunnel", "Dummy", "Kernel"
	InfoKind          string // raw kernel IFLA_INFO_KIND
	Group             string // "Physical & L2", "Tunnels & VPN Overlays", "Loopback & Control"
	KernelInternal    bool
	AdminUp           bool
	LinkUp            bool
	State             string // "Up", "Down"
	SL                string // "u/u", "u/D", "A/D"
	MTU               int
	MAC               string
	Qdisc             string
	Driver            string
	SpeedMbps         int // >0 when known
	Duplex            string
	CarrierChanges    uint64
	HasCarrierChanges bool
	VLANID            int
	ParentIndex       int
	Parent            string
	Depth             int
	MasterIndex       int
	VRF               string
	ARPHRD            uint16
	Flags             uint32
	OperState         uint8
	Addresses         []Address
	Counters          Counters
	HasStats          bool
}

type VyOSMeta struct {
	Description     string
	SourceInterface string
}

// ParseLinks decodes Linux RTM_NEWLINK netlink messages into Interface records.
func ParseLinks(buf []byte) []Interface {
	var links []Interface
	for _, msg := range splitNetlinkMessages(buf) {
		if msg.msgType != rtmNewLink || len(msg.payload) < 16 {
			continue
		}
		arpType := binary.LittleEndian.Uint16(msg.payload[2:4])
		index := int(int32(binary.LittleEndian.Uint32(msg.payload[4:8]))) //nolint:gosec // G115: Linux rtnetlink ifi_index is signed int32 on the wire
		flags := binary.LittleEndian.Uint32(msg.payload[8:12])

		iface := Interface{
			Index:  index,
			ARPHRD: arpType,
			Flags:  flags,
			VRF:    "default",
		}
		foreignParent := false
		for _, attr := range parseAttrs(msg.payload[16:]) {
			switch attr.attrType {
			case iflaLinkNetNSID:
				foreignParent = true
			case iflaIfName:
				iface.Name = cString(attr.data)
			case iflaAddress:
				if len(attr.data) == 6 && arpType == arphrdEther {
					iface.MAC = net.HardwareAddr(attr.data).String()
				}
			case iflaMTU:
				if len(attr.data) >= 4 {
					iface.MTU = int(binary.LittleEndian.Uint32(attr.data[:4]))
				}
			case iflaLink:
				if len(attr.data) >= 4 {
					iface.ParentIndex = int(binary.LittleEndian.Uint32(attr.data[:4]))
				}
			case iflaQdisc:
				iface.Qdisc = cString(attr.data)
			case iflaMaster:
				if len(attr.data) >= 4 {
					iface.MasterIndex = int(binary.LittleEndian.Uint32(attr.data[:4]))
				}
			case iflaOperState:
				if len(attr.data) >= 1 {
					iface.OperState = attr.data[0]
				}
			case iflaLinkInfo:
				for _, sub := range parseAttrs(attr.data) {
					switch sub.attrType {
					case iflaInfoKind:
						iface.InfoKind = cString(sub.data)
					case iflaInfoData:
						if iface.InfoKind == "vlan" {
							for _, d := range parseAttrs(sub.data) {
								if d.attrType == iflaVlanID && len(d.data) >= 2 {
									iface.VLANID = int(binary.LittleEndian.Uint16(d.data[:2]))
								}
							}
						}
					}
				}
			case iflaStats64:
				if len(attr.data) >= 64 {
					iface.HasStats = true
					iface.Counters.RxPackets = binary.LittleEndian.Uint64(attr.data[0:8])
					iface.Counters.TxPackets = binary.LittleEndian.Uint64(attr.data[8:16])
					iface.Counters.RxBytes = binary.LittleEndian.Uint64(attr.data[16:24])
					iface.Counters.TxBytes = binary.LittleEndian.Uint64(attr.data[24:32])
					iface.Counters.RxErrors = binary.LittleEndian.Uint64(attr.data[32:40])
					iface.Counters.TxErrors = binary.LittleEndian.Uint64(attr.data[40:48])
					iface.Counters.RxDropped = binary.LittleEndian.Uint64(attr.data[48:56])
					iface.Counters.TxDropped = binary.LittleEndian.Uint64(attr.data[56:64])
					if len(attr.data) >= 120 {
						iface.Counters.Collisions = binary.LittleEndian.Uint64(attr.data[72:80])
						iface.Counters.RxCRCErr = binary.LittleEndian.Uint64(attr.data[96:104])
						iface.Counters.RxFifoErr = binary.LittleEndian.Uint64(attr.data[112:120])
					}
				}
			case iflaPropList:
				for _, prop := range parseAttrs(attr.data) {
					if prop.attrType == iflaAltIfName && iface.AltName == "" {
						iface.AltName = cString(prop.data)
					}
				}
			}
		}
		if iface.Name == "" {
			continue
		}
		if foreignParent {
			iface.ParentIndex = 0
		}
		iface.AdminUp = flags&iffUp != 0
		iface.LinkUp = iface.AdminUp && (flags&iffLowerUp != 0 || iface.OperState == ifOperUp || flags&iffLoopback != 0)
		if iface.LinkUp {
			iface.State = "Up"
			iface.SL = "u/u"
		} else if iface.AdminUp {
			iface.State = "Down"
			iface.SL = "u/D"
		} else {
			iface.State = "Down"
			iface.SL = "A/D"
		}
		if iface.MAC == "" {
			if flags&iffLoopback != 0 {
				iface.MAC = "00:00:00:00:00:00"
			} else {
				iface.MAC = "n/a"
			}
		}
		links = append(links, iface)
	}
	return links
}

// ParseAddrs decodes Linux RTM_NEWADDR netlink messages grouped by interface index.
func ParseAddrs(buf []byte) map[int][]Address {
	result := make(map[int][]Address)
	for _, msg := range splitNetlinkMessages(buf) {
		if msg.msgType != rtmNewAddr || len(msg.payload) < 8 {
			continue
		}
		family := msg.payload[0]
		if family != afInet && family != afInet6 {
			continue
		}
		prefixLen := int(msg.payload[1])
		flags := uint32(msg.payload[2])
		index := int(binary.LittleEndian.Uint32(msg.payload[4:8]))

		var addrRaw, localRaw []byte
		validLft := uint32(0xffffffff)
		for _, attr := range parseAttrs(msg.payload[8:]) {
			switch attr.attrType {
			case ifaAddress:
				addrRaw = attr.data
			case ifaLocal:
				localRaw = attr.data
			case ifaFlags:
				if len(attr.data) >= 4 {
					flags = binary.LittleEndian.Uint32(attr.data[:4])
				}
			case ifaCacheInfo:
				if len(attr.data) >= 8 {
					validLft = binary.LittleEndian.Uint32(attr.data[4:8])
				}
			}
		}
		if len(localRaw) == 0 {
			localRaw = addrRaw
		}
		localAddr, ok := netip.AddrFromSlice(localRaw)
		if !ok {
			continue
		}
		localAddr = localAddr.Unmap()

		var peer string
		cidr := fmt.Sprintf("%s/%d", localAddr.String(), prefixLen)
		if len(addrRaw) > 0 {
			if remoteAddr, ok := netip.AddrFromSlice(addrRaw); ok {
				remoteAddr = remoteAddr.Unmap()
				if remoteAddr != localAddr {
					cidr = localAddr.String()
					peer = fmt.Sprintf("%s/%d", remoteAddr.String(), prefixLen)
				}
			}
		}

		scope := classifyIPScope(localAddr)
		meta := ""
		if flags&ifaFPermanent == 0 && validLft != 0xffffffff && validLft > 0 && scope == "IPv4" {
			meta = "DHCP · " + formatLease(validLft)
		} else if flags&ifaFPermanent == 0 && validLft != 0xffffffff && validLft > 0 && scope == "IPv6 GUA" {
			meta = "Dynamic · " + formatLease(validLft)
		}
		result[index] = append(result[index], Address{
			CIDR:      cidr,
			Scope:     scope,
			Peer:      peer,
			Meta:      meta,
			Tentative: flags&ifaFTentative != 0,
			ValidLft:  validLft,
		})
	}
	return result
}

// ParseDefaultRoute returns the best IPv4 (or IPv6 fallback) unicast default route in the main table.
func ParseDefaultRoute(buf []byte, indexToName map[int]string) *DefaultRoute {
	v4, v6 := ParseDefaultRoutes(buf, indexToName)
	if v4 != nil {
		return v4
	}
	return v6
}

// ParseDefaultRoutes returns the lowest-metric IPv4 and IPv6 unicast default routes in the main table.
func ParseDefaultRoutes(buf []byte, indexToName map[int]string) (bestV4, bestV6 *DefaultRoute) {
	for _, msg := range splitNetlinkMessages(buf) {
		if msg.msgType != rtmNewRoute || len(msg.payload) < 12 {
			continue
		}
		family := msg.payload[0]
		if family != afInet && family != afInet6 {
			continue
		}
		dstLen := msg.payload[1]
		table := uint32(msg.payload[4])
		routeType := msg.payload[7]
		if dstLen != 0 || routeType != rtnUnicast {
			continue
		}
		var oif int
		var gw string
		var prio uint32
		for _, attr := range parseAttrs(msg.payload[12:]) {
			switch attr.attrType {
			case rtaTable:
				if len(attr.data) >= 4 {
					table = binary.LittleEndian.Uint32(attr.data[:4])
				}
			case rtaOIF:
				if len(attr.data) >= 4 {
					oif = int(binary.LittleEndian.Uint32(attr.data[:4]))
				}
			case rtaGateway:
				if addr, ok := netip.AddrFromSlice(attr.data); ok {
					gw = addr.Unmap().String()
				}
			case rtaPriority:
				if len(attr.data) >= 4 {
					prio = binary.LittleEndian.Uint32(attr.data[:4])
				}
			}
		}
		if table != rtTableMain || oif == 0 {
			continue
		}
		cand := &DefaultRoute{
			Family:   4,
			Gateway:  gw,
			IfIndex:  oif,
			IfName:   indexToName[oif],
			Priority: prio,
		}
		if family == afInet6 {
			cand.Family = 6
			if bestV6 == nil || cand.Priority < bestV6.Priority {
				bestV6 = cand
			}
		} else {
			if bestV4 == nil || cand.Priority < bestV4.Priority {
				bestV4 = cand
			}
		}
	}
	return bestV4, bestV6
}

// EnrichFromSysfs populates speed, duplex, carrier changes, and driver names from /sys/class/net.
func EnrichFromSysfs(root fs.FS, ifaces []Interface) {
	for i := range ifaces {
		dir := path.Join("sys/class/net", ifaces[i].Name)
		if data, err := fs.ReadFile(root, path.Join(dir, "speed")); err == nil {
			if sp, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && sp > 0 {
				ifaces[i].SpeedMbps = sp
			}
		}
		if data, err := fs.ReadFile(root, path.Join(dir, "duplex")); err == nil {
			d := strings.TrimSpace(string(data))
			if d == "full" || d == "half" {
				ifaces[i].Duplex = d
			}
		}
		if data, err := fs.ReadFile(root, path.Join(dir, "carrier_changes")); err == nil {
			if cc, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil {
				ifaces[i].CarrierChanges = cc
				ifaces[i].HasCarrierChanges = true
			}
		}
		if ifaces[i].Driver == "" {
			if data, err := fs.ReadFile(root, path.Join(dir, "device/uevent")); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "DRIVER=") {
						ifaces[i].Driver = strings.TrimSpace(strings.TrimPrefix(line, "DRIVER="))
						break
					}
				}
			}
		}
	}
}

// ParseVyOSInterfaceMeta reads ONLY non-sensitive interface descriptions and PPPoE
// source-interface references from VyOS config.boot syntax. All other stanzas and
// authentication blocks are ignored.
func ParseVyOSInterfaceMeta(configText string) map[string]VyOSMeta {
	out := make(map[string]VyOSMeta)
	scanner := bufio.NewScanner(strings.NewReader(configText))
	var stack []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "/*") || strings.HasPrefix(line, "*") || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasSuffix(line, "{") {
			head := strings.TrimSpace(strings.TrimSuffix(line, "{"))
			stack = append(stack, head)
			continue
		}
		if line == "}" {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		// Only inspect paths inside top-level `interfaces` stanza.
		if len(stack) < 2 || stack[0] != "interfaces" {
			continue
		}
		// stack[1] is e.g. "ethernet eth0" or "pppoe pppoe10" or "wireguard wg0"
		ifaceFields := strings.Fields(stack[1])
		if len(ifaceFields) < 2 {
			continue
		}
		target := ifaceFields[1]
		// Handle nested `vif 10` -> "eth3.10"
		if len(stack) == 3 {
			subFields := strings.Fields(stack[2])
			if len(subFields) == 2 && (subFields[0] == "vif" || subFields[0] == "vif-s") {
				target = target + "." + subFields[1]
			} else {
				continue
			}
		} else if len(stack) > 3 {
			continue
		}
		if strings.HasPrefix(line, "description ") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "description "))
			val = strings.Trim(val, `"'`)
			m := out[target]
			m.Description = val
			out[target] = m
		} else if strings.HasPrefix(line, "source-interface ") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "source-interface "))
			val = strings.Trim(val, `"'`)
			m := out[target]
			m.SourceInterface = val
			out[target] = m
		}
	}
	return out
}

// BuildHierarchy attaches addresses, resolves VRF names and parent/child relationships,
// classifies interface kinds, orders addresses canonically, and sorts interfaces into
// a deterministic tree order.
func BuildHierarchy(links []Interface, addrs map[int][]Address, meta map[string]VyOSMeta) []Interface {
	byIndex := make(map[int]*Interface, len(links))
	byName := make(map[string]*Interface, len(links))
	out := make([]Interface, len(links))
	copy(out, links)
	for i := range out {
		byIndex[out[i].Index] = &out[i]
		byName[out[i].Name] = &out[i]
	}

	// Pass 1: classify kind, attach addresses, VRF, metadata, and parent name.
	for i := range out {
		iface := &out[i]
		iface.Kind, iface.Group, iface.KernelInternal = classifyInterface(*iface)
		if m, ok := meta[iface.Name]; ok {
			if m.Description != "" {
				iface.Description = m.Description
			}
			if m.SourceInterface != "" && iface.Parent == "" {
				iface.Parent = m.SourceInterface
			}
		}
		if iface.MasterIndex > 0 {
			if master, ok := byIndex[iface.MasterIndex]; ok && master.InfoKind == "vrf" {
				iface.VRF = master.Name
			}
		}
		if iface.Parent == "" && iface.ParentIndex > 0 && iface.ParentIndex != iface.Index {
			if p, ok := byIndex[iface.ParentIndex]; ok {
				iface.Parent = p.Name
			}
		}
		// Fallback for VLAN names like "eth3.10" when ParentIndex wasn't populated.
		if iface.Parent == "" && iface.Kind == "VLAN" {
			if base, _, ok := strings.Cut(iface.Name, "."); ok {
				if _, exists := byName[base]; exists {
					iface.Parent = base
				}
			}
		}
		// Attach & sort addresses canonically; omit tentative LLAs on down NO-CARRIER links.
		rawAddrs := addrs[iface.Index]
		filtered := make([]Address, 0, len(rawAddrs))
		for _, a := range rawAddrs {
			if !iface.LinkUp && a.Tentative {
				continue
			}
			filtered = append(filtered, a)
		}
		slices.SortStableFunc(filtered, func(a, b Address) int {
			return scopeOrder(a.Scope) - scopeOrder(b.Scope)
		})
		iface.Addresses = filtered
	}

	// Pass 2: compute tree depth (bounded to avoid cycles).
	nameToIdx := make(map[string]int, len(out))
	for i := range out {
		nameToIdx[out[i].Name] = i
	}
	for i := range out {
		depth := 0
		cur := out[i].Parent
		for cur != "" && depth < 4 {
			pIdx, ok := nameToIdx[cur]
			if !ok || out[pIdx].Name == out[i].Name {
				break
			}
			depth++
			cur = out[pIdx].Parent
		}
		out[i].Depth = depth
	}

	// Pass 3: deterministic tree ordering within groups (roots sorted naturally, children right under parents).
	children := make(map[string][]int)
	var roots []int
	for i := range out {
		if out[i].Parent != "" {
			if _, ok := nameToIdx[out[i].Parent]; ok {
				children[out[i].Parent] = append(children[out[i].Parent], i)
				continue
			}
		}
		roots = append(roots, i)
	}
	cmpIface := func(a, b int) int {
		ga, gb := groupOrder(out[a].Group), groupOrder(out[b].Group)
		if ga != gb {
			return ga - gb
		}
		return naturalCompare(out[a].Name, out[b].Name)
	}
	slices.SortFunc(roots, cmpIface)
	for k := range children {
		slices.SortFunc(children[k], cmpIface)
	}

	ordered := make([]Interface, 0, len(out))
	visited := make([]bool, len(out))
	var visit func(idx int)
	visit = func(idx int) {
		if visited[idx] {
			return
		}
		visited[idx] = true
		ordered = append(ordered, out[idx])
		for _, childIdx := range children[out[idx].Name] {
			visit(childIdx)
		}
	}
	for _, r := range roots {
		visit(r)
	}
	for i := range out {
		if !visited[i] {
			visit(i)
		}
	}
	return ordered
}

func classifyInterface(iface Interface) (kind, group string, kernelInternal bool) {
	if iface.Flags&iffLoopback != 0 || iface.ARPHRD == arphrdLoopback || iface.Name == "lo" {
		return "Loopback", "Loopback & Control", false
	}
	if iface.ARPHRD == arphrdPIMReg || iface.InfoKind == "pimreg" || iface.InfoKind == "pim6reg" ||
		strings.HasPrefix(iface.Name, "pim") || iface.Name == "sit0" || iface.Name == "gre0" ||
		iface.Name == "gretap0" || iface.Name == "erspan0" || iface.Name == "ip6tnl0" || iface.Name == "ip6gre0" {
		return "Kernel", "Loopback & Control", true
	}
	switch iface.InfoKind {
	case "vlan":
		return "VLAN", "Physical & L2", false
	case "bridge":
		return "Bridge", "Physical & L2", false
	case "bond":
		return "Bond", "Physical & L2", false
	case "wireguard":
		return "WireGuard", "Tunnels & VPN Overlays", false
	case "xfrm", "vti", "vti6":
		return "IPsec", "Tunnels & VPN Overlays", false
	case "vrf":
		return "VRF", "Loopback & Control", true
	case "veth":
		return "Virtual", "Loopback & Control", true
	case "dummy":
		return "Dummy", "Loopback & Control", false
	case "tun", "tap", "gre", "gretap", "ipip", "sit", "vxlan", "geneve":
		return "Tunnel", "Tunnels & VPN Overlays", false
	}
	if iface.ARPHRD == arphrdPPP || strings.HasPrefix(iface.Name, "pppoe") || strings.HasPrefix(iface.Name, "ppp") {
		return "PPPoE", "Physical & L2", false
	}
	if strings.HasPrefix(iface.Name, "wg") {
		return "WireGuard", "Tunnels & VPN Overlays", false
	}
	if strings.HasPrefix(iface.Name, "xfrm") {
		return "IPsec", "Tunnels & VPN Overlays", false
	}
	if strings.Contains(iface.Name, ".") && iface.ARPHRD == arphrdEther {
		return "VLAN", "Physical & L2", false
	}
	return "Ethernet", "Physical & L2", false
}

func classifyIPScope(addr netip.Addr) string {
	if addr.Is4() {
		return "IPv4"
	}
	if addr.IsLinkLocalUnicast() {
		return "IPv6 LLA"
	}
	if addr.IsLoopback() {
		return "IPv6"
	}
	b := addr.As16()
	if b[0]&0xfe == 0xfc { // fc00::/7
		return "IPv6 ULA"
	}
	if b[0]&0xe0 == 0x20 { // 2000::/3
		return "IPv6 GUA"
	}
	return "IPv6"
}

func scopeOrder(scope string) int {
	switch scope {
	case "IPv4":
		return 0
	case "IPv6 GUA":
		return 1
	case "IPv6 ULA":
		return 2
	case "IPv6 LLA":
		return 3
	default:
		return 4
	}
}

func groupOrder(group string) int {
	switch group {
	case "Physical & L2":
		return 0
	case "Tunnels & VPN Overlays":
		return 1
	case "Loopback & Control":
		return 2
	default:
		return 3
	}
}

func formatLease(seconds uint32) string {
	if seconds >= 86400 {
		return fmt.Sprintf("%dd", seconds/86400)
	}
	if seconds >= 3600 {
		return fmt.Sprintf("%dh", seconds/3600)
	}
	if seconds >= 60 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%ds", seconds)
}

func naturalCompare(a, b string) int {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		da := a[i] >= '0' && a[i] <= '9'
		db := b[j] >= '0' && b[j] <= '9'
		if da && db {
			i0, j0 := i, j
			for i < len(a) && a[i] >= '0' && a[i] <= '9' {
				i++
			}
			for j < len(b) && b[j] >= '0' && b[j] <= '9' {
				j++
			}
			na, _ := strconv.Atoi(a[i0:i])
			nb, _ := strconv.Atoi(b[j0:j])
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			continue
		}
		if a[i] != b[j] {
			if a[i] < b[j] {
				return -1
			}
			return 1
		}
		i++
		j++
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

type nlMsg struct {
	msgType uint16
	payload []byte
}

func splitNetlinkMessages(buf []byte) []nlMsg {
	var msgs []nlMsg
	for len(buf) >= nlmsgHdrLen {
		msgLen := int(binary.LittleEndian.Uint32(buf[0:4]))
		msgType := binary.LittleEndian.Uint16(buf[4:6])
		if msgLen < nlmsgHdrLen || msgLen > len(buf) {
			break
		}
		if msgType == nlmsgDone || msgType == nlmsgError {
			break
		}
		msgs = append(msgs, nlMsg{msgType: msgType, payload: buf[nlmsgHdrLen:msgLen]})
		step := align4(msgLen)
		if step >= len(buf) {
			break
		}
		buf = buf[step:]
	}
	return msgs
}

type rtAttr struct {
	attrType uint16
	data     []byte
}

func parseAttrs(buf []byte) []rtAttr {
	var attrs []rtAttr
	for len(buf) >= 4 {
		attrLen := int(binary.LittleEndian.Uint16(buf[0:2]))
		attrType := binary.LittleEndian.Uint16(buf[2:4]) & 0x3fff // mask NLA_F_NESTED / NLA_F_NET_BYTEORDER
		if attrLen < 4 || attrLen > len(buf) {
			break
		}
		attrs = append(attrs, rtAttr{attrType: attrType, data: buf[4:attrLen]})
		step := align4(attrLen)
		if step >= len(buf) {
			break
		}
		buf = buf[step:]
	}
	return attrs
}

func align4(n int) int {
	return (n + 3) &^ 3
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
