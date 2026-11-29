package clients

import (
	"bufio"
	"encoding/csv"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// NameMap resolves client IP and MAC addresses to hostnames discovered from
// Kea DHCP leases, ISC dhcpd leases, /etc/hosts, and VyOS static DHCP mappings.
type NameMap struct {
	ByIP        map[string]string
	ByMAC       map[string]string
	SourceByIP  map[string]string
	SourceByMAC map[string]string
}

// Resolve gathers client hostnames from read-only files under root and the
// parsed VyOS config tree (when available). Missing files are silently skipped.
func Resolve(root fs.FS, cfgRoot *vyosconfig.Node) NameMap {
	nm := NameMap{
		ByIP:        make(map[string]string),
		ByMAC:       make(map[string]string),
		SourceByIP:  make(map[string]string),
		SourceByMAC: make(map[string]string),
	}
	if root != nil {
		// Lowest priority first so dynamic DHCP leases / static mappings refine /etc/hosts.
		if f, err := root.Open("etc/hosts"); err == nil {
			parseEtcHosts(f, &nm)
			_ = f.Close()
		}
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
			parseLeaseFile(f, path, time.Now().Unix(), &nm)
			_ = f.Close()
		}
	}
	if cfgRoot != nil {
		extractConfigMappings(cfgRoot, &nm)
	}
	return nm
}

// Lookup returns the best known hostname and provenance label for an IP/MAC pair.
func (n NameMap) Lookup(ip, mac string) (hostname, source string) {
	if ip != "" {
		if h, ok := n.ByIP[ip]; ok && h != "" {
			return h, n.SourceByIP[ip]
		}
	}
	if norm := normalizeMAC(mac); norm != "" {
		if h, ok := n.ByMAC[norm]; ok && h != "" {
			return h, n.SourceByMAC[norm]
		}
	}
	return "", ""
}

func (n *NameMap) set(ip, mac, hostname, source string) {
	hostname = strings.TrimSpace(strings.Trim(hostname, `".`))
	if hostname == "" || hostname == "localhost" || strings.HasPrefix(hostname, "ip6-") {
		return
	}
	if ip != "" {
		n.ByIP[ip] = hostname
		n.SourceByIP[ip] = source
	}
	if norm := normalizeMAC(mac); norm != "" {
		n.ByMAC[norm] = hostname
		n.SourceByMAC[norm] = source
	}
}

func normalizeMAC(mac string) string {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if mac == "" || mac == "—" || mac == "00:00:00:00:00:00" {
		return ""
	}
	return mac
}

func parseEtcHosts(r io.Reader, nm *NameMap) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ip := fields[0]
		if ip == "127.0.0.1" || ip == "::1" || strings.HasPrefix(ip, "ff") {
			continue
		}
		nm.set(ip, "", fields[1], "/etc/hosts")
	}
}

func parseLeaseFile(r io.Reader, path string, nowUnix int64, nm *NameMap) {
	br := bufio.NewReader(r)
	peek, _ := br.Peek(64)
	first := strings.TrimSpace(string(peek))
	if strings.HasPrefix(first, "address,hwaddr,") || strings.HasSuffix(path, ".csv") {
		parseKeaCSV(br, nowUnix, nm)
		return
	}
	parseISCDhcpdLeases(br, nm)
}

// parseKeaCSV parses Kea DHCPv4 CSV memfile leases:
// address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state,...
func parseKeaCSV(r io.Reader, nowUnix int64, nm *NameMap) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return
	}
	idxAddr, idxHW, idxExp, idxHost, idxState := -1, -1, -1, -1, -1
	for i, col := range header {
		switch strings.TrimSpace(col) {
		case "address":
			idxAddr = i
		case "hwaddr":
			idxHW = i
		case "expire":
			idxExp = i
		case "hostname":
			idxHost = i
		case "state":
			idxState = i
		}
	}
	if idxAddr < 0 || idxHost < 0 {
		return
	}
	for {
		rec, err := cr.Read()
		if err != nil {
			break
		}
		if idxAddr >= len(rec) || idxHost >= len(rec) {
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
		var mac string
		if idxHW >= 0 && idxHW < len(rec) {
			mac = rec[idxHW]
		}
		nm.set(rec[idxAddr], mac, rec[idxHost], "Kea DHCP")
	}
}

func parseISCDhcpdLeases(r io.Reader, nm *NameMap) {
	sc := bufio.NewScanner(r)
	var curIP, curMAC, curHost string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "lease ") && strings.HasSuffix(line, "{"):
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				curIP, curMAC, curHost = fields[1], "", ""
			}
		case curIP != "" && strings.HasPrefix(line, "hardware ethernet "):
			curMAC = strings.TrimSuffix(strings.TrimPrefix(line, "hardware ethernet "), ";")
		case curIP != "" && strings.HasPrefix(line, "client-hostname "):
			curHost = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(line, "client-hostname "), ";"), `" `)
		case curIP != "" && line == "}":
			if curHost != "" {
				nm.set(curIP, curMAC, curHost, "DHCP lease")
			}
			curIP, curMAC, curHost = "", "", ""
		}
	}
}

func extractConfigMappings(root *vyosconfig.Node, nm *NameMap) {
	var walk func(n *vyosconfig.Node)
	walk = func(n *vyosconfig.Node) {
		if n == nil {
			return
		}
		if strings.HasPrefix(n.Name, "static-mapping ") {
			host := strings.TrimPrefix(n.Name, "static-mapping ")
			var ip, mac string
			for _, ch := range n.Children {
				switch ch.Name {
				case "ip-address":
					ip = ch.Value
				case "mac-address", "mac":
					mac = ch.Value
				}
			}
			if ip != "" || mac != "" {
				nm.set(ip, mac, host, "Static DHCP")
			}
			return
		}
		if strings.HasPrefix(n.Name, "host-name ") {
			host := strings.TrimPrefix(n.Name, "host-name ")
			for _, ch := range n.Children {
				if ch.Name == "inet" && ch.Value != "" {
					nm.set(ch.Value, "", host, "Static host")
				}
			}
			return
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
}
