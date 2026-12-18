package system

import (
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// On the LS1046A board fan-pid switches the EMC2305 to a tachometer range for
// which the kernel's fanN_input reads twice the true speed, and publishes the
// corrected speed and which fans are present.
func TestFansPreferPublishedSpeed(t *testing.T) {
	const export = "export_version=1\nexport_updated=461.05\npresent:0x30=1\npresent:0x40=0\ntach_source=raw-m1\nrpm:0x30=605\nrpm:0x40=0\n"
	for _, tc := range []struct{ name, uptime, floors, want string }{
		{"published", "463.10 1", export, "fan1=605"},
		{"not published", "463.10 1", "", "fan1=1214 fan2=0"},
		// The controller keeps its range when the daemon stops, so the kernel value stays wrong.
		{"stale, doubled kernel value", "900.00 1", export, ""},
		{"stale, plain kernel value", "900.00 1", strings.Replace(export, "raw-m1", "sysfs-m2", 1), "fan1=1214 fan2=0"},
		{"no sample yet", "463.10 1", strings.Replace(export, "rpm:0x30=605\n", "", 1), ""},
		{"unknown format", "463.10 1", strings.Replace(export, "export_version=1", "export_version=2", 1), "fan1=1214 fan2=0"},
	} {
		root := fstest.MapFS{
			"proc/uptime":                       {Data: []byte(tc.uptime + "\n")},
			"sys/class/hwmon/hwmon4/name":       {Data: []byte("emc2305\n")},
			"sys/class/hwmon/hwmon4/fan1_input": {Data: []byte("1214\n")},
			"sys/class/hwmon/hwmon4/fan2_input": {Data: []byte("0\n")},
		}
		if tc.floors != "" {
			root["run/fan-pid/floors"] = &fstest.MapFile{Data: []byte(tc.floors)}
		}
		var got []string
		for _, f := range CollectSlow(root).Fans {
			_, name, _ := strings.Cut(f.Name, " · ")
			got = append(got, name+"="+strconv.Itoa(f.RPM))
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, s, tc.want)
		}
	}
}

func TestFansRejectOutOfRangeRPM(t *testing.T) {
	root := fstest.MapFS{
		"sys/class/hwmon/hwmon4/name":       {Data: []byte("nct6775\n")},
		"sys/class/hwmon/hwmon4/fan1_input": {Data: []byte("9223372036854775807\n")},
		"sys/class/hwmon/hwmon4/fan2_input": {Data: []byte("1500\n")},
	}
	fans := CollectSlow(root).Fans
	if len(fans) != 1 || fans[0].RPM != 1500 {
		t.Fatalf("got fans %+v, want only valid fan2 at 1500 RPM", fans)
	}
}
