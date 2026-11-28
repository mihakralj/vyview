package collect

import (
	"encoding/binary"
	"net/netip"
	"testing"
	"testing/fstest"
)

func buildNLMsg(msgType uint16, payload []byte) []byte {
	total := nlmsgHdrLen + len(payload)
	buf := make([]byte, align4(total))
	binary.LittleEndian.PutUint32(buf[0:4], uint32(total))
	binary.LittleEndian.PutUint16(buf[4:6], msgType)
	copy(buf[nlmsgHdrLen:], payload)
	return buf
}

func buildAttr(attrType uint16, data []byte) []byte {
	total := 4 + len(data)
	buf := make([]byte, align4(total))
	binary.LittleEndian.PutUint16(buf[0:2], uint16(total))
	binary.LittleEndian.PutUint16(buf[2:4], attrType)
	copy(buf[4:], data)
	return buf
}

func u32Bytes(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func u16Bytes(v uint16) []byte {
	b := make([]byte, 2)
	binary.LittleEndian.PutUint16(b, v)
	return b
}

func TestParseLinksAddrsRouteAndHierarchy(t *testing.T) {
	// Build synthetic RTNetlink dump matching real Mono Gateway layout:
	// lo (1), eth0 (3, up, DHCP + LLA), eth1 (4, NO-CARRIER + tentative LLA),
	// eth3 (5, up), eth3.10@eth3 (9, VLAN 10), pppoe10 (25, P2P), pim6reg (7, kernel internal).
	makeLink := func(idx int, arp uint16, flags uint32, oper uint8, attrs ...[]byte) []byte {
		hdr := make([]byte, 16)
		binary.LittleEndian.PutUint16(hdr[2:4], arp)
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(idx))
		binary.LittleEndian.PutUint32(hdr[8:12], flags)
		payload := append(hdr, buildAttr(iflaOperState, []byte{oper})...)
		for _, a := range attrs {
			payload = append(payload, a...)
		}
		return buildNLMsg(rtmNewLink, payload)
	}

	stats := make([]byte, 120)
	binary.LittleEndian.PutUint64(stats[0:8], 9811204)   // rx_packets
	binary.LittleEndian.PutUint64(stats[8:16], 4102667)  // tx_packets
	binary.LittleEndian.PutUint64(stats[16:24], 1336000) // rx_bytes
	binary.LittleEndian.PutUint64(stats[24:32], 512000)  // tx_bytes
	binary.LittleEndian.PutUint64(stats[32:40], 2)       // rx_errors
	binary.LittleEndian.PutUint64(stats[48:56], 12)      // rx_dropped

	vlanInfo := buildAttr(iflaLinkInfo, append(
		buildAttr(iflaInfoKind, []byte("vlan\x00")),
		buildAttr(iflaInfoData, buildAttr(iflaVlanID, u16Bytes(10)))...,
	))
	eth0Prop := buildAttr(iflaPropList, buildAttr(iflaAltIfName, []byte("end1\x00")))

	var linkStream []byte
	linkStream = append(linkStream, makeLink(1, arphrdLoopback, iffLoopback|iffUp|iffLowerUp, ifOperUnknown,
		buildAttr(iflaIfName, []byte("lo\x00")), buildAttr(iflaMTU, u32Bytes(65536)))...)
	linkStream = append(linkStream, makeLink(3, arphrdEther, iffUp|iffLowerUp, ifOperUp,
		buildAttr(iflaIfName, []byte("eth0\x00")),
		buildAttr(iflaAddress, []byte{0xe8, 0xf6, 0xd7, 0x00, 0x16, 0x00}),
		buildAttr(iflaMTU, u32Bytes(1500)),
		eth0Prop)...)
	linkStream = append(linkStream, makeLink(4, arphrdEther, iffUp, ifOperDown,
		buildAttr(iflaIfName, []byte("eth1\x00")),
		buildAttr(iflaAddress, []byte{0xe8, 0xf6, 0xd7, 0x00, 0x16, 0x01}),
		buildAttr(iflaMTU, u32Bytes(1500)))...)
	linkStream = append(linkStream, makeLink(5, arphrdEther, iffUp|iffLowerUp, ifOperUp,
		buildAttr(iflaIfName, []byte("eth3\x00")),
		buildAttr(iflaAddress, []byte{0xe8, 0xf6, 0xd7, 0x00, 0x16, 0x02}),
		buildAttr(iflaMTU, u32Bytes(1500)),
		buildAttr(iflaStats64, stats))...)
	linkStream = append(linkStream, makeLink(7, arphrdPIMReg, iffNoARP|iffUp|iffLowerUp, ifOperUnknown,
		buildAttr(iflaIfName, []byte("pim6reg\x00")), buildAttr(iflaMTU, u32Bytes(1452)))...)
	linkStream = append(linkStream, makeLink(9, arphrdEther, iffUp|iffLowerUp, ifOperUp,
		buildAttr(iflaIfName, []byte("eth3.10\x00")),
		buildAttr(iflaAddress, []byte{0xe8, 0xf6, 0xd7, 0x00, 0x16, 0x02}),
		buildAttr(iflaMTU, u32Bytes(1500)),
		buildAttr(iflaLink, u32Bytes(5)),
		vlanInfo)...)
	linkStream = append(linkStream, makeLink(25, arphrdPPP, iffPointToPoint|iffUp|iffLowerUp, ifOperUnknown,
		buildAttr(iflaIfName, []byte("pppoe10\x00")),
		buildAttr(iflaMTU, u32Bytes(1492)))...)

	links := ParseLinks(linkStream)
	if len(links) != 7 {
		t.Fatalf("expected 7 links, got %d", len(links))
	}

	makeAddr := func(family byte, prefixLen byte, flags uint32, idx int, local, peer string, validLft uint32) []byte {
		hdr := make([]byte, 8)
		hdr[0] = family
		hdr[1] = prefixLen
		hdr[2] = byte(flags)
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(idx))
		payload := append(hdr, buildAttr(ifaFlags, u32Bytes(flags))...)
		la := netip.MustParseAddr(local).AsSlice()
		if peer != "" {
			pa := netip.MustParseAddr(peer).AsSlice()
			payload = append(payload, buildAttr(ifaLocal, la)...)
			payload = append(payload, buildAttr(ifaAddress, pa)...)
		} else {
			payload = append(payload, buildAttr(ifaAddress, la)...)
		}
		ci := make([]byte, 16)
		binary.LittleEndian.PutUint32(ci[0:4], validLft)
		binary.LittleEndian.PutUint32(ci[4:8], validLft)
		payload = append(payload, buildAttr(ifaCacheInfo, ci)...)
		return buildNLMsg(rtmNewAddr, payload)
	}

	var addrStream []byte
	addrStream = append(addrStream, makeAddr(afInet, 16, 0, 3, "192.168.1.185", "", 81147)...)
	addrStream = append(addrStream, makeAddr(afInet6, 64, ifaFPermanent, 3, "fe80::eaf6:d7ff:fe00:1600", "", 0xffffffff)...)
	addrStream = append(addrStream, makeAddr(afInet6, 64, ifaFPermanent, 3, "fd00:1::185", "", 0xffffffff)...)
	addrStream = append(addrStream, makeAddr(afInet6, 64, ifaFPermanent, 3, "2001:db8:1::185", "", 0xffffffff)...)
	addrStream = append(addrStream, makeAddr(afInet6, 64, ifaFTentative|ifaFPermanent, 4, "fe80::eaf6:d7ff:fe00:1601", "", 0xffffffff)...)
	addrStream = append(addrStream, makeAddr(afInet, 32, ifaFPermanent, 25, "10.99.50.16", "10.99.50.1", 0xffffffff)...)

	addrs := ParseAddrs(addrStream)

	sysRoot := fstest.MapFS{
		"sys/class/net/eth0/speed":           {Data: []byte("1000\n")},
		"sys/class/net/eth0/duplex":          {Data: []byte("full\n")},
		"sys/class/net/eth0/device/uevent":   {Data: []byte("DRIVER=fsl_dpaa_eth\n")},
		"sys/class/net/eth3/speed":           {Data: []byte("10000\n")},
		"sys/class/net/eth3/duplex":          {Data: []byte("full\n")},
		"sys/class/net/eth3/carrier_changes": {Data: []byte("2\n")},
	}
	EnrichFromSysfs(sysRoot, links)

	cfg := `
interfaces {
    ethernet eth0 {
        description "MGMT (left RJ45)"
    }
    ethernet eth3 {
        description "SFP+ left"
        vif 10 {
            description "ISP trunk"
        }
    }
    pppoe pppoe10 {
        authentication {
            password "SUPER-SECRET-PASSWORD"
        }
        description "Fiber uplink"
        source-interface eth3.10
    }
}
system {
    login {
        user vyos {
            authentication {
                encrypted-password "$6$secret"
            }
        }
    }
}
`
	meta := ParseVyOSInterfaceMeta(cfg)
	if meta["eth0"].Description != "MGMT (left RJ45)" || meta["eth3.10"].Description != "ISP trunk" || meta["pppoe10"].SourceInterface != "eth3.10" {
		t.Fatalf("unexpected VyOS meta: %+v", meta)
	}

	ordered := BuildHierarchy(links, addrs, meta)
	byName := map[string]Interface{}
	var names []string
	for _, it := range ordered {
		byName[it.Name] = it
		names = append(names, it.Name)
	}
	// Verify tree order: eth0, eth1, eth3, eth3.10, pppoe10, lo, pim6reg
	if names[2] != "eth3" || names[3] != "eth3.10" || names[4] != "pppoe10" {
		t.Fatalf("expected nested eth3 -> eth3.10 -> pppoe10 order, got %v", names)
	}
	eth0 := byName["eth0"]
	if eth0.AltName != "end1" || eth0.SpeedMbps != 1000 || eth0.Driver != "fsl_dpaa_eth" {
		t.Fatalf("unexpected eth0 enrichment: %+v", eth0)
	}
	if len(eth0.Addresses) != 4 || eth0.Addresses[0].Scope != "IPv4" || eth0.Addresses[0].Meta != "DHCP · 22h" ||
		eth0.Addresses[1].Scope != "IPv6 GUA" || eth0.Addresses[2].Scope != "IPv6 ULA" || eth0.Addresses[3].Scope != "IPv6 LLA" {
		t.Fatalf("expected canonical IPv4/GUA/ULA/LLA order on eth0, got %+v", eth0.Addresses)
	}
	if len(byName["eth1"].Addresses) != 0 {
		t.Fatalf("expected tentative LLA omitted on down eth1, got %+v", byName["eth1"].Addresses)
	}
	if byName["eth3"].Counters.RxErrors != 2 || byName["eth3"].Counters.RxDropped != 12 {
		t.Fatalf("unexpected eth3 counters: %+v", byName["eth3"].Counters)
	}
	if byName["eth3.10"].Depth != 1 || byName["eth3.10"].VLANID != 10 || byName["pppoe10"].Depth != 2 || byName["pppoe10"].Parent != "eth3.10" {
		t.Fatalf("unexpected hierarchy depths: eth3.10=%+v pppoe10=%+v", byName["eth3.10"], byName["pppoe10"])
	}
	if len(byName["pppoe10"].Addresses) != 1 || byName["pppoe10"].Addresses[0].Peer != "10.99.50.1/32" {
		t.Fatalf("expected P2P peer on pppoe10, got %+v", byName["pppoe10"].Addresses)
	}
	if !byName["pim6reg"].KernelInternal {
		t.Fatalf("expected pim6reg marked KernelInternal")
	}

	// Default route parsing
	rtHdr := make([]byte, 12)
	rtHdr[0] = afInet
	rtHdr[4] = rtTableMain
	rtHdr[7] = rtnUnicast
	rtPayload := append(rtHdr, buildAttr(rtaOIF, u32Bytes(25))...)
	rtPayload = append(rtPayload, buildAttr(rtaGateway, netip.MustParseAddr("10.99.50.1").AsSlice())...)
	rtBuf := buildNLMsg(rtmNewRoute, rtPayload)
	def := ParseDefaultRoute(rtBuf, map[int]string{25: "pppoe10"})
	if def == nil || def.IfName != "pppoe10" || def.Gateway != "10.99.50.1" {
		t.Fatalf("unexpected default route: %+v", def)
	}
}
