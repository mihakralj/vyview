package demo

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

var ErrNotFound = errors.New("demo view not found")

// Provider supplies read-only snapshots. Filtering, linking and rendering are HTTP concerns.
type Provider interface {
	Overview(context.Context, string, string) (Overview, error)
	Page(context.Context, string, string, string) (Page, error)
}

// ShellMeta allows a Provider (such as the live on-box adapter) to supply real router
// identity and live mode chrome labels without breaking the default demo Fixtures.
type ShellMeta struct {
	Live        bool
	Hostname    string
	Footer      string
	User        string
	LogoutCSRF  string
	HiddenPaths map[string]bool
}

// MetaProvider is optionally implemented by live providers to customize shell chrome.
type MetaProvider interface {
	Meta(context.Context) ShellMeta
}

// StreamProvider is optionally implemented by live providers to push real-time
// Server-Sent Events (/events) whenever a new telemetry tick lands.
type StreamProvider interface {
	Subscribe() (<-chan struct{}, func())
}

// SeriesProvider is optionally implemented by live providers to serve columnar
// JSON time-series (/api/series) and lightweight live SSE tick frames for <vy-chart>.
type SeriesProvider interface {
	QuerySeries(ctx context.Context, metric, rangeID string) (any, bool)
	LatestTick(ctx context.Context) (any, bool)
}

type Fixtures struct{}

func (Fixtures) Overview(_ context.Context, rangeID, scenario string) (Overview, error) {
	return Fixture(rangeID, scenario)
}

type ConfigNode struct {
	Name, Value, Href string
	Redacted          bool
	Children          []ConfigNode
}

type SplitMeter struct {
	Title        string
	LeftID       string
	LeftLabel    string
	LeftReading  string
	LeftDetail   string
	RightID      string
	RightLabel   string
	RightReading string
	RightDetail  string
	LeftPct      float64
}

type Page struct {
	Path, Title, Description, Source string
	Sections                         []Section
	Series                           map[string]*Series
	Meters                           map[string][]Meter
	SplitMeters                      map[string]*SplitMeter
	Heatmaps                         map[string]*Heatmap
	InterfaceDetail                  *InterfaceDetail
	Summaries                        map[string][]KPI
	Evidence                         map[string][]EvidencePanel
	ZoneNames                        []string
	ZonePolicies                     []ZonePolicy
	PhysicalPorts                    []PhysicalPort
	ConfigTree                       []ConfigNode
	SetBlock                         string
	ResourceCharts                   []Series
}

type ZonePolicy struct {
	From, To, Action string
	RuleIDs          []string
}

type EvidencePanel struct {
	Title, Source string
	Columns       []string
	Rows          []EvidenceRow
}

type EvidenceRow struct {
	Label, Href string
	Values      []string
}

type EvidencePanelView struct {
	EvidencePanel
	Rows []EvidenceRow
}

type Meter struct {
	ID, Label, Reading string
	Value, Capacity    int
}

type MeterView struct {
	Meter
	Href string
}

type SplitMeterView struct {
	SplitMeter
	LeftHref, RightHref string
	LeftW, RightW       float64
	MarkerX             float64
	MarkerLeft          float64
	MarkerRight         float64
	AriaLabel           string
}

type Section struct {
	ID, Title string
	Columns   []string
	Records   []Record
}

type Series struct {
	Title, Unit string
	Max         int
	Points      []int
	Bars        bool
	TX          []int
	Annotation  string
	Metric      string // optional live <vy-chart> metric key, e.g. "iface:eth3", "sys:cpu"
	Mode        string // optional live <vy-chart> mode: "dual", "mirrored", "line"
}

type SeriesView struct {
	Series
	Path, Range string
	Options     []NavItem
	Columns     []ChartBar
	TXPath      string
	MarkerX     float64
}

type ChartBar struct{ X, Y, Width, Height float64 }

type SparkBar struct {
	X, Y, Width, Height float64
}

