package services

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// DHCPPool represents one configured DHCPv4 subnet and its live lease occupancy.
type DHCPPool struct {
	Network        string
	Subnet         string
	ActiveLeases   int
	Capacity       int
	UtilizationPct float64
	Status         string // "Healthy", "Warning", "Critical"
}

// ContainerStatus summarizes a Podman container (from podman.sock or VyOS config).
type ContainerStatus struct {
	Name    string
	Image   string
	State   string // "running", "exited", "configured"
	Status  string
	Network string
	Source  string // "podman.sock" or "config.boot"
}

// VRRPGroup represents a VyOS high-availability VRRP group with live VIP ownership.
type VRRPGroup struct {
	Name      string
	VRID      string
	Interface string
	Priority  string
	Addresses []string
	State     string // "MASTER", "BACKUP", "Down"
}

// IPsecPeer represents a VyOS IPsec site-to-site peer (all secrets omitted).
type IPsecPeer struct {
	Name         string
	LocalAddress string
	AuthMode     string
	BindIface    string
	State        string // "Up", "Down", "Configured"
	Description  string
}

// CollectDHCPPools combines VyOS `service dhcp-server` subnet pool ranges with active
// leases from Kea CSV or ISC dhcpd lease files.
func CollectDHCPPools(root fs.FS, cfgRoot *vyosconfig.Node, nowUnix int64) []DHCPPool {
	type poolSpec struct {
		network string
		prefix  netip.Prefix
		cap     int
		active  int
	}
	var specs []*poolSpec

	if cfgRoot != nil {
		if svc := findCfgChild(cfgRoot, "service"); svc != nil {
			if dhcp := findCfgChild(svc, "dhcp-server"); dhcp != nil {
				for _, sn := range dhcp.Children {
					if !strings.HasPrefix(sn.Name, "shared-network-name ") {
						continue
					}
					netName := strings.TrimPrefix(sn.Name, "shared-network-name ")
					for _, sub := range sn.Children {
						if !strings.HasPrefix(sub.Name, "subnet ") {
							continue
						}
						cidrStr := strings.TrimPrefix(sub.Name, "subnet ")
						pfx, err := netip.ParsePrefix(cidrStr)
						if err != nil {
							continue
						}
						poolCap := 0
						for _, rc := range sub.Children {
							if !strings.HasPrefix(rc.Name, "range ") {
								continue
							}
							var startStr, stopStr string
							for _, leaf := range rc.Children {
								switch leaf.Name {
								case "start":
									startStr = leaf.Value
								case "stop":
									stopStr = leaf.Value
								}
							}
							poolCap += ipv4RangeCount(startStr, stopStr)
						}
						if poolCap == 0 && pfx.Addr().Is4() && pfx.Bits() >= 16 && pfx.Bits() <= 30 {
							poolCap = (1 << (32 - pfx.Bits())) - 2
						}
						specs = append(specs, &poolSpec{
							network: netName,
							prefix:  pfx,
							cap:     poolCap,
						})
					}
				}
			}
		}
	}

	// Count unique active lease IPs per subnet.
	activeIPs := make(map[netip.Addr]struct{})
	if root != nil {
		for _, path := range []string{
			"run/kea/dhcp4-leases.csv",
			"var/lib/kea/dhcp4-leases.csv",
			"config/dhcpd.leases",
			"var/lib/dhcp/dhcpd.leases",
		} {
			f, err := root.Open(path)
			if err != nil {
				continue
			}
			collectActiveLeaseIPs(f, path, nowUnix, activeIPs)
			_ = f.Close()
		}
	}

	for ip := range activeIPs {
		for _, sp := range specs {
			if sp.prefix.Contains(ip) {
				sp.active++
				break
			}
		}
	}

	out := make([]DHCPPool, 0, len(specs))
	for _, sp := range specs {
		pct := 0.0
		if sp.cap > 0 {
			pct = 100.0 * float64(sp.active) / float64(sp.cap)
		}
		st := "Healthy"
		if pct >= 95 {
			st = "Critical"
		} else if pct >= 80 {
			st = "Warning"
		}
		out = append(out, DHCPPool{
			Network:        sp.network,
			Subnet:         sp.prefix.String(),
			ActiveLeases:   sp.active,
			Capacity:       sp.cap,
			UtilizationPct: pct,
			Status:         st,
		})
	}
	return out
}

func ipv4RangeCount(startStr, stopStr string) int {
	a, err1 := netip.ParseAddr(startStr)
	b, err2 := netip.ParseAddr(stopStr)
	if err1 != nil || err2 != nil || !a.Is4() || !b.Is4() {
		return 0
	}
	a4, b4 := a.As4(), b.As4()
	au := binary.BigEndian.Uint32(a4[:])
	bu := binary.BigEndian.Uint32(b4[:])
	if bu < au {
		return 0
	}
	return int(bu-au) + 1
}

