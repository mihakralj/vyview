package system

import (
	"bufio"
	"fmt"
	"io/fs"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

type Snapshot struct {
	Hostname      string
	OSPrettyName  string
	Kernel        string
	CPUModel      string
	UptimeSeconds *float64
	Load          *[3]float64
	Memory        *Memory
	CPUs          []CPUStat
	Thermals      []ThermalSensor
	Fans          []FanSensor
	PowerRails    []PowerSensor
	Storage       []BlockWear
	Conntrack     *ConntrackCount
}

type Memory struct {
	TotalBytes     uint64
	AvailableBytes uint64
	// HasSwap is false when no swap is configured (SwapTotal 0 or absent).
	HasSwap                       bool
	SwapTotalBytes, SwapFreeBytes uint64
}

type CPUStat struct {
	Name    string // "cpu" (aggregate) or "cpu0", "cpu1", ...
	User    uint64
	Nice    uint64
	System  uint64
	Idle    uint64
	IOWait  uint64
	IRQ     uint64
	SoftIRQ uint64
	Steal   uint64
}

func (c CPUStat) Total() uint64 {
	return c.User + c.Nice + c.System + c.Idle + c.IOWait + c.IRQ + c.SoftIRQ + c.Steal
}

func (c CPUStat) Active() uint64 {
	return c.User + c.Nice + c.System + c.IRQ + c.SoftIRQ + c.Steal
}

// CPUUsagePercent returns the utilization percentage (0..100) between two samples.
func CPUUsagePercent(prev, curr CPUStat) (float64, bool) {
	pt, ct := prev.Total(), curr.Total()
	if ct <= pt {
		return 0, false
	}
	pa, ca := prev.Active(), curr.Active()
	if ca < pa {
		return 0, false
	}
	pct := 100.0 * float64(ca-pa) / float64(ct-pt)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

type ThermalSensor struct {
	Name  string
	TempC float64
	MaxC  *float64
	CritC *float64
}

// WarnC is the temperature at which the sensor reads as a warning: 10 °C
// below its critical point, or 80 °C when the sensor reports none.
func (t ThermalSensor) WarnC() float64 {
	if t.CritC != nil {
		return *t.CritC - 10
	}
	return 80
}

type FanSensor struct {
	Name string
	RPM  int
}

type PowerSensor struct {
	Name     string
	Watts    float64
	Volts    float64
	Amps     float64
	HasVolts bool
	HasAmps  bool
}

type BlockWear struct {
	Device      string // e.g. "mmcblk0"
	Model       string
	LifeTimeRaw string // e.g. "0x02 0x03"
	TypeAPct    string // e.g. "10–20%"
	TypeBPct    string // e.g. "20–30%"
	MaxPct      int    // upper bound percentage (10..110), 0 if unknown
	PreEOL      string // "Normal", "Warning", "Urgent", ""
}

type ConntrackCount struct {
	Count uint64
	Max   uint64
}

// SlowSnapshot holds static or slowly changing hardware fields (OS metadata,
// hwmon thermals/fans/power rails, and eMMC wear) so high-frequency samplers
// can refresh them on a slower cadence (e.g. every 5 s).
type SlowSnapshot struct {
	Hostname     string
	OSPrettyName string
	Kernel       string
	CPUModel     string
	Thermals     []ThermalSensor
	Fans         []FanSensor
	PowerRails   []PowerSensor
	Storage      []BlockWear
}

// CollectSlow reads hardware sensors, eMMC wear, and OS identity metadata.
func CollectSlow(root fs.FS) SlowSnapshot {
	var slow SlowSnapshot
	if data, err := fs.ReadFile(root, "proc/sys/kernel/hostname"); err == nil {
		slow.Hostname = strings.TrimSpace(string(data))
	} else if data, err := fs.ReadFile(root, "etc/hostname"); err == nil {
		slow.Hostname = strings.TrimSpace(string(data))
	}
	if data, err := fs.ReadFile(root, "proc/sys/kernel/osrelease"); err == nil {
		slow.Kernel = strings.TrimSpace(string(data))
	}
	slow.OSPrettyName = readOSName(root)
	slow.CPUModel = readCPUModel(root)
	slow.Thermals, slow.Fans, slow.PowerRails = readHwmonAndThermal(root)
	slow.Storage = readMMCWear(root)
	return slow
}

// CollectFast reads fast-changing /proc metrics and merges them with a cached SlowSnapshot.
func CollectFast(root fs.FS, slow SlowSnapshot) Snapshot {
	snapshot := Snapshot{
		Hostname:     slow.Hostname,
		OSPrettyName: slow.OSPrettyName,
		Kernel:       slow.Kernel,
		CPUModel:     slow.CPUModel,
		Thermals:     slow.Thermals,
		Fans:         slow.Fans,
		PowerRails:   slow.PowerRails,
		Storage:      slow.Storage,
	}
	if data, err := fs.ReadFile(root, "proc/uptime"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) > 0 {
			if value, err := strconv.ParseFloat(fields[0], 64); err == nil && value >= 0 {
				snapshot.UptimeSeconds = &value
			}
		}
	}
	if data, err := fs.ReadFile(root, "proc/loadavg"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			var load [3]float64
			valid := true
			for index := range load {
				value, err := strconv.ParseFloat(fields[index], 64)
				if err != nil || value < 0 {
					valid = false
					break
				}
				load[index] = value
			}
			if valid {
				snapshot.Load = &load
			}
		}
	}
	if data, err := fs.ReadFile(root, "proc/meminfo"); err == nil {
		values := make(map[string]uint64)
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) != 3 || fields[2] != "kB" {
				continue
			}
			switch fields[0] {
			case "MemTotal:", "MemAvailable:", "SwapTotal:", "SwapFree:":
			default:
				continue
			}
			value, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil && value <= ^uint64(0)/1024 {
				values[fields[0]] = value * 1024
			}
		}
		total, hasTotal := values["MemTotal:"]
		available, hasAvailable := values["MemAvailable:"]
		if scanner.Err() == nil && hasTotal && hasAvailable && total > 0 && available <= total {
			snapshot.Memory = &Memory{TotalBytes: total, AvailableBytes: available}
			swapTotal, hasSwapTotal := values["SwapTotal:"]
			swapFree, hasSwapFree := values["SwapFree:"]
			if hasSwapTotal && hasSwapFree && swapTotal > 0 && swapFree <= swapTotal {
				snapshot.Memory.HasSwap = true
				snapshot.Memory.SwapTotalBytes, snapshot.Memory.SwapFreeBytes = swapTotal, swapFree
			}
		}
	}
	if data, err := fs.ReadFile(root, "proc/stat"); err == nil {
		snapshot.CPUs = parseProcStat(string(data))
	}
	snapshot.Conntrack = readConntrack(root)
	return snapshot
}

