package probe

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

type NftRule struct {
	Family  string `json:"family"`
	Table   string `json:"table"`
	Chain   string `json:"chain"`
	Handle  int64  `json:"handle"`
	Comment string `json:"comment"`
	Verdict string `json:"verdict"`
	Match   string `json:"match"`
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

type NftFlowtable struct {
	Family  string   `json:"family"`
	Table   string   `json:"table"`
	Name    string   `json:"name"`
	Devices []string `json:"devices"`
	Offload bool     `json:"offload"`
}

type NftSnapshot struct {
	Rules      []NftRule      `json:"rules"`
	Flowtables []NftFlowtable `json:"flowtables"`
}

type ConntrackFlow struct {
	Family   string `json:"family"` // "ipv4" or "ipv6"
	Protocol string `json:"protocol"`
	State    string `json:"state"`
	Src      string `json:"src"`
	Dst      string `json:"dst"`
	ReplySrc string `json:"reply_src,omitempty"`
	ReplyDst string `json:"reply_dst,omitempty"`
	NAT      string `json:"nat,omitempty"`
	Path     string `json:"path"` // "Hardware", "Flowtable", "Software"
	Timeout  int    `json:"timeout"`
	Packets  uint64 `json:"packets,omitempty"`
	Bytes    uint64 `json:"bytes,omitempty"`
}

type ConntrackSnapshot struct {
	Total           int             `json:"total"`
	Offloaded       int             `json:"offloaded"`
	HardwareOffload int             `json:"hardware_offload"`
	Software        int             `json:"software"`
	NATCount        int             `json:"nat_count"`
	Flows           []ConntrackFlow `json:"flows"`
}

type Qdisc struct {
	Dev        string `json:"dev"`
	Kind       string `json:"kind"`
	Handle     string `json:"handle"`
	Parent     string `json:"parent"`
	Root       bool   `json:"root"`
	Packets    uint64 `json:"packets"`
	Bytes      uint64 `json:"bytes"`
	Drops      uint64 `json:"drops"`
	Overlimits uint64 `json:"overlimits"`
	Backlog    uint64 `json:"backlog"`
	Qlen       uint64 `json:"qlen"`
	ECN        bool   `json:"ecn"`
}

// WGInterface intentionally omits PrivateKey (dropped at probe boundary).
type WGInterface struct {
	Name       string `json:"name"`
	PublicKey  string `json:"public_key"`
	ListenPort int    `json:"listen_port"`
	Peers      int    `json:"peers"`
}

// WGPeer intentionally omits PresharedKey (dropped at probe boundary).
type WGPeer struct {
	Interface         string `json:"interface"`
	PublicKey         string `json:"public_key"`
	Endpoint          string `json:"endpoint"`
	AllowedIPs        string `json:"allowed_ips"`
	LatestHandshake   int64  `json:"latest_handshake"`
	HandshakeAgeSec   int64  `json:"handshake_age_sec"`
	RxBytes           uint64 `json:"rx_bytes"`
	TxBytes           uint64 `json:"tx_bytes"`
	PersistentKeepalv string `json:"persistent_keepalive"`
}

type WGSnapshot struct {
	Interfaces []WGInterface `json:"interfaces"`
	Peers      []WGPeer      `json:"peers"`
}

type ModuleInfo struct {
	Interface   string  `json:"interface"`
	Identifier  string  `json:"identifier,omitempty"`
	Connector   string  `json:"connector,omitempty"`
	Transceiver string  `json:"transceiver,omitempty"`
	Vendor      string  `json:"vendor,omitempty"`
	PartNumber  string  `json:"part_number,omitempty"`
	Serial      string  `json:"serial,omitempty"`
	Length      string  `json:"length,omitempty"`
	HasDOM      bool    `json:"has_dom"`
	TempC       float64 `json:"temp_c,omitempty"`
	VoltageV    float64 `json:"voltage_v,omitempty"`
	BiasMA      float64 `json:"bias_ma,omitempty"`
	TxPowerDBm  float64 `json:"tx_power_dbm,omitempty"`
	RxPowerDBm  float64 `json:"rx_power_dbm,omitempty"`
}

// ParseNftJSON decodes `nft -j list ruleset` into rules with counters and flowtables.
func ParseNftJSON(raw []byte) NftSnapshot {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return NftSnapshot{}
	}
	var snap NftSnapshot
	for _, item := range doc.Nftables {
		if ftRaw, ok := item["flowtable"]; ok {
			var ft struct {
				Family string   `json:"family"`
				Table  string   `json:"table"`
				Name   string   `json:"name"`
				Dev    any      `json:"dev"`
				Flags  []string `json:"flags"`
			}
			if err := json.Unmarshal(ftRaw, &ft); err == nil {
				nftFT := NftFlowtable{
					Family: ft.Family,
					Table:  ft.Table,
					Name:   ft.Name,
				}
				switch d := ft.Dev.(type) {
				case string:
					nftFT.Devices = []string{d}
				case []any:
					for _, e := range d {
						if s, ok := e.(string); ok {
							nftFT.Devices = append(nftFT.Devices, s)
						}
					}
				}
				for _, fl := range ft.Flags {
					if fl == "offload" {
						nftFT.Offload = true
					}
				}
				snap.Flowtables = append(snap.Flowtables, nftFT)
			}
		}
		if ruleRaw, ok := item["rule"]; ok {
			var r struct {
				Family  string                   `json:"family"`
				Table   string                   `json:"table"`
				Chain   string                   `json:"chain"`
				Handle  int64                    `json:"handle"`
				Comment string                   `json:"comment"`
				Expr    []map[string]any         `json:"expr"`
			}
			if err := json.Unmarshal(ruleRaw, &r); err != nil {
				continue
			}
			out := NftRule{
				Family:  r.Family,
				Table:   r.Table,
				Chain:   r.Chain,
				Handle:  r.Handle,
				Comment: r.Comment,
			}
			var matches []string
			for _, expr := range r.Expr {
				if cnt, ok := expr["counter"].(map[string]any); ok {
					if pkts, ok := cnt["packets"].(float64); ok {
						out.Packets = uint64(pkts)
					}
					if b, ok := cnt["bytes"].(float64); ok {
						out.Bytes = uint64(b)
					}
				}
				if _, ok := expr["accept"]; ok {
					out.Verdict = "accept"
				} else if _, ok := expr["drop"]; ok {
					out.Verdict = "drop"
				} else if _, ok := expr["reject"]; ok {
					out.Verdict = "reject"
				} else if _, ok := expr["return"]; ok {
					out.Verdict = "return"
				} else if j, ok := expr["jump"].(map[string]any); ok {
					if tgt, ok := j["target"].(string); ok {
						out.Verdict = "jump " + tgt
					}
				} else if fl, ok := expr["flow"].(map[string]any); ok {
					out.Verdict = "offload"
					if name, ok := fl["flowtable"].(string); ok {
						matches = append(matches, "flowtable "+name)
					}
				} else if m, ok := expr["match"].(map[string]any); ok {
					if summary := summarizeNftMatch(m); summary != "" {
						matches = append(matches, summary)
					}
				}
			}
			if out.Verdict == "" {
				out.Verdict = "continue"
			}
			if len(matches) == 0 {
				out.Match = "any"
			} else {
				out.Match = strings.Join(matches, " · ")
			}
			snap.Rules = append(snap.Rules, out)
		}
	}
	return snap
}