func collectActiveLeaseIPs(r io.Reader, path string, nowUnix int64, dst map[netip.Addr]struct{}) {
	br := bufio.NewReader(r)
	peek, _ := br.Peek(64)
	first := strings.TrimSpace(string(peek))
	if strings.HasPrefix(first, "address,hwaddr,") || strings.HasSuffix(path, ".csv") {
		cr := csv.NewReader(br)
		cr.FieldsPerRecord = -1
		header, err := cr.Read()
		if err != nil {
			return
		}
		idxAddr, idxExp, idxState := -1, -1, -1
		for i, col := range header {
			switch strings.TrimSpace(col) {
			case "address":
				idxAddr = i
			case "expire":
				idxExp = i
			case "state":
				idxState = i
			}
		}
		if idxAddr < 0 {
			return
		}
		for {
			rec, err := cr.Read()
			if err != nil {
				break
			}
			if idxAddr >= len(rec) {
				continue
			}
			if idxState >= 0 && idxState < len(rec) && rec[idxState] != "" && rec[idxState] != "0" {
				continue
			}
			if idxExp >= 0 && idxExp < len(rec) && rec[idxExp] != "" {
				if exp, err := strconv.ParseInt(rec[idxExp], 10, 64); err == nil && exp > 0 && exp < nowUnix {
					continue
				}
			}
			if addr, err := netip.ParseAddr(strings.TrimSpace(rec[idxAddr])); err == nil {
				dst[addr] = struct{}{}
			}
		}
		return
	}
	sc := bufio.NewScanner(br)
	var curIP string
	active := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "lease ") && strings.HasSuffix(line, "{"):
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				curIP = fields[1]
				active = true
			}
		case curIP != "" && strings.HasPrefix(line, "binding state "):
			active = strings.Contains(line, "active")
		case curIP != "" && line == "}":
			if active {
				if addr, err := netip.ParseAddr(curIP); err == nil {
					dst[addr] = struct{}{}
				}
			}
			curIP = ""
		}
	}
}

// CollectContainers queries Podman read-only via its UNIX socket (default
// /run/podman/podman.sock) and falls back to VyOS `container` stanzas in config.boot.
func CollectContainers(ctx context.Context, sockPath string, cfgRoot *vyosconfig.Node) []ContainerStatus {
	if sockPath == "" {
		sockPath = "/run/podman/podman.sock"
	}
	if live, ok := queryPodmanSocket(ctx, sockPath); ok {
		return live
	}
	return extractConfiguredContainers(cfgRoot)
}

