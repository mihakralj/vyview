package system

import (
	"math"
	"testing"
	"testing/fstest"
)

func TestCollect(t *testing.T) {
	root := fstest.MapFS{
		"proc/sys/kernel/hostname":                     {Data: []byte("vyos-mono\n")},
		"proc/sys/kernel/osrelease":                    {Data: []byte("6.18.2-vyos\n")},
		"opt/vyatta/etc/version":                       {Data: []byte("Version:      VyOS 1.5-rolling-20261120\n")},
		"sys/firmware/devicetree/base/model":           {Data: []byte("Mono Gateway LS1046A\x00")},
		"proc/uptime":                                  {Data: []byte("90061.50 100.00\n")},
		"proc/loadavg":                                 {Data: []byte("0.10 0.20 0.30 1/100 42\n")},
		"proc/meminfo":                                 {Data: []byte("MemTotal: 1000 kB\nMemAvailable: 250 kB\n")},
		"proc/stat":                                    {Data: []byte("cpu  100 0 50 850 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0\ncpu1 50 0 25 425 0 0 0 0\n")},
		"sys/class/hwmon/hwmon0/name":                  {Data: []byte("0x0000000001afd000:00\n")},
		"sys/class/hwmon/hwmon0/temp1_input":           {Data: []byte("42465\n")},
		"sys/class/hwmon/hwmon1/name":                  {Data: []byte("cluster_thermal\n")},
		"sys/class/hwmon/hwmon1/temp1_input":           {Data: []byte("51000\n")},
		"sys/class/hwmon/hwmon2/name":                  {Data: []byte("tmp431\n")},
		"sys/class/hwmon/hwmon2/temp1_input":           {Data: []byte("33125\n")},
		"sys/class/hwmon/hwmon2/temp2_input":           {Data: []byte("51500\n")},
		"sys/class/hwmon/hwmon2/temp2_crit":            {Data: []byte("85000\n")},
		"sys/class/hwmon/hwmon3/name":                  {Data: []byte("tmp431\n")},
		"sys/class/hwmon/hwmon3/temp1_input":           {Data: []byte("39250\n")},
		"sys/class/hwmon/hwmon3/temp2_input":           {Data: []byte("0\n")}, // disconnected diode must be skipped
		"sys/class/hwmon/hwmon4/name":                  {Data: []byte("emc2305\n")},
		"sys/class/hwmon/hwmon4/fan1_input":            {Data: []byte("1102\n")},
		"sys/class/hwmon/hwmon5/name":                  {Data: []byte("ina234\n")},
		"sys/class/hwmon/hwmon5/of_node/label":         {Data: []byte("USB Power Delivery\x00")},
		"sys/class/hwmon/hwmon5/power1_input":          {Data: []byte("10800000\n")},
		"sys/class/hwmon/hwmon5/in1_input":             {Data: []byte("1250\n")},
		"sys/class/hwmon/hwmon5/curr1_input":           {Data: []byte("33\n")},
		"sys/block/mmcblk0/device/name":                {Data: []byte("BGND3R\n")},
		"sys/block/mmcblk0/device/life_time":           {Data: []byte("0x02 0x03\n")},
		"sys/block/mmcblk0/device/pre_eol_info":        {Data: []byte("0x01\n")},
		"proc/sys/net/netfilter/nf_conntrack_count":    {Data: []byte("12400\n")},
		"proc/sys/net/netfilter/nf_conntrack_max":      {Data: []byte("262144\n")},
	}
	snapshot := Collect(root)
	if snapshot.Hostname != "vyos-mono" {
		t.Fatalf("unexpected hostname: %q", snapshot.Hostname)
	}
	if snapshot.OSPrettyName != "VyOS 1.5-rolling-20261120" {
		t.Fatalf("unexpected OS: %q", snapshot.OSPrettyName)
	}
	if snapshot.Kernel != "6.18.2-vyos" || snapshot.CPUModel != "Mono Gateway LS1046A" {
		t.Fatalf("unexpected kernel/model: %q / %q", snapshot.Kernel, snapshot.CPUModel)
	}
	if snapshot.UptimeSeconds == nil || *snapshot.UptimeSeconds != 90061.5 || FormatUptime(*snapshot.UptimeSeconds) != "1d 1h 1m" {
		t.Fatalf("unexpected uptime: %v", snapshot.UptimeSeconds)
	}
	if snapshot.Load == nil || *snapshot.Load != [3]float64{0.1, 0.2, 0.3} {
		t.Fatalf("unexpected load: %v", snapshot.Load)
	}
	if snapshot.Memory == nil || snapshot.Memory.TotalBytes != 1024000 || snapshot.Memory.AvailableBytes != 256000 {
		t.Fatalf("unexpected memory: %+v", snapshot.Memory)
	}
	if len(snapshot.CPUs) != 3 || snapshot.CPUs[0].Name != "cpu" || snapshot.CPUs[1].Name != "cpu0" {
		t.Fatalf("unexpected CPUs: %+v", snapshot.CPUs)
	}
	// Expect 5 valid thermals (PHY 0, CPU Cluster, tmp431 #1 local, tmp431 #1 remote, tmp431 #2 local); 0 mC remote diode skipped.
	if len(snapshot.Thermals) != 5 {
		t.Fatalf("expected 5 thermals (skipping 0C disconnected diode), got %d: %+v", len(snapshot.Thermals), snapshot.Thermals)
	}
	names := map[string]float64{}
	for _, th := range snapshot.Thermals {
		names[th.Name] = th.TempC
	}
	if math.Abs(names["Ethernet PHY 0"]-42.465) > 0.01 || names["CPU Cluster"] != 51.0 || names["tmp431 #1 · remote"] != 51.5 {
		t.Fatalf("unexpected thermal names/values: %+v", names)
	}
	if len(snapshot.Fans) != 1 || snapshot.Fans[0].RPM != 1102 || snapshot.Fans[0].Name != "Fan controller · fan1" {
		t.Fatalf("unexpected fans: %+v", snapshot.Fans)
	}
	if len(snapshot.PowerRails) != 1 || snapshot.PowerRails[0].Name != "USB Power Delivery" || math.Abs(snapshot.PowerRails[0].Watts-10.8) > 0.01 {
		t.Fatalf("unexpected power rails: %+v", snapshot.PowerRails)
	}
	if len(snapshot.Storage) != 1 || snapshot.Storage[0].TypeBPct != "20–30%" || snapshot.Storage[0].MaxPct != 30 || snapshot.Storage[0].PreEOL != "Normal" {
		t.Fatalf("unexpected storage wear: %+v", snapshot.Storage)
	}
	if snapshot.Conntrack == nil || snapshot.Conntrack.Count != 12400 || snapshot.Conntrack.Max != 262144 {
		t.Fatalf("unexpected conntrack: %+v", snapshot.Conntrack)
	}
}