func summarizeNftMatch(m map[string]any) string {
	left, ok := m["left"].(map[string]any)
	if !ok {
		return ""
	}
	var lhs string
	for k, v := range left {
		switch inner := v.(type) {
		case map[string]any:
			if key, ok := inner["key"].(string); ok {
				lhs = k + "." + key
			} else if field, ok := inner["field"].(string); ok {
				lhs = k + "." + field
			} else {
				lhs = k
			}
		default:
			lhs = k
		}
		break
	}
	if lhs == "" {
		return ""
	}
	return fmt.Sprintf("%s %v", lhs, m["right"])
}

// ParseConntrack parses Linux /proc/net/nf_conntrack up to maxFlows returned rows
// while accurately counting all total/offloaded/NAT flows.
func ParseConntrack(r io.Reader, maxFlows int) ConntrackSnapshot {
	if maxFlows <= 0 {
		maxFlows = 200
	}
	var snap ConntrackSnapshot
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		snap.Total++
		family := fields[0]
		proto := strings.ToUpper(fields[2])
		timeout, _ := strconv.Atoi(fields[4])

		var state string
		var origSrc, origDst, origSport, origDport string
		var repSrc, repDst, repSport, repDport string
		var seenOrig bool
		var pkts, bytes uint64
		path := "Software"

		for _, f := range fields[5:] {
			switch {
			case f == "[HW_OFFLOAD]":
				path = "Hardware"
			case f == "[OFFLOAD]" && path != "Hardware":
				path = "Flowtable"
			case f == "[UNREPLIED]" || f == "[ASSURED]":
				if state == "" {
					state = strings.Trim(f, "[]")
				}
			case strings.HasPrefix(f, "src="):
				v := strings.TrimPrefix(f, "src=")
				if !seenOrig {
					origSrc = v
				} else if repSrc == "" {
					repSrc = v
				}
			case strings.HasPrefix(f, "dst="):
				v := strings.TrimPrefix(f, "dst=")
				if !seenOrig {
					origDst = v
					seenOrig = true
				} else if repDst == "" {
					repDst = v
				}
			case strings.HasPrefix(f, "sport="):
				v := strings.TrimPrefix(f, "sport=")
				if origSport == "" {
					origSport = v
				} else if repSport == "" {
					repSport = v
				}
			case strings.HasPrefix(f, "dport="):
				v := strings.TrimPrefix(f, "dport=")
				if origDport == "" {
					origDport = v
				} else if repDport == "" {
					repDport = v
				}
			case strings.HasPrefix(f, "packets="):
				if v, err := strconv.ParseUint(strings.TrimPrefix(f, "packets="), 10, 64); err == nil {
					pkts += v
				}
			case strings.HasPrefix(f, "bytes="):
				if v, err := strconv.ParseUint(strings.TrimPrefix(f, "bytes="), 10, 64); err == nil {
					bytes += v
				}
			case !strings.Contains(f, "=") && !strings.HasPrefix(f, "[") && state == "":
				state = f
			}
		}

		switch path {
		case "Hardware":
			snap.HardwareOffload++
			snap.Offloaded++
		case "Flowtable":
			snap.Offloaded++
		default:
			snap.Software++
		}

		nat := ""
		if origSrc != "" && repDst != "" && origSrc != repDst {
			nat = "SNAT → " + repDst
			snap.NATCount++
		} else if origDst != "" && repSrc != "" && origDst != repSrc {
			nat = "DNAT → " + repSrc
			snap.NATCount++
		}

		if len(snap.Flows) < maxFlows {
			if state == "" {
				state = "ACTIVE"
			}
			snap.Flows = append(snap.Flows, ConntrackFlow{
				Family:   family,
				Protocol: proto,
				State:    state,
				Src:      joinHostPort(origSrc, origSport),
				Dst:      joinHostPort(origDst, origDport),
				ReplySrc: joinHostPort(repSrc, repSport),
				ReplyDst: joinHostPort(repDst, repDport),
				NAT:      nat,
				Path:     path,
				Timeout:  timeout,
				Packets:  pkts,
				Bytes:    bytes,
			})
		}
	}
	return snap
}

