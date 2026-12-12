package demo

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type Point struct {
	Label string
	RX    int
	TX    int
}

type Range struct {
	ID     string
	Label  string
	Points []Point
}

type Link struct {
	Name, Description, State, Speed, RX, TX string
	Address, SL, Parent, Fault              string
}

type KPI struct {
	Name, Value, Detail, Status string
}

type Talker struct {
	Name, Address, Received, Sent string
	ID, Flows                     string
}

type Event struct {
	At                                                       time.Time
	ID, Kind, Description, Severity, Status, Object, Related string
}

func (e Event) Time() string     { return EvidenceTime(e.At) }
func (e Event) DateTime() string { return e.At.UTC().Format(time.RFC3339) }

func EvidenceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

// RecentEvents orders both the Overview and Log timeline; source IDs break timestamp ties.
func RecentEvents(events []Event, limit int) []Event {
	sort.Slice(events, func(i, j int) bool {
		if events[i].At.Equal(events[j].At) {
			return events[i].ID < events[j].ID
		}
		return events[i].At.After(events[j].At)
	})
	return events[:min(limit, len(events))]
}

type VerdictReason struct {
	Text, Object, Path, Observed string
}

type Verdict struct {
	State, Status, Detail string
	Reasons               []VerdictReason
}

type Overview struct {
	PromptHost                                          string
	Scenario, RangeID, RangeLabel                       string
	Alert                                               string
	Version, Kernel, Uptime, Refreshed, ConfigState, HA string
	Verdict                                             Verdict
	WANRX, WANTX, CheckState                            string
	WANChecks                                           []KPI
	HostSummary, HostSource, EventsEmpty                string
	RootDetails                                         map[string]string
	WANName                                             string
	WANState, WANAddress                                string
	WANPrefix, WANGateway                               string
	WANLatency, WANLoss, WANLease                       string
	Links                                               []Link
	KPIs                                                []KPI
	Talkers                                             []Talker
	Events                                              []Event
	Points                                              []Point
	HasThroughput                                       bool
	Ranges                                              []RangeOption
	RXPath, TXPath                                      string
	PeakRX, PeakTX                                      int
	ChartUnit                                           string
	ChartMax                                            int
	AxisLabels                                          [5]string
}

type RangeOption struct {
	ID, Label string
	Selected  bool
	Href      string
}

type OverviewView struct {
	Overview
	Shell         Shell
	EvidenceLinks map[string]string
	Roots         []NavItem
}