// Collect reads a complete point-in-time snapshot. Individual fields remain
// nil/empty when their source is missing or malformed.
func Collect(root fs.FS) Snapshot {
	return CollectFast(root, CollectSlow(root))
}

func readOSName(root fs.FS) string {
	if data, err := fs.ReadFile(root, "opt/vyatta/etc/version"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Version:") {
				v := strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
				if v != "" {
					return v
				}
			}
		}
	}
	if data, err := fs.ReadFile(root, "etc/os-release"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				val := strings.TrimPrefix(line, "PRETTY_NAME=")
				val = strings.Trim(strings.TrimSpace(val), `"`)
				if val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func readCPUModel(root fs.FS) string {
	if data, err := fs.ReadFile(root, "sys/firmware/devicetree/base/model"); err == nil {
		model := strings.TrimSpace(strings.TrimRight(string(data), "\x00"))
		if model != "" {
			return model
		}
	}
	if data, err := fs.ReadFile(root, "proc/cpuinfo"); err == nil {
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			line := scanner.Text()
			if k, v, ok := strings.Cut(line, ":"); ok {
				key := strings.TrimSpace(k)
				if key == "model name" || key == "Model" || key == "Hardware" {
					val := strings.TrimSpace(v)
					if val != "" {
						return val
					}
				}
			}
		}
	}
	return ""
}