func TestCPUUsagePercent(t *testing.T) {
	prev := CPUStat{Name: "cpu", User: 100, System: 50, Idle: 850}
	curr := CPUStat{Name: "cpu", User: 120, System: 60, Idle: 920}
	pct, ok := CPUUsagePercent(prev, curr)
	if !ok || math.Abs(pct-30.0) > 0.001 {
		t.Fatalf("expected 30%%, got %.3f (ok=%v)", pct, ok)
	}
	if _, ok := CPUUsagePercent(curr, prev); ok {
		t.Fatal("expected false on non-increasing counters")
	}
}

func TestCollectUnavailableOrMalformed(t *testing.T) {
	root := fstest.MapFS{
		"proc/uptime":  {Data: []byte("-1 0\n")},
		"proc/loadavg": {Data: []byte("0.1 invalid 0.3\n")},
		"proc/meminfo": {Data: []byte("MemTotal: 100 kB\nMemAvailable: 101 kB\n")},
	}
	snapshot := Collect(root)
	if snapshot.UptimeSeconds != nil || snapshot.Load != nil || snapshot.Memory != nil {
		t.Fatalf("malformed data must be unavailable: %+v", snapshot)
	}
	if snapshot := Collect(fstest.MapFS{}); snapshot.UptimeSeconds != nil || snapshot.Load != nil || snapshot.Memory != nil || len(snapshot.Thermals) != 0 {
		t.Fatalf("missing data must be unavailable: %+v", snapshot)
	}
}