type Record struct {
	ID, Name, Status, Detail, Related string
	Values                            []string
	Category                          string
	Icon                              string
	Spark                             []int
	SparkTX                           []int
	RXLabel, TXLabel                  string
	ErrorNote                         string
	AltName                           string
	Color                             int
	Errors, Drops                     int
	Group                             string
	Parent                            string
	Depth                             int
	TreePrefix                        string
	SL                                string
	MAC                               string
	VRF                               string
	MTU                               string
	Underlay                          string
	UnderlayHref                      string
	Addresses                         []InterfaceAddress
}

type Destination struct{ Path, Title, Icon string }

type NavItem struct {
	Title, Href, Icon string
	Current           bool
}

// NavSection is one rail destination. Its link opens the first available view; the
// remaining views of the section are listed beneath it while the section is open.
type NavSection struct {
	Title, Href, Icon string
	Current           bool // the displayed page belongs to this section
	Primary           bool // the displayed page is the section's own link target
	Open              bool
	Footer            bool
	Items             []NavItem
}

type CategoryItem struct {
	NavItem
	Count int
}

type Shell struct {
	Scenario, RangeID, Theme, Heading string
	Live                              bool
	Hostname, Footer                  string
	User, LogoutCSRF                  string
	AssetVer                          string
	Rail                              []NavSection
	Mobile                            []NavItem
	SearchURL, Home                   string
}

func shell(path, heading, scenario, rangeID, theme string) Shell {
	return shellWithMeta(path, heading, scenario, rangeID, theme, ShellMeta{})
}

func shellWithMeta(path, heading, scenario, rangeID, theme string, meta ShellMeta) Shell {
	host := meta.Hostname
	if host == "" {
		if meta.Live {
			host = "vyos"
		} else {
			host = "demo-router"
		}
	}
	footer := meta.Footer
	if footer == "" {
		if meta.Live {
			footer = "vyview · Read-only live router telemetry"
		} else {
			footer = "Demonstration only · No router is connected · All data is simulated"
		}
	}
	s := Shell{Scenario: scenario, RangeID: rangeID, Theme: theme, Heading: heading,
		Live: meta.Live, Hostname: host, Footer: footer, User: meta.User, LogoutCSRF: meta.LogoutCSRF,
		AssetVer:  assetVersion,
		SearchURL: viewURLMode(meta.Live, "/search", scenario, rangeID, "scoutTheme", theme),
		Home:      viewURLMode(meta.Live, "/", scenario, rangeID, "scoutTheme", theme)}
	items := map[string]NavItem{}
	for _, dest := range destinations {
		if meta.HiddenPaths[dest.Path] {
			continue
		}
		item := NavItem{dest.Title, viewURLMode(meta.Live, dest.Path, scenario, rangeID, "scoutTheme", theme), dest.Icon,
			path == dest.Path || (dest.Path != "/" && strings.HasPrefix(path, dest.Path+"/"))}
		items[dest.Path] = item
	}
	for _, entry := range mobileBar {
		if item, ok := items[entry.Path]; ok {
			item.Title = entry.Title
			s.Mobile = append(s.Mobile, item)
		}
	}
	for _, def := range railSections {
		var views []NavItem
		for _, viewPath := range def.Paths {
			if item, ok := items[viewPath]; ok {
				views = append(views, item)
			}
		}
		if len(views) == 0 {
			continue
		}
		section := NavSection{Title: def.Title, Href: views[0].Href, Icon: def.Icon, Primary: views[0].Current, Footer: def.Footer,
			Items: views[1:]}
		for _, view := range views {
			section.Current = section.Current || view.Current
		}
		section.Open = section.Current
		s.Rail = append(s.Rail, section)
	}
	s.Mobile = append(s.Mobile, NavItem{"More", s.SearchURL, "icon-logs", path == "/search"})
	return s
}

type railSection struct {
	Title, Icon string
	Paths       []string
	Footer      bool
}

