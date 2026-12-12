package services

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	vyexec "github.com/mihakralj/vyview/internal/exec"
)

type ChronyStatus struct {
	Reference string
	Stratum   int
	OffsetMs  float64
	SkewPPM   float64
	Leap      string
}

type UnitStatus struct {
	Unit        string
	DisplayName string
	Active      string // "active", "inactive", "failed"
	SubState    string // "running", "dead", "exited"
	Description string
	Related     string
}

type Snapshot struct {
	Chrony *ChronyStatus
	Units  []UnitStatus
}

// Collect gathers live chrony NTP tracking and core router systemd service health.
func Collect(ctx context.Context) Snapshot {
	var snap Snapshot
	if raw, err := vyexec.RunChronyTracking(ctx); err == nil {
		snap.Chrony = ParseChronyTrackingCSV(string(raw))
	}
	if raw, err := vyexec.RunSystemctlServices(ctx); err == nil {
		snap.Units = ParseSystemctlServices(raw)
	}
	return snap
}

// ParseChronyTrackingCSV parses `chronyc -c tracking` CSV output:
// ref_id,ref_ip,stratum,ref_time,sys_time_offset_s,last_offset_s,rms_offset_s,freq_ppm,resid_freq,skew_ppm,root_delay,root_disp,update_int,leap
func ParseChronyTrackingCSV(line string) *ChronyStatus {
	fields := strings.Split(strings.TrimSpace(line), ",")
	if len(fields) < 14 {
		return nil
	}
	stratum, err := strconv.Atoi(strings.TrimSpace(fields[2]))
	if err != nil {
		return nil
	}
	offsetSec, _ := strconv.ParseFloat(strings.TrimSpace(fields[4]), 64)
	skew, _ := strconv.ParseFloat(strings.TrimSpace(fields[9]), 64)
	ref := strings.TrimSpace(fields[1])
	if ref == "" {
		ref = strings.TrimSpace(fields[0])
	}
	return &ChronyStatus{
		Reference: ref,
		Stratum:   stratum,
		OffsetMs:  offsetSec * 1000.0,
		SkewPPM:   skew,
		Leap:      strings.TrimSpace(fields[13]),
	}
}

func (c ChronyStatus) FormatOffset() string {
	abs := math.Abs(c.OffsetMs)
	if abs < 0.01 {
		return fmt.Sprintf("%.3f ms", c.OffsetMs)
	}
	return fmt.Sprintf("%.2f ms", c.OffsetMs)
}

var trackedUnits = []struct {
	prefix  string
	name    string
	related string
}{
	{"frr.service", "FRR routing suite", "/routing"},
	{"chrony.service", "Chrony NTP", "/system"},
	{"kea-dhcp4-server.service", "Kea DHCPv4", "/clients"},
	{"kea-dhcp6-server.service", "Kea DHCPv6", "/clients"},
	{"pdns-recursor.service", "PowerDNS Recursor", "/services"},
	{"lldpd.service", "LLDP daemon", "/topology"},
	{"strongswan", "IPsec (strongSwan)", "/interfaces"},
	{"keepalived.service", "VRRP (keepalived)", "/health"},
	{"suricata.service", "Suricata IDS/IPS", "/firewall"},
	{"podman", "Podman containers", "/system"},
	{"ssh@", "SSH management", "/config"},
	{"snmpd.service", "SNMP agent", "/config"},
	{"vyview.service", "vyview dashboard", "/system"},
}

func ParseSystemctlServices(raw []byte) []UnitStatus {
	var out []UnitStatus
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		unit, active, sub := fields[0], fields[2], fields[3]
		matchUnit := unit
		if strings.HasPrefix(unit, "isc-kea-") {
			matchUnit = strings.TrimPrefix(unit, "isc-")
			if base, _, instance := strings.Cut(matchUnit, "@"); instance && strings.HasSuffix(matchUnit, ".service") {
				matchUnit = base + ".service"
			}
		}
		desc := ""
		if len(fields) > 4 {
			desc = strings.Join(fields[4:], " ")
		}
		for _, t := range trackedUnits {
			if strings.HasPrefix(matchUnit, t.prefix) {
				out = append(out, UnitStatus{
					Unit:        unit,
					DisplayName: t.name,
					Active:      active,
					SubState:    sub,
					Description: desc,
					Related:     t.related,
				})
				break
			}
		}
	}
	return out
}