func parseProcStat(content string) []CPUStat {
	var stats []CPUStat
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		name := fields[0]
		if name != "cpu" {
			if _, err := strconv.Atoi(strings.TrimPrefix(name, "cpu")); err != nil {
				continue
			}
		}
		vals := make([]uint64, 8)
		valid := true
		for i := 0; i < 8 && i+1 < len(fields); i++ {
			v, err := strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				valid = false
				break
			}
			vals[i] = v
		}
		if !valid {
			continue
		}
		stats = append(stats, CPUStat{
			Name:    name,
			User:    vals[0],
			Nice:    vals[1],
			System:  vals[2],
			Idle:    vals[3],
			IOWait:  vals[4],
			IRQ:     vals[5],
			SoftIRQ: vals[6],
			Steal:   vals[7],
		})
	}
	return stats
}

func readHwmonAndThermal(root fs.FS) ([]ThermalSensor, []FanSensor, []PowerSensor) {
	var thermals []ThermalSensor
	var fans []FanSensor
	var powers []PowerSensor
	seen := map[string]bool{}

	if entries, err := fs.ReadDir(root, "sys/class/hwmon"); err == nil {
		// Count chip occurrences so duplicate chips (e.g. dual tmp431) get disambiguated.
		chipCounts := map[string]int{}
		chipNames := make(map[string]string, len(entries))
		for _, entry := range entries {
			dir := path.Join("sys/class/hwmon", entry.Name())
			chip := strings.TrimSpace(readFileString(root, path.Join(dir, "name")))
			if chip == "" {
				chip = entry.Name()
			}
			chipNames[entry.Name()] = chip
			chipCounts[chip]++
		}
		chipSeenIdx := map[string]int{}
		fanSpeeds, fansPublished := fanPIDSpeeds(root)

		for _, entry := range entries {
			dir := path.Join("sys/class/hwmon", entry.Name())
			rawChip := chipNames[entry.Name()]
			chipSeenIdx[rawChip]++
			ofLabel := readOFLabel(root, dir)
			displayChip := friendlyChipName(rawChip, ofLabel, chipCounts[rawChip], chipSeenIdx[rawChip])

			files, err := fs.ReadDir(root, dir)
			if err != nil {
				continue
			}

			var hasPower bool
			var pwrUW int64
			for _, f := range files {
				name := f.Name()
				if strings.HasPrefix(name, "temp") && strings.HasSuffix(name, "_input") {
					prefix := strings.TrimSuffix(name, "_input")
					raw, ok := readInt64(root, path.Join(dir, name))
					if !ok || raw < -50000 || raw > 200000 {
						continue
					}
					// Skip unconnected secondary remote diode channels (e.g. tmp431 temp2 = 0 mC).
					if raw == 0 && prefix != "temp1" {
						continue
					}
					label := strings.TrimSpace(readFileString(root, path.Join(dir, prefix+"_label")))
					sensorName := displayChip
					if label != "" {
						sensorName = displayChip + " · " + label
					} else if rawChip == "tmp431" {
						if prefix == "temp1" {
							sensorName = displayChip + " · local"
						} else if prefix == "temp2" {
							sensorName = displayChip + " · remote"
						} else {
							sensorName = displayChip + " · " + prefix
						}
					} else if prefix != "temp1" {
						sensorName = displayChip + " · " + prefix
					}
					s := ThermalSensor{Name: sensorName, TempC: float64(raw) / 1000.0}
					if maxRaw, ok := readInt64(root, path.Join(dir, prefix+"_max")); ok && maxRaw > 0 && maxRaw <= 200000 {
						v := float64(maxRaw) / 1000.0
						s.MaxC = &v
					}
					if critRaw, ok := readInt64(root, path.Join(dir, prefix+"_crit")); ok && critRaw > 0 && critRaw <= 200000 {
						v := float64(critRaw) / 1000.0
						s.CritC = &v
					}
					thermals = append(thermals, s)
					seen[strings.ToLower(rawChip)] = true
				}
				if strings.HasPrefix(name, "fan") && strings.HasSuffix(name, "_input") {
					prefix := strings.TrimSuffix(name, "_input")
					rpm, ok := readInt64(root, path.Join(dir, name))
					if !ok || rpm < 0 || rpm > math.MaxInt32 {
						continue
					}
					if rawChip == "emc2305" && fansPublished {
						speed, known := fanSpeeds[prefix]
						if !known {
							continue
						}
						rpm = int64(speed)
					}
					label := strings.TrimSpace(readFileString(root, path.Join(dir, prefix+"_label")))
					fanName := displayChip + " · " + prefix
					if label != "" {
						fanName = displayChip + " · " + label
					}
					if rpm < 0 || rpm > math.MaxInt32 {
						continue
					}
					fans = append(fans, FanSensor{Name: fanName, RPM: int(rpm)})
				}
				if name == "power1_input" {
					if v, ok := readInt64(root, path.Join(dir, name)); ok && v >= 0 {
						hasPower = true
						pwrUW = v
					}
				}
			}
			if hasPower {
				ps := PowerSensor{
					Name:  displayChip,
					Watts: float64(pwrUW) / 1_000_000.0,
				}
				if mv, ok := readInt64(root, path.Join(dir, "in1_input")); ok && mv > 0 {
					ps.Volts = float64(mv) / 1000.0
					ps.HasVolts = true
				}
				if ma, ok := readInt64(root, path.Join(dir, "curr1_input")); ok && ma >= 0 {
					ps.Amps = float64(ma) / 1000.0
					ps.HasAmps = true
				}
				powers = append(powers, ps)
			}
		}
	}

	if len(thermals) == 0 {
		if entries, err := fs.ReadDir(root, "sys/class/thermal"); err == nil {
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), "thermal_zone") {
					continue
				}
				dir := path.Join("sys/class/thermal", entry.Name())
				raw, ok := readInt64(root, path.Join(dir, "temp"))
				if !ok || raw < -50000 || raw > 200000 {
					continue
				}
				zoneType := strings.TrimSpace(readFileString(root, path.Join(dir, "type")))
				if zoneType == "" {
					zoneType = entry.Name()
				}
				if seen[strings.ToLower(zoneType)] {
					continue
				}
				s := ThermalSensor{Name: friendlyChipName(zoneType, "", 1, 1), TempC: float64(raw) / 1000.0}
				thermals = append(thermals, s)
			}
		}
	}

	slices.SortFunc(thermals, func(a, b ThermalSensor) int {
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortFunc(fans, func(a, b FanSensor) int {
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortFunc(powers, func(a, b PowerSensor) int {
		// Put input / USB-PD power first, then descending watts.
		aInput := strings.Contains(strings.ToLower(a.Name), "delivery") || strings.Contains(strings.ToLower(a.Name), "input")
		bInput := strings.Contains(strings.ToLower(b.Name), "delivery") || strings.Contains(strings.ToLower(b.Name), "input")
		if aInput != bInput {
			if aInput {
				return -1
			}
			return 1
		}
		if a.Watts > b.Watts {
			return -1
		}
		if a.Watts < b.Watts {
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return thermals, fans, powers
}

func readOFLabel(root fs.FS, hwmonDir string) string {
	for _, rel := range []string{"of_node/label", "device/of_node/label"} {
		raw := strings.TrimSpace(strings.TrimRight(readFileString(root, path.Join(hwmonDir, rel)), "\x00"))
		if raw != "" {
			return raw
		}
	}
	return ""
}

func friendlyChipName(rawChip, ofLabel string, total, ordinal int) string {
	if ofLabel != "" {
		return ofLabel
	}
	switch rawChip {
	case "cluster_thermal":
		return "CPU Cluster"
	case "ddr_thermal":
		return "DDR"
	case "fman_thermal":
		return "FMan"
	case "sec_thermal":
		return "SEC (CAAM)"
	case "serdes_thermal":
		return "SerDes"
	case "emc2305":
		return "Fan controller"
	}
	// MDIO PHY addresses such as "0x0000000001afd000:00" -> "PHY 0"
	if strings.HasPrefix(rawChip, "0x") {
		if _, suffix, ok := strings.Cut(rawChip, ":"); ok {
			if idx, err := strconv.ParseInt(suffix, 16, 32); err == nil {
				return fmt.Sprintf("Ethernet PHY %d", idx)
			}
		}
	}
	if total > 1 {
		return fmt.Sprintf("%s #%d", rawChip, ordinal)
	}
	return rawChip
}

func readMMCWear(root fs.FS) []BlockWear {
	entries, err := fs.ReadDir(root, "sys/block")
	if err != nil {
		return nil
	}
	var out []BlockWear
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "mmcblk") || strings.Contains(name, "boot") || strings.Contains(name, "rpmb") {
			continue
		}
		devDir := path.Join("sys/block", name, "device")
		lt := strings.TrimSpace(readFileString(root, path.Join(devDir, "life_time")))
		eol := strings.TrimSpace(readFileString(root, path.Join(devDir, "pre_eol_info")))
		model := strings.TrimSpace(readFileString(root, path.Join(devDir, "name")))
		if lt == "" && eol == "" {
			continue
		}
		wear := BlockWear{
			Device:      name,
			Model:       model,
			LifeTimeRaw: lt,
			PreEOL:      decodePreEOL(eol),
		}
		fields := strings.Fields(lt)
		if len(fields) >= 1 {
			wear.TypeAPct, wear.MaxPct = decodeMMCLifeTime(fields[0])
		}
		if len(fields) >= 2 {
			bLabel, bPct := decodeMMCLifeTime(fields[1])
			wear.TypeBPct = bLabel
			if bPct > wear.MaxPct {
				wear.MaxPct = bPct
			}
		}
		out = append(out, wear)
	}
	slices.SortFunc(out, func(a, b BlockWear) int {
		return strings.Compare(a.Device, b.Device)
	})
	return out
}

func decodeMMCLifeTime(hexStr string) (string, int) {
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hexStr)), "0x"), 16, 8)
	if err != nil || v == 0 {
		return "Unknown", 0
	}
	if v >= 1 && v <= 10 {
		low := int(v-1) * 10
		high := int(v) * 10
		return fmt.Sprintf("%d–%d%%", low, high), high
	}
	if v == 11 {
		return "Exceeded (>100%)", 110
	}
	return "Unknown", 0
}

