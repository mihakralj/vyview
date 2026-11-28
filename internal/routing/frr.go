package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	vyexec "github.com/mihakralj/vyview/internal/exec"
)

type Route struct {
	Prefix    string
	Family    int // 4 or 6
	Protocol  string
	VRF       string
	NextHop   string
	Interface string
	Distance  int
	Metric    int
	Selected  bool
	Installed bool
	Uptime    string
}

type Neighbor struct {
	Peer      string
	ASN       string
	Protocol  string // "BGP" or "BFD"
	State     string
	Prefixes  int
	Uptime    string
	Interface string
}

type Snapshot struct {
	Routes    []Route
	Neighbors []Neighbor
}

// Collect queries FRR read-only JSON endpoints via the allowlisted exec runner.
func Collect(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	var firstErr error
	if raw, err := vyexec.RunVtyshJSON(ctx, "ip-route"); err == nil {
		snap.Routes = append(snap.Routes, ParseRoutesJSON(raw, 4)...)
	} else {
		firstErr = err
	}
	if raw, err := vyexec.RunVtyshJSON(ctx, "ipv6-route"); err == nil {
		snap.Routes = append(snap.Routes, ParseRoutesJSON(raw, 6)...)
	}
	if raw, err := vyexec.RunVtyshJSON(ctx, "bgp-summary"); err == nil {
		snap.Neighbors = append(snap.Neighbors, ParseBGPSummaryJSON(raw)...)
	}
	if raw, err := vyexec.RunVtyshJSON(ctx, "bfd-peers"); err == nil {
		snap.Neighbors = append(snap.Neighbors, ParseBFDPeersJSON(raw)...)
	}
	if len(snap.Routes) == 0 && len(snap.Neighbors) == 0 && firstErr != nil {
		return snap, firstErr
	}
	return snap, nil
}

type frrRouteEntry struct {
	Protocol  string `json:"protocol"`
	VRFName   string `json:"vrfName"`
	Prefix    string `json:"prefix"`
	Distance  int    `json:"distance"`
	Metric    int    `json:"metric"`
	Selected  bool   `json:"selected"`
	Installed bool   `json:"installed"`
	Uptime    string `json:"uptime"`
	Nexthops  []struct {
		IP               string `json:"ip"`
		InterfaceName    string `json:"interfaceName"`
		DirectlyConnected bool   `json:"directlyConnected"`
		Active           bool   `json:"active"`
	} `json:"nexthops"`
}

func ParseRoutesJSON(raw []byte, family int) []Route {
	var table map[string][]frrRouteEntry
	if err := json.Unmarshal(raw, &table); err != nil {
		return nil
	}
	prefixes := make([]string, 0, len(table))
	for p := range table {
		prefixes = append(prefixes, p)
	}
	slices.Sort(prefixes)

	var out []Route
	for _, pfx := range prefixes {
		for _, entry := range table[pfx] {
			nh := "On-link"
			iface := "—"
			if len(entry.Nexthops) > 0 {
				chosen := entry.Nexthops[0]
				for _, cand := range entry.Nexthops {
					if cand.Active {
						chosen = cand
						break
					}
				}
				if chosen.IP != "" {
					nh = chosen.IP
				} else if chosen.DirectlyConnected {
					nh = "On-link"
				}
				if chosen.InterfaceName != "" {
					iface = chosen.InterfaceName
				}
			}
			vrf := entry.VRFName
			if vrf == "" {
				vrf = "default"
			}
			prefix := entry.Prefix
			if prefix == "" {
				prefix = pfx
			}
			out = append(out, Route{
				Prefix:    prefix,
				Family:    family,
				Protocol:  strings.ToUpper(entry.Protocol),
				VRF:       vrf,
				NextHop:   nh,
				Interface: iface,
				Distance:  entry.Distance,
				Metric:    entry.Metric,
				Selected:  entry.Selected,
				Installed: entry.Installed,
				Uptime:    entry.Uptime,
			})
		}
	}
	return out
}

func ParseBGPSummaryJSON(raw []byte) []Neighbor {
	var top map[string]struct {
		Peers map[string]struct {
			RemoteAS   int    `json:"remoteAs"`
			State      string `json:"state"`
			PfxRcd     int    `json:"pfxRcd"`
			PeerUptime string `json:"peerUptime"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []Neighbor
	for _, afi := range top {
		for addr, peer := range afi.Peers {
			if seen[addr] {
				continue
			}
			seen[addr] = true
			st := peer.State
			if st == "" {
				st = "Unknown"
			}
			out = append(out, Neighbor{
				Peer:     addr,
				ASN:      fmt.Sprintf("AS%d", peer.RemoteAS),
				Protocol: "BGP",
				State:    st,
				Prefixes: peer.PfxRcd,
				Uptime:   peer.PeerUptime,
			})
		}
	}
	slices.SortFunc(out, func(a, b Neighbor) int {
		return strings.Compare(a.Peer, b.Peer)
	})
	return out
}

func ParseBFDPeersJSON(raw []byte) []Neighbor {
	var peers []struct {
		Peer      string `json:"peer"`
		Interface string `json:"interface"`
		Status    string `json:"status"`
		Uptime    int64  `json:"uptime"`
	}
	if err := json.Unmarshal(raw, &peers); err != nil {
		return nil
	}
	var out []Neighbor
	for _, p := range peers {
		if p.Peer == "" {
			continue
		}
		st := strings.ToUpper(p.Status[:min(1, len(p.Status))]) + strings.ToLower(p.Status[min(1, len(p.Status)):])
		out = append(out, Neighbor{
			Peer:      p.Peer,
			Protocol:  "BFD",
			State:     st,
			Interface: p.Interface,
		})
	}
	return out
}