// railSections orders the rail by operator question (see docs/ui/information-architecture.md).
// The first path is the section's landing view; later paths become its sub-views.
var railSections = []railSection{
	{Title: "Overview", Icon: "icon-overview", Paths: []string{"/", "/health"}},
	{Title: "Internet", Icon: "icon-internet", Paths: []string{"/diagnostics"}},
	{Title: "Clients", Icon: "icon-clients", Paths: []string{"/clients"}},
	{Title: "Traffic", Icon: "icon-connections", Paths: []string{"/conntrack", "/qos"}},
	{Title: "Security", Icon: "icon-firewall", Paths: []string{"/firewall"}},
	{Title: "Services", Icon: "icon-services", Paths: []string{"/services", "/vpn/wireguard", "/routing"}},
	{Title: "Network", Icon: "icon-ethernet", Paths: []string{"/interfaces", "/topology", "/dataplane"}},
	{Title: "System", Icon: "icon-router", Paths: []string{"/system", "/config", "/logs", "/ai-diagnostics"}},
	{Title: "Settings", Icon: "icon-settings", Paths: []string{"/settings"}, Footer: true},
}

// mobileBar is the fixed bottom navigation; More is appended by shellWithMeta.
var mobileBar = []Destination{
	{Path: "/", Title: "Overview"}, {Path: "/diagnostics", Title: "Internet"},
	{Path: "/clients", Title: "Clients"}, {Path: "/logs", Title: "Events"},
}

var destinations = []Destination{
	{"/", "Overview", "icon-overview"}, {"/health", "Health & Alerts", "icon-health"}, {"/interfaces", "Interfaces", "icon-ethernet"},
	{"/clients", "Traffic & Clients", "icon-clients"}, {"/routing", "Routing", "icon-routing"}, {"/firewall", "Firewall", "icon-firewall"},
	{"/conntrack", "Conntrack & NAT", "icon-connections"}, {"/vpn/wireguard", "WireGuard", "icon-vpn"}, {"/qos", "QoS", "icon-qos"},
	{"/topology", "Topology", "icon-topology"}, {"/services", "Services", "icon-services"}, {"/system", "System", "icon-router"},
	{"/dataplane", "Dataplane", "icon-acceleration"}, {"/config", "Configuration", "icon-configuration"}, {"/logs", "Logs & Events", "icon-logs"},
	{"/diagnostics", "Diagnostics", "icon-diagnostics"}, {"/ai-diagnostics", "AI Diagnostics", "icon-health"},
	{"/settings", "Settings", "icon-settings"},
}

func matches(query string, values ...string) bool {
	haystack := strings.ToLower(strings.Join(values, " "))
	for _, word := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(haystack, word) {
			return false
		}
	}
	return true
}

func (r Record) matches(query string) bool {
	return matches(query, append([]string{r.ID, r.Name, r.Status, r.Detail, r.Category, r.MAC, r.MTU}, r.Values...)...)
}

type RecordView struct {
	Record
	Href, SparkPath, UnderlayLink, CountersHref string
	TXLine, TXArea, RXLine, RXArea              string
}

type InterfaceGroupView struct {
	Name, Hint string
	Records    []RecordView
}

type Tab struct {
	Title, Href string
	Current     bool
}

type PageView struct {
	Shell
	Page
	TabID, Query, Sort, SelectedID string
	Tabs                           []Tab
	Records                        []RecordView
	Columns                        []string
	Selected                       *Record
	Related, Close                 string
	Options                        []NavItem
	Chart                          *SeriesView
	Heatmap                        *HeatmapView
	Visual                         []VisualMark
	Meters                         []MeterView
	SplitMeter                     *SplitMeterView
	Diagram                        bool
	LookupIP                       string
	LookupResult                   *RecordView
	LookupError                    string
	Categories                     []CategoryItem
	SelectedCategories             []string
	ZoneNames                      []string
	ZoneRows                       []ZoneRow
	Summary                        string
	PacketPath, ErrorPath          string
	SummaryMetrics                 []KPI
	EvidencePanels                 []EvidencePanelView
	ZoneFilter, ZoneFilterLabel    string
	ClearZone                      string
	PhysicalPorts                  []PhysicalPort
	ViewMode                       string
	ViewModeLinks                  []NavItem
	InterfaceGroups                []InterfaceGroupView
}