func decodePreEOL(hexStr string) string {
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hexStr)), "0x"), 16, 8)
	if err != nil {
		return ""
	}
	switch v {
	case 1:
		return "Normal"
	case 2:
		return "Warning"
	case 3:
		return "Urgent"
	default:
		return ""
	}
}

func readConntrack(root fs.FS) *ConntrackCount {
	count, ok1 := readUint64(root, "proc/sys/net/netfilter/nf_conntrack_count")
	maxVal, ok2 := readUint64(root, "proc/sys/net/netfilter/nf_conntrack_max")
	if !ok1 || !ok2 || maxVal == 0 {
		return nil
	}
	return &ConntrackCount{Count: count, Max: maxVal}
}

func readFileString(root fs.FS, name string) string {
	data, err := fs.ReadFile(root, name)
	if err != nil {
		return ""
	}
	return string(data)
}

func readInt64(root fs.FS, name string) (int64, bool) {
	s := strings.TrimSpace(readFileString(root, name))
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func readUint64(root fs.FS, name string) (uint64, bool) {
	s := strings.TrimSpace(readFileString(root, name))
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func FormatUptime(seconds float64) string {
	minutes := uint64(seconds) / 60
	return fmt.Sprintf("%dd %dh %dm", minutes/1440, minutes%1440/60, minutes%60)
}