func queryPodmanSocket(ctx context.Context, sockPath string) ([]ContainerStatus, bool) {
	cli := &http.Client{
		Timeout: 1500 * time.Millisecond,
		Transport: &http.Transport{
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dctx, "unix", sockPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://d/v4.0.0/libpod/containers/json?all=true", nil)
	if err != nil {
		return nil, false
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var raw []struct {
		Names    []string `json:"Names"`
		Image    string   `json:"Image"`
		State    string   `json:"State"`
		Status   string   `json:"Status"`
		Networks []string `json:"Networks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&raw); err != nil {
		return nil, false
	}
	out := make([]ContainerStatus, 0, len(raw))
	for _, c := range raw {
		name := "container"
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		netStr := strings.Join(c.Networks, ", ")
		if netStr == "" {
			netStr = "host"
		}
		status := c.Status
		if status == "" {
			status = c.State
		}
		out = append(out, ContainerStatus{
			Name:    name,
			Image:   c.Image,
			State:   c.State,
			Status:  status,
			Network: netStr,
			Source:  "podman.sock",
		})
	}
	return out, true
}

func extractConfiguredContainers(cfgRoot *vyosconfig.Node) []ContainerStatus {
	if cfgRoot == nil {
		return nil
	}
	cont := findCfgChild(cfgRoot, "container")
	if cont == nil {
		return nil
	}
	var out []ContainerStatus
	for _, ch := range cont.Children {
		if !strings.HasPrefix(ch.Name, "name ") {
			continue
		}
		cs := ContainerStatus{
			Name:    strings.TrimPrefix(ch.Name, "name "),
			State:   "configured",
			Status:  "Configured (podman.sock not readable)",
			Network: "host",
			Source:  "config.boot",
		}
		var nets []string
		for _, sub := range ch.Children {
			switch {
			case sub.Name == "image":
				cs.Image = sub.Value
			case sub.Name == "network" && sub.Value != "":
				nets = append(nets, sub.Value)
			case strings.HasPrefix(sub.Name, "network "):
				nets = append(nets, strings.TrimPrefix(sub.Name, "network "))
			case sub.Name == "allow-host-networks":
				nets = append(nets, "host")
			}
		}
		if len(nets) > 0 {
			cs.Network = strings.Join(nets, ", ")
		}
		out = append(out, cs)
	}
	return out
}

// CollectVRRP extracts configured VyOS VRRP groups and detects live MASTER vs BACKUP
// state by checking whether each group's virtual IP is currently present on the interface.
func CollectVRRP(cfgRoot *vyosconfig.Node, ifaces []collect.Interface) []VRRPGroup {
	if cfgRoot == nil {
		return nil
	}
	ha := findCfgChild(cfgRoot, "high-availability")
	if ha == nil {
		return nil
	}
	vrrp := findCfgChild(ha, "vrrp")
	if vrrp == nil {
		return nil
	}

	ifaceByName := make(map[string]collect.Interface, len(ifaces))
	for _, it := range ifaces {
		ifaceByName[it.Name] = it
	}

	var out []VRRPGroup
	for _, grp := range vrrp.Children {
		if !strings.HasPrefix(grp.Name, "group ") {
			continue
		}
		vg := VRRPGroup{
			Name:  strings.TrimPrefix(grp.Name, "group "),
			State: "BACKUP",
		}
		for _, sub := range grp.Children {
			switch sub.Name {
			case "interface":
				vg.Interface = sub.Value
			case "vrid":
				vg.VRID = sub.Value
			case "priority":
				vg.Priority = sub.Value
			case "address":
				if sub.Value != "" {
					vg.Addresses = append(vg.Addresses, sub.Value)
				}
			}
		}
		if iface, ok := ifaceByName[vg.Interface]; ok {
			if !iface.LinkUp {
				vg.State = "Down"
			} else {
				for _, vip := range vg.Addresses {
					vipHost := strings.Split(vip, "/")[0]
					for _, a := range iface.Addresses {
						if strings.Split(a.CIDR, "/")[0] == vipHost {
							vg.State = "MASTER"
							break
						}
					}
					if vg.State == "MASTER" {
						break
					}
				}
			}
		}
		out = append(out, vg)
	}
	return out
}

// CollectIPsec extracts configured VyOS IPsec site-to-site peers (omitting all secrets)
// and correlates them with live VTI/XFRM tunnel interface link states.
func CollectIPsec(cfgRoot *vyosconfig.Node, ifaces []collect.Interface) []IPsecPeer {
	if cfgRoot == nil {
		return nil
	}
	vpn := findCfgChild(cfgRoot, "vpn")
	if vpn == nil {
		return nil
	}
	ipsec := findCfgChild(vpn, "ipsec")
	if ipsec == nil {
		return nil
	}
	s2s := findCfgChild(ipsec, "site-to-site")
	if s2s == nil {
		return nil
	}

	ifaceByName := make(map[string]collect.Interface, len(ifaces))
	for _, it := range ifaces {
		ifaceByName[it.Name] = it
	}

	var out []IPsecPeer
	for _, p := range s2s.Children {
		if !strings.HasPrefix(p.Name, "peer ") {
			continue
		}
		peer := IPsecPeer{
			Name:  strings.TrimPrefix(p.Name, "peer "),
			State: "Configured",
		}
		for _, sub := range p.Children {
			switch sub.Name {
			case "local-address":
				peer.LocalAddress = sub.Value
			case "description":
				peer.Description = sub.Value
			case "authentication":
				if m := findCfgChild(sub, "mode"); m != nil {
					peer.AuthMode = m.Value
				}
			case "vti":
				if b := findCfgChild(sub, "bind"); b != nil {
					peer.BindIface = b.Value
				}
			}
		}
		if peer.BindIface != "" {
			if iface, ok := ifaceByName[peer.BindIface]; ok {
				if iface.LinkUp {
					peer.State = "Up"
				} else {
					peer.State = "Down"
				}
			}
		}
		out = append(out, peer)
	}

	// Also surface live XFRM/VTI interfaces even if configured outside site-to-site.
	seenBind := make(map[string]bool, len(out))
	for _, p := range out {
		if p.BindIface != "" {
			seenBind[p.BindIface] = true
		}
	}
	for _, it := range ifaces {
		if it.Kind == "IPsec" && !seenBind[it.Name] {
			st := "Down"
			if it.LinkUp {
				st = "Up"
			}
			out = append(out, IPsecPeer{
				Name:        it.Name,
				BindIface:   it.Name,
				State:       st,
				Description: fmt.Sprintf("Kernel IPsec tunnel (%s, MTU %d)", it.Kind, it.MTU),
			})
		}
	}
	return out
}

func findCfgChild(n *vyosconfig.Node, name string) *vyosconfig.Node {
	if n == nil {
		return nil
	}
	for _, ch := range n.Children {
		if ch.Name == name {
			return ch
		}
	}
	return nil
}
