package services

import (
	"math"
	"testing"
)

func TestParseChronyAndSystemctl(t *testing.T) {
	c := ParseChronyTrackingCSV("D8EF2308,216.239.35.8,2,1795840783.085864685,-0.000031572,-0.000037608,0.000054826,29.307,-0.000,0.010,0.006861037,0.000725146,1031.4,Normal\n")
	if c == nil || c.Reference != "216.239.35.8" || c.Stratum != 2 || math.Abs(c.OffsetMs-(-0.031572)) > 0.001 || c.Leap != "Normal" {
		t.Fatalf("unexpected chrony tracking: %+v", c)
	}

	raw := []byte("chrony.service loaded active running chrony, an NTP client/server\nfrr.service loaded active running FRRouting\nrandom.service loaded active running Ignored service\nvyview.service loaded active running vyview dashboard\n")
	units := ParseSystemctlServices(raw)
	if len(units) != 3 || units[0].DisplayName != "Chrony NTP" || units[1].DisplayName != "FRR routing suite" || units[2].DisplayName != "vyview dashboard" {
		t.Fatalf("unexpected units: %+v", units)
	}
}

func TestKeaPackagedAndInstancedUnitNames(t *testing.T) {
	raw := []byte("isc-kea-dhcp4-server.service loaded active running DHCPv4\nisc-kea-dhcp6-server@blue.service loaded failed failed DHCPv6\n")
	units := ParseSystemctlServices(raw)
	if len(units) != 2 || units[0].DisplayName != "Kea DHCPv4" || units[1].DisplayName != "Kea DHCPv6" || units[1].Active != "failed" {
		t.Fatalf("unexpected DHCP service evidence: %+v", units)
	}
}