// Fixture returns a fresh, deterministic snapshot; it never consults the host.
func Fixture(rangeID, scenario string) (Overview, error) {
	ranges := []Range{
		{ID: "1h", Label: "Last hour", Points: []Point{{"60 min ago", 220, 48}, {"50 min ago", 310, 55}, {"40 min ago", 280, 62}, {"30 min ago", 510, 85}, {"20 min ago", 630, 110}, {"10 min ago", 480, 90}, {"Now", 420, 72}}},
		{ID: "6h", Label: "Last 6 hours", Points: []Point{{"6 h ago", 180, 35}, {"5 h ago", 250, 45}, {"4 h ago", 310, 58}, {"3 h ago", 420, 78}, {"2 h ago", 650, 105}, {"1 h ago", 500, 90}, {"Now", 420, 72}}},
		{ID: "24h", Label: "Last 24 hours", Points: []Point{{"24 h ago", 150, 30}, {"20 h ago", 180, 45}, {"16 h ago", 200, 50}, {"12 h ago", 360, 70}, {"8 h ago", 690, 130}, {"4 h ago", 520, 95}, {"Now", 420, 72}}},
		{ID: "7d", Label: "Last 7 days", Points: []Point{{"7 days ago", 290, 40}, {"6 days ago", 440, 60}, {"5 days ago", 320, 80}, {"4 days ago", 610, 120}, {"3 days ago", 410, 75}, {"2 days ago", 720, 140}, {"Now", 420, 72}}},
	}
	if scenario != "normal" && scenario != "warning" && scenario != "unavailable" {
		return Overview{}, fmt.Errorf("unknown demo scenario %q", scenario)
	}
	var selected *Range
	var options []RangeOption
	for i := range ranges {
		r := &ranges[i]
		options = append(options, RangeOption{ID: r.ID, Label: r.Label, Selected: r.ID == rangeID})
		if r.ID == rangeID {
			selected = r
		}
	}
	if selected == nil {
		return Overview{}, fmt.Errorf("unknown range %q", rangeID)
	}
	o := Overview{
		PromptHost: "demo-router",
		Scenario:   scenario, RangeID: rangeID, RangeLabel: selected.Label, Points: selected.Points, Ranges: options,
		WANName: "eth0", WANState: "Up", WANAddress: "203.0.113.42", WANPrefix: "2001:db8:4f2a::/56", WANGateway: "203.0.113.1",
		Version: "VyOS 1.5 rolling", Uptime: "12 d 4 h", Refreshed: "2026-01-15 18:42:00 UTC", ConfigState: "Saved",
		WANLatency: "8.4 ms", WANLoss: "0.0%", WANLease: "21 h",
		CheckState:  "Scheduled sample · 2026-01-15 18:01:00 UTC",
		WANChecks:   []KPI{{Name: "DNS", Value: "2.4 ms"}},
		HostSummary: "47 clients · 31 wired · 16 Wi-Fi", HostSource: "Example accounting · last hour",
		ChartUnit: "Mb/s", ChartMax: 1000, AxisLabels: [5]string{"1,000", "750", "500", "250", "0"},
		KPIs: []KPI{
			{"CPU", "14%", "4 cores · load 0.42", "ok"},
			{"Memory", "1.9 GiB", "of 8 GiB · 24%", "ok"},
			{"Temperature", "58 °C", "critical 95 °C", "ok"},
			{"Conntrack", "12.4k", "of 262k · 4.7%", "ok"},
			{"Clients", "47", "31 wired · 16 Wi-Fi", "ok"},
			{"VPN peers", "5 / 6", "1 stale handshake", "warning"},
			{"Offload hit", "93.8%", "ASK2 · 9.9k flows", "ok"},
		},
		RootDetails: map[string]string{
			"protocols": "BGP: 1 of 2 peers established · edge-b idle",
			"firewall":  "WAN-IN · default drop",
			"nat":       "Source NAT 100 · masquerade",
			"system":    "CPU 14% · memory 1.9 GiB · 58 °C · conntrack 4.7%",
			"qos":       "Bulk queue · peak delay 19 ms",
			"service":   "DNS 2.4 ms · NTP offset 0.5 ms",
		},
		Events: fixtureOverviewEvents(),
	}
	for _, r := range interfaceRecords() {
		if r.Category == "Loopback" {
			continue
		}
		l := Link{Name: r.Name, State: r.Status, Description: r.Detail, SL: r.SL, Fault: r.ErrorNote, Parent: r.Parent, Speed: r.Values[2], RX: r.RXLabel, TX: r.TXLabel}
		if len(r.Addresses) > 0 {
			l.Address = r.Addresses[0].CIDR
		}
		o.Links = append(o.Links, l)
	}
	o.RootDetails["interfaces"] = fmt.Sprintf("%d interfaces · loopback excluded", len(o.Links))
	for _, r := range fixturePages()["/clients"].Sections[0].Records {
		o.Talkers = append(o.Talkers, Talker{ID: r.ID, Name: r.Name, Address: r.Values[0], Received: r.Values[3], Sent: r.Values[4]})
	}
	switch scenario {
	case "warning":
		o.Alert = "2 example warnings: VPN peer handshake is stale; LAN DHCP pool is 91% allocated."
		o.Verdict = Verdict{"Degraded", "warning", "The LAN DHCP pool is nearly full.", []VerdictReason{{"233 of 256 leases allocated (91%).", "service dhcp-server · LAN", "/services", "2026-01-15 17:02:00 UTC"}}}
		o.RootDetails["service"] += " · LAN DHCP pool 91% allocated"
	case "normal":
		o.KPIs[5] = KPI{"VPN peers", "6 / 6", "All peers healthy", "ok"}
		o.Verdict = Verdict{State: "Healthy", Status: "ok", Detail: "No active fixture health checks are reporting a fault."}
	case "unavailable":
		o.Alert = "Example data source unavailable. Some values cannot be displayed."
		o.Verdict = Verdict{State: "Unknown", Status: "unknown", Detail: "No current fixture evidence."}
		o.Version, o.Uptime, o.Refreshed, o.ConfigState, o.CheckState, o.HostSummary, o.HostSource = "", "", "", "Unknown", "Unavailable", "", ""
		o.RootDetails, o.WANChecks = nil, nil
		o.EventsEmpty = "Event data unavailable"
		o.WANName, o.WANState, o.WANAddress = "", "Unknown", "Unavailable"
		o.WANPrefix, o.WANGateway, o.WANLatency, o.WANLoss, o.WANLease = "", "", "", "", ""
		o.Links = nil
		o.KPIs = []KPI{{"CPU", "Unavailable", "No demo sample", "unknown"}, {"Memory", "Unavailable", "No demo sample", "unknown"}, {"Temperature", "Unavailable", "No demo sample", "unknown"}, {"Conntrack", "Unavailable", "No demo sample", "unknown"}, {"Clients", "Unavailable", "No demo sample", "unknown"}, {"VPN peers", "Unavailable", "No demo sample", "unknown"}, {"Offload hit", "Unavailable", "No demo sample", "unknown"}}
		o.Points, o.Talkers, o.Events = nil, nil, nil
	}
	if len(o.Points) > 0 {
		last := o.Points[len(o.Points)-1]
		o.WANRX, o.WANTX = fmt.Sprintf("%d %s", last.RX, o.ChartUnit), fmt.Sprintf("%d %s", last.TX, o.ChartUnit)
		o.RXPath = chartPath(o.Points, true)
		o.TXPath = chartPath(o.Points, false)
		for _, point := range o.Points {
			o.PeakRX = max(o.PeakRX, point.RX)
			o.PeakTX = max(o.PeakTX, point.TX)
		}
	}
	return o, nil
}