type VisualMark struct{ Name, Value, Href string }
type ZoneCell struct {
	Label, Value, Action, Href string
	Selected                   bool
}
type ZoneRow struct {
	Name  string
	Cells []ZoneCell
}

func viewURL(path, scenario, rangeID string, pairs ...string) string {
	return viewURLMode(false, path, scenario, rangeID, pairs...)
}

func viewURLMode(live bool, path, scenario, rangeID string, pairs ...string) string {
	q := url.Values{}
	if !live && scenario != "warning" {
		q.Set("scenario", scenario)
	}
	defaultRange := "24h"
	if live {
		defaultRange = "live"
	}
	if rangeID != "" && rangeID != defaultRange {
		q.Set("range", rangeID)
	}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func pageView(page Page, shared Shell, query url.Values) (PageView, error) {
	scenario, rangeID, theme := shared.Scenario, shared.RangeID, shared.Theme
	link := func(path string, pairs ...string) string {
		return viewURLMode(shared.Live, path, scenario, rangeID, append(pairs, "scoutTheme", theme)...)
	}
	v := PageView{Shell: shared, Page: page, TabID: query.Get("tab"),
		Query: strings.TrimSpace(query.Get("q")), Sort: query.Get("sort"), SelectedID: query.Get("sel")}
	if len(page.Sections) == 0 {
		return v, errors.New("page has no sections")
	}
	if v.Sort != "" && v.Sort != "name" && v.Sort != "status" {
		return v, errors.New("unknown sort")
	}
	if v.TabID == "" {
		v.TabID = page.Sections[0].ID
	}
	var selectedTab *Section
	for i := range page.Sections {
		tab := &page.Sections[i]
		if v.TabID == tab.ID {
			selectedTab = tab
		}
		v.Tabs = append(v.Tabs, Tab{tab.Title, link(page.Path, "tab", tab.ID), v.TabID == tab.ID})
	}
	if selectedTab == nil {
		if !shared.Live {
			return v, ErrNotFound
		}
		selectedTab = &page.Sections[0]
		v.TabID = selectedTab.ID
		v.Tabs[0].Current = true
	}
	v.Columns = selectedTab.Columns
	var filteredRules []string
	if page.Path == "/firewall" && v.TabID == "chains" && query.Get("zone") != "" {
		v.ZoneFilter = query.Get("zone")
		for _, policy := range page.ZonePolicies {
			if v.ZoneFilter == policy.From+"--"+policy.To {
				filteredRules = policy.RuleIDs
				v.ZoneFilterLabel = policy.From + " → " + policy.To
				break
			}
		}
		if v.ZoneFilterLabel == "" {
			return v, ErrNotFound
		}
		v.ClearZone = link(page.Path, "tab", v.TabID, "q", v.Query, "sort", v.Sort)
	}
	v.SummaryMetrics = page.Summaries[v.TabID]
	for _, panel := range page.Evidence[v.TabID] {
		pv := EvidencePanelView{EvidencePanel: panel}
		for _, record := range panel.Rows {
			copy := record
			if copy.Href != "" {
				target, err := url.Parse(copy.Href)
				if err != nil || target.IsAbs() || target.Host != "" || !strings.HasPrefix(target.Path, "/") {
					return v, fmt.Errorf("invalid evidence link %q", copy.Href)
				}
				pairs := []string{}
				for key, values := range target.Query() {
					for _, value := range values {
						pairs = append(pairs, key, value)
					}
				}
				copy.Href = link(target.Path, pairs...)
				if target.Fragment != "" {
					copy.Href += "#" + url.PathEscape(target.Fragment)
				}
			}
			pv.Rows = append(pv.Rows, copy)
		}
		v.EvidencePanels = append(v.EvidencePanels, pv)
	}
	if page.InterfaceDetail != nil && v.TabID == "overview" {
		detail := *page.InterfaceDetail
		detail.Counters = append([]InterfaceCounter(nil), detail.Counters...)
		for i := range detail.Counters {
			detail.Counters[i].Path = sparkline(detail.Counters[i].Trend)
		}
		v.Page.InterfaceDetail = &detail
		v.PacketPath = sparkline(detail.Packets)
		v.ErrorPath = sparkline(detail.Errors)
	}
	if page.Path == "/interfaces" {
		v.ViewMode = query.Get("view")
		if v.ViewMode != "flat" {
			v.ViewMode = "hierarchy"
		}
		if v.Sort != "" {
			v.ViewMode = "flat"
		}
		for _, port := range page.PhysicalPorts {
			p := port
			p.Href = link(port.Href)
			v.PhysicalPorts = append(v.PhysicalPorts, p)
		}
		for _, record := range selectedTab.Records {
			if record.Category != "" && !slices.Contains(v.SelectedCategories, record.Category) &&
				slices.Contains(strings.Split(query.Get("types"), ","), record.Category) {
				v.SelectedCategories = append(v.SelectedCategories, record.Category)
			}
		}
		var added []string
		for _, record := range selectedTab.Records {
			category := record.Category
			if category == "" || slices.Contains(added, category) {
				continue
			}
			added = append(added, category)
			current := slices.Contains(v.SelectedCategories, category)
			next := append([]string(nil), v.SelectedCategories...)
			if current {
				next = slices.DeleteFunc(next, func(item string) bool { return item == category })
			} else {
				next = append(next, category)
			}
			count := 0
			for _, candidate := range selectedTab.Records {
				if candidate.Category == category {
					count++
				}
			}
			v.Categories = append(v.Categories, CategoryItem{NavItem: NavItem{Title: category, Href: link(page.Path, "tab", v.TabID, "q", v.Query,
				"sort", v.Sort, "view", v.ViewMode, "types", strings.Join(next, ",")), Current: current}, Count: count})
		}
		typesParam := strings.Join(v.SelectedCategories, ",")
		v.ViewModeLinks = []NavItem{
			{Title: "Hierarchy", Href: link(page.Path, "tab", v.TabID, "q", v.Query, "types", typesParam, "view", "hierarchy"), Current: v.ViewMode == "hierarchy"},
			{Title: "Flat table", Href: link(page.Path, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "types", typesParam, "view", "flat"), Current: v.ViewMode == "flat"},
		}
		var up, down, other int
		for _, record := range selectedTab.Records {
			switch record.Status {
			case "Up":
				up++
			case "Down":
				down++
			default:
				other++
			}
		}
		v.Summary = fmt.Sprintf("%d interfaces · %d up · %d down", len(selectedTab.Records), up, down)
		if other > 0 {
			v.Summary += fmt.Sprintf(" · %d standby or admin down", other)
		}
	}
	types := strings.Join(v.SelectedCategories, ",")
	v.Close = link(page.Path, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "types", types, "ip", query.Get("ip"), "zone", v.ZoneFilter)
	for _, record := range selectedTab.Records {
		if record.ID == v.SelectedID {
			copy := record
			v.Selected = &copy
			if record.Related != "" {
				v.Related = link(record.Related)
			}
		}
		if record.matches(v.Query) && (types == "" || slices.Contains(v.SelectedCategories, record.Category)) &&
			(v.ZoneFilter == "" || slices.Contains(filteredRules, record.ID)) &&
			(page.Path != "/firewall" || v.TabID != "chains" || v.ZoneFilter != "" || record.Category != "zone-policy") {
			href := link(page.Path,
				"tab", v.TabID, "q", v.Query, "sort", v.Sort, "types", types, "zone", v.ZoneFilter, "sel", record.ID) + "#details"
			if page.Path == "/interfaces" && record.Related != "" {
				href = link(record.Related)
			}
			underlayLink := ""
			if record.UnderlayHref != "" {
				underlayLink = link(record.UnderlayHref)
			}
			countersHref := ""
			if page.Path == "/interfaces" && record.Related != "" {
				countersHref = link(record.Related, "tab", "counters")
			}
			txLine, txArea, rxLine, rxArea := btopLines(record.Spark, record.SparkTX)
			v.Records = append(v.Records, RecordView{Record: record, Href: href, SparkPath: sparkline(record.Spark), UnderlayLink: underlayLink, CountersHref: countersHref, TXLine: txLine, TXArea: txArea, RXLine: rxLine, RXArea: rxArea})
		}
	}
	if page.Path == "/interfaces" && v.ViewMode == "hierarchy" {
		groupHints := map[string]string{
			"Physical & L2":          "Ports, VLANs & PPPoE",
			"Tunnels & VPN Overlays": "L3 routed overlays",
			"Loopback & Control":     "Host loopback",
		}
		groupIndex := map[string]int{}
		for _, rec := range v.Records {
			g := rec.Group
			if g == "" {
				g = "Other"
			}
			idx, ok := groupIndex[g]
			if !ok {
				idx = len(v.InterfaceGroups)
				groupIndex[g] = idx
				v.InterfaceGroups = append(v.InterfaceGroups, InterfaceGroupView{Name: g, Hint: groupHints[g]})
			}
			v.InterfaceGroups[idx].Records = append(v.InterfaceGroups[idx].Records, rec)
		}
	}
	if v.SelectedID != "" && v.Selected == nil {
		return v, ErrNotFound
	}
	if page.Path == "/routing" && v.TabID == "routes" {
		v.LookupIP = strings.TrimSpace(query.Get("ip"))
		if v.LookupIP != "" {
			addr, err := netip.ParseAddr(v.LookupIP)
			if err != nil {
				v.LookupError = "Enter a valid IPv4 or IPv6 address."
			} else {
				best := -1
				for _, record := range selectedTab.Records {
					prefix, err := netip.ParsePrefix(record.Name)
					if err == nil && prefix.Bits() > best && prefix.Contains(addr) {
						best = prefix.Bits()
						v.LookupResult = &RecordView{Record: record, Href: link(page.Path, "tab", v.TabID, "sel", record.ID, "ip", v.LookupIP) + "#details"}
					}
				}
			}
		}
	}
	slices.SortStableFunc(v.Records, func(a, b RecordView) int {
		switch v.Sort {
		case "name":
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		case "status":
			return strings.Compare(a.Status, b.Status)
		}
		return 0
	})
	if page.Path == "/settings" {
		for _, option := range []struct{ label, value string }{{"Dark theme", "dark"}, {"Light theme", "light"}, {"System theme", "system"}} {
			v.Options = append(v.Options, NavItem{Title: option.label,
				Href: viewURL(page.Path, scenario, rangeID, "scoutTheme", option.value), Current: theme == option.value || (theme == "" && option.value == "dark")})
		}
		if !shared.Live {
			for _, candidate := range []string{"normal", "warning", "unavailable"} {
				v.Options = append(v.Options, NavItem{Title: candidate + " scenario",
					Href: viewURL(page.Path, candidate, rangeID, "scoutTheme", theme), Current: scenario == candidate})
			}
		}
	}
	rangeChoices := []string{"1h", "6h", "24h", "7d"}
	if shared.Live {
		rangeChoices = []string{"live", "1h", "6h", "24h", "7d", "30d", "90d"}
	}
	if series := page.Series[v.TabID]; series != nil && ((series.Max > 0 && len(series.Points) > 1) || (shared.Live && series.Metric != "")) {
		chart := &SeriesView{Series: *series, Range: rangeID}
		if series.Max > 0 && len(series.Points) > 1 {
			if series.Bars {
				width := 720.0 / float64(len(series.Points))
				for i, value := range series.Points {
					height := 180 * float64(value) / float64(series.Max)
					chart.Columns = append(chart.Columns, ChartBar{40 + float64(i)*width + width/4, 200 - height, width / 2, height})
				}
			} else {
				if len(series.TX) == len(series.Points) {
					chart.Path = mirroredPath(series.Points, series.Max, false)
					chart.TXPath = mirroredPath(series.TX, series.Max, true)
					chart.MarkerX = 400
				} else {
					chart.Path = pathForValues(series.Points, series.Max)
				}
			}
		}
		for _, option := range rangeChoices {
			label := option
			if option == "live" {
				label = "Live (5m)"
			}
			chart.Options = append(chart.Options, NavItem{Title: label,
				Href: viewURLMode(shared.Live, page.Path, scenario, option, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "sel", v.SelectedID, "scoutTheme", theme), Current: option == rangeID})
		}
		v.Chart = chart
	}
	visible := make(map[string]bool, len(v.Records))
	for _, record := range v.Records {
		visible[record.ID] = true
	}
	heatmap, err := renderHeatmap(page.Heatmaps[v.TabID], visible, v.SelectedID, query.Get("sample"), func(id, sample string) string {
		return link(page.Path, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "sel", id, "sample", sample) + "#details"
	})
	if err != nil {
		return v, err
	}
	if heatmap != nil && v.Chart == nil {
		for _, option := range rangeChoices {
			label := option
			if option == "live" {
				label = "Live (5m)"
			}
			heatmap.Options = append(heatmap.Options, NavItem{Title: label,
				Href: viewURL(page.Path, scenario, option, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "scoutTheme", theme), Current: option == rangeID})
		}
	}
	v.Heatmap = heatmap
	for _, record := range v.Records {
		if len(record.Values) == 0 {
			continue
		}
		if page.Path == "/topology" || (page.Path == "/clients" && v.TabID == "paths") {
			v.Visual = append(v.Visual, VisualMark{record.Name, strings.Join(record.Values, " · "), record.Href})
		}
		for _, meter := range page.Meters[v.TabID] {
			if meter.ID == record.ID && meter.Capacity > 0 && meter.Value >= 0 && meter.Value <= meter.Capacity {
				v.Meters = append(v.Meters, MeterView{meter, record.Href})
			}
		}
	}
	if sm := page.SplitMeters[v.TabID]; sm != nil {
		pct := sm.LeftPct
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		leftW := pct * 10.0
		rightW := 1000.0 - leftW
		markerX := leftW
		if markerX < 6 {
			markerX = 6
		} else if markerX > 994 {
			markerX = 994
		}
		smv := &SplitMeterView{
			SplitMeter:  *sm,
			LeftHref:    link(page.Path, "tab", v.TabID, "sel", sm.LeftID) + "#details",
			RightHref:   link(page.Path, "tab", v.TabID, "sel", sm.RightID) + "#details",
			LeftW:       leftW,
			RightW:      rightW,
			MarkerX:     markerX,
			MarkerLeft:  markerX - 6,
			MarkerRight: markerX + 6,
			AriaLabel:   fmt.Sprintf("%s: %s %s, %s %s", sm.Title, sm.LeftLabel, sm.LeftReading, sm.RightLabel, sm.RightReading),
		}
		v.SplitMeter = smv
	}
	v.Diagram = page.Path == "/topology" && len(v.Visual) > 0
	if page.Path == "/firewall" && (v.TabID == "chains" || v.TabID == "zones") && len(page.ZonePolicies) > 0 {
		v.ZoneNames = page.ZoneNames
		for _, source := range page.ZoneNames {
			hasSource := false
			row := ZoneRow{Name: source}
			for _, target := range page.ZoneNames {
				cell := ZoneCell{Label: source + " → " + target, Value: "—"}
				for _, policy := range page.ZonePolicies {
					if policy.From == source && policy.To == target {
						hasSource = true
						cell.Action = policy.Action
						cell.Value = policy.Action
						if len(policy.RuleIDs) > 1 {
							cell.Value += fmt.Sprintf(" +%d", len(policy.RuleIDs)-1)
						}
						id := source + "--" + target
						cell.Label += " · " + cell.Value
						cell.Href = link(page.Path, "tab", "chains", "zone", id) + "#firewall-rules"
						cell.Selected = v.ZoneFilter == id
						break
					}
				}
				row.Cells = append(row.Cells, cell)
			}
			if hasSource {
				v.ZoneRows = append(v.ZoneRows, row)
			}
		}
	}
	return v, nil
}