func joinHostPort(host, port string) string {
	if port == "" {
		return host
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

// ParseTCQdiscJSON decodes `tc -s -j qdisc show`.
func ParseTCQdiscJSON(raw []byte) []Qdisc {
	var rows []struct {
		Kind       string         `json:"kind"`
		Handle     string         `json:"handle"`
		Dev        string         `json:"dev"`
		Parent     string         `json:"parent"`
		Root       bool           `json:"root"`
		Bytes      uint64         `json:"bytes"`
		Packets    uint64         `json:"packets"`
		Drops      uint64         `json:"drops"`
		Overlimits uint64         `json:"overlimits"`
		Backlog    uint64         `json:"backlog"`
		Qlen       uint64         `json:"qlen"`
		Options    map[string]any `json:"options"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil
	}
	out := make([]Qdisc, 0, len(rows))
	for _, r := range rows {
		if r.Dev == "" || r.Dev == "lo" {
			continue
		}
		ecn, _ := r.Options["ecn"].(bool)
		out = append(out, Qdisc{
			Dev:        r.Dev,
			Kind:       r.Kind,
			Handle:     r.Handle,
			Parent:     r.Parent,
			Root:       r.Root,
			Packets:    r.Packets,
			Bytes:      r.Bytes,
			Drops:      r.Drops,
			Overlimits: r.Overlimits,
			Backlog:    r.Backlog,
			Qlen:       r.Qlen,
			ECN:        ecn,
		})
	}
	return out
}

// ParseWGDump parses `wg show all dump` while strictly discarding private keys
// (column 1 on interface lines) and preshared keys (column 2 on peer lines).
func ParseWGDump(text string, now time.Time) WGSnapshot {
	var snap WGSnapshot
	ifaceIdx := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		fields := strings.Split(sc.Text(), "\t")
		switch len(fields) {
		case 5:
			// iface \t PRIVATE_KEY(DROP!) \t public_key \t listen_port \t fwmark
			port, _ := strconv.Atoi(fields[3])
			ifaceIdx[fields[0]] = len(snap.Interfaces)
			snap.Interfaces = append(snap.Interfaces, WGInterface{
				Name:       fields[0],
				PublicKey:  fields[2],
				ListenPort: port,
			})
		case 9:
			// iface \t public_key \t PSK(DROP!) \t endpoint \t allowed_ips \t latest_handshake \t rx_bytes \t tx_bytes \t keepalive
			hs, _ := strconv.ParseInt(fields[5], 10, 64)
			rx, _ := strconv.ParseUint(fields[6], 10, 64)
			tx, _ := strconv.ParseUint(fields[7], 10, 64)
			var age int64 = -1
			if hs > 0 {
				age = now.Unix() - hs
				if age < 0 {
					age = 0
				}
			}
			ep := fields[3]
			if ep == "(none)" {
				ep = "—"
			}
			ka := fields[8]
			if ka == "off" {
				ka = "off"
			} else {
				ka += " s"
			}
			snap.Peers = append(snap.Peers, WGPeer{
				Interface:         fields[0],
				PublicKey:         fields[1],
				Endpoint:          ep,
				AllowedIPs:        fields[4],
				LatestHandshake:   hs,
				HandshakeAgeSec:   age,
				RxBytes:           rx,
				TxBytes:           tx,
				PersistentKeepalv: ka,
			})
			if idx, ok := ifaceIdx[fields[0]]; ok {
				snap.Interfaces[idx].Peers++
			}
		}
	}
	return snap
}

// ParseEthtoolModule parses `ethtool -m <iface>` output into transceiver identity and DOM optics.
func ParseEthtoolModule(iface, text string) ModuleInfo {
	info := ModuleInfo{Interface: iface}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "Identifier":
			info.Identifier = val
		case "Connector":
			info.Connector = val
		case "Transceiver type":
			info.Transceiver = val
		case "Vendor name":
			info.Vendor = val
		case "Vendor PN":
			info.PartNumber = val
		case "Vendor SN":
			info.Serial = val
		case "Length (Copper)", "Length (SMF,km)", "Length (OM3)", "Length (50um)":
			if val != "0m" && val != "0km" && info.Length == "" {
				info.Length = val
			}
		case "Module temperature":
			if f, ok := parseLeadingFloat(val); ok {
				info.TempC = f
				info.HasDOM = true
			}
		case "Module voltage":
			if f, ok := parseLeadingFloat(val); ok {
				info.VoltageV = f
				info.HasDOM = true
			}
		case "Laser bias current":
			if f, ok := parseLeadingFloat(val); ok {
				info.BiasMA = f
				info.HasDOM = true
			}
		case "Laser output power":
			if f, ok := parseDBm(val); ok {
				info.TxPowerDBm = f
				info.HasDOM = true
			}
		case "Receiver signal average optical power":
			if f, ok := parseDBm(val); ok {
				info.RxPowerDBm = f
				info.HasDOM = true
			}
		}
	}
	return info
}

func parseLeadingFloat(s string) (float64, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0, false
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	return f, err == nil
}

func parseDBm(s string) (float64, bool) {
	// Format: "0.5741 mW / -2.41 dBm"
	if _, after, ok := strings.Cut(s, "/"); ok {
		return parseLeadingFloat(after)
	}
	return parseLeadingFloat(s)
}