func fixtureOverviewEvents() []Event {
	at := func(h, m, s int) time.Time { return time.Date(2026, 1, 15, h, m, s, 0, time.UTC) }
	return RecentEvents([]Event{
		{at(18, 41, 0), "wg-stale", "WireGuard peer stale", "Handshake older than threshold.", "Warning", "warning", "interfaces wireguard wg0", "/vpn/wireguard"},
		{at(17, 2, 0), "dhcp-pool", "DHCP pool threshold", "LAN pool reached 91% allocation.", "Warning", "warning", "service dhcp-server", "/services"},
		{at(15, 12, 0), "r41", "Commit r41", "Update NTP source.", "Info", "info", "config r41", "/config"},
		{at(14, 58, 0), "link", "WAN link recovered", "Carrier returned after four seconds.", "Info", "ok", "interfaces ethernet eth0", "/interfaces/eth0"},
		{at(14, 57, 56), "wan-down", "WAN link down", "Carrier lost.", "Warning", "warning", "interfaces ethernet eth0", "/interfaces/eth0"},
	}, 5)
}

func TimelineRecords(events []Event) []Record {
	records := make([]Record, 0, len(events))
	for _, e := range events {
		records = append(records, Record{ID: e.ID, Name: e.Kind, Status: e.Severity, Detail: e.Description, Related: e.Related, Values: []string{e.Time(), e.Object, e.Description}})
	}
	return records
}

func chartPath(points []Point, rx bool) string {
	return ChartPathWithMax(points, rx, 1000)
}

// ChartPathWithMax builds an SVG polyline path scaled to ceiling inside the overview chart viewBox.
func ChartPathWithMax(points []Point, rx bool, ceiling int) string {
	if len(points) < 2 {
		return ""
	}
	if ceiling <= 0 {
		ceiling = 1
	}
	values := make([]int, len(points))
	for i, point := range points {
		values[i] = point.TX
		if rx {
			values[i] = point.RX
		}
	}
	return pathForValues(values, ceiling)
}

func pathForValues(values []int, ceiling int) string {
	var path strings.Builder
	for i, value := range values {
		x := 40 + float64(i)*720/float64(len(values)-1)
		y := 200 - float64(value)*180/float64(ceiling)
		if i == 0 {
			fmt.Fprintf(&path, "M %.1f %.1f", x, y)
		} else {
			fmt.Fprintf(&path, " L %.1f %.1f", x, y)
		}
	}
	return path.String()
}
