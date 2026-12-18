package demo

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	vyexec "github.com/mihakralj/vyview/internal/exec"
	"github.com/mihakralj/vyview/internal/logs"
	"github.com/mihakralj/vyview/internal/release"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

var ErrNotFound = errors.New("view not found")

// Provider supplies read-only snapshots. Filtering, linking and rendering are HTTP concerns.
type Provider interface {
	Overview(context.Context, string, string) (Overview, error)
	Page(context.Context, string, string, string) (Page, error)
}

// LogsProvider is optionally implemented by providers whose /logs page counts
// journal entries per source over a window and filters the journal by source.
type LogsProvider interface {
	LogsPage(ctx context.Context, query logs.PageQuery, scenario string) (Page, error)
}

// LogWindows are the /logs counting windows in display order; DefaultLogWindow is preselected.
var LogWindows = []struct{ ID, Label string }{
	{"1m", "1 min"}, {"10m", "10 min"}, {"1h", "1 h"}, {"24h", "24 h"}, {"7d", "7 d"},
}

const (
	DefaultLogWindow = "1h"
	MaxLogSources    = 16
)

// LogSummary is the per-source severity count behind the /logs source cards.
type LogSummary struct {
	Query        logs.PageQuery
	Sources      []LogSource
	Images       []logs.Image // archived images whose journal can be read instead
	Note         string       // shown when counts are unavailable or partial
	Pending      bool         // counts are still being scanned in the background
	Scope        string
	Older, Newer string
}

// LogSource counts one journal source's entries in the window by severity.
type LogSource struct {
	logs.SourceCounts
	Selectable bool
}

// ShellMeta describes the router identity and available navigation sources.
type ShellMeta struct {
	Live         bool
	Hostname     string
	Footer       string
	User         string
	LogoutCSRF   string
	HiddenPaths  map[string]bool
	Config       *vyosconfig.Node
	RuntimeRoots map[string]bool
	RootSections map[string][]Section // navigation metadata only; never gather page data to populate the rail
	Interfaces   map[string]bool
	SelectedNode string
	Release      release.Status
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

type ConfigNode struct {
	Name, Value, Href, Path string
	Redacted, Block         bool
	Children                []ConfigNode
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
	SetBlock, SnapshotJSON           string
	ResourceCharts                   []Series
	Vitals                           *WANVitals        // placeholder rendered on the "vitals" tab, filled by /fragments/wan/vitals
	TabNotes                         map[string]string // tab ID -> status line shown above that tab's records
	ContainerMap                     *ContainerMap
	NetMap                           *NetMap // drawn above the records of the NetMapTab tab
	NetMapTab                        string
	DataStore                        *DataStore // Settings: retained history file and how an operator clears it
	LogSummary                       *LogSummary
}

// DataStore describes vyview.ring for Settings. The dashboard only shows
// ResetCommand; clearing runs on the router, never through the web UI.
type DataStore struct {
	Path, Profile, Size, Retention string
	ResetCommand, Note             string
}

// WANVitals is the WAN page's key-vitals region, loaded after the page renders.
type WANVitals struct {
	Metrics     []KPI
	Tables      []VitalsTable
	Updated     string
	Placeholder bool
	Refresh     int // seconds until the browser fetches the fragment again; 0 = never
}

type VitalsTable struct {
	ID, Title, Caption, Empty string
	Columns                   []string
	Rows                      []VitalsRow
}

type VitalsRow struct {
	Cells  []string
	State  string // last column, drawn with the Status icon
	Status string // ok, warning, critical, info
}

// WANVitalsProvider collects WAN vitals on request. Page renders never call it.
type WANVitalsProvider interface {
	WANVitals(ctx context.Context, scenario string) (WANVitals, error)
}

// WANVitalNames are the key-vitals cards, in display order.
var WANVitalNames = []string{"WAN IPv4", "WAN IPv6", "Public IPv4", "Public IPv6", "DNS", "Clock offset", "Download", "Upload"}

// WANVitalsPlaceholder keeps the loaded layout while collection runs; known
// cards, already in memory, render as they are and the rest read pending.
func WANVitalsPlaceholder(known ...KPI) *WANVitals {
	v := &WANVitals{Placeholder: true, Updated: "Checking addresses, resolvers, time sources, and the latest speed test…"}
	for _, name := range WANVitalNames {
		k := KPI{Name: name, Value: "—", Status: "pending"}
		for _, kk := range known {
			if kk.Name == name {
				k = kk
			}
		}
		v.Metrics = append(v.Metrics, k)
	}
	for _, t := range [][2]string{{"dns", "DNS resolvers"}, {"ntp", "Time sources"}} {
		v.Tables = append(v.Tables, VitalsTable{ID: t[0], Title: t[1], Empty: "Loading…"})
	}
	return v
}

type ZonePolicy struct {
	From, To, Family, Action string
	RuleIDs                  []string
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
	Root      bool // the root node's own content: shown at the bare page path, never listed as a child view
}

type Series struct {
	Title, Unit string
	Max         int
	Points      []int
	Bars        bool
	TX          []int
	Annotation  string
	RXLabel     string   // legend for Points when TX is set; default "Receive"
	TXLabel     string   // legend for TX; default "Transmit"
	Metric      string   // optional live <vy-chart> metric key, e.g. "iface:eth3", "sys:cpu"
	Mode        string   // optional live <vy-chart> mode: "dual", "mirrored", "line", "speed"
	Ranges      []string // live range choices when not the default set; the first is the fallback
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
	LastTest, LastISO                 string // when the row was last measured, shown as a timestamp
	NextIn, NextISO                   string // when it is measured next, shown as a live countdown
	RunState, RunNote                 string // Run now button: "", "ready", "measuring", "busy" or "blocked" with a reason
	Switch                            string // speed-test provider switch: "", "on" or "off"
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

type bandwidthProvider struct {
	Name, URL string
}

var bandwidthProviders = map[string]bandwidthProvider{
	"ookla":      {Name: "Speedtest by Ookla", URL: "https://www.speedtest.net/"},
	"fast":       {Name: "FAST.com (Netflix)", URL: "https://fast.com/"},
	"mlab":       {Name: "M-Lab Speed Test (NDT)", URL: "https://speed.measurementlab.net/"},
	"cloudflare": {Name: "Cloudflare Speed Test", URL: "https://speed.cloudflare.com/"},
	"fastly":     {Name: "HowFastly (Fastly Compute)", URL: "https://speed.edgecompute.app/"},
	"apple":      {Name: "Apple Network Quality", URL: "https://developer.apple.com/videos/play/wwdc2021/10239/?time=178"},
	"waveform":   {Name: "Waveform Bufferbloat Test", URL: "https://www.waveform.com/tools/bufferbloat"},
}

func (r Record) BandwidthProvider() bandwidthProvider {
	if p, ok := bandwidthProviders[r.ID]; ok {
		return p
	}
	return bandwidthProvider{Name: r.Name}
}

func row(id, name, status, detail, related string, values ...string) Record {
	return Record{ID: id, Name: name, Status: status, Detail: detail, Related: related, Values: values}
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
	Dock              bool // pinned to the bottom corner of the rail, below the scrolling sections
	TreeRoot          bool
	DividerBefore     bool
	Items             []NavItem
	Subviews          []Tab
	Landing           bool // Primary and showing the root's own content, so no subview is current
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
	Version, VersionURL, VersionNote  string
	UpdateVersion, UpdateURL          string
	Rail                              []NavSection
	Mobile                            []NavItem
	SearchURL, Home                   string
	Node, ParentURL, SavedConfigURL   string
	MissingNode                       bool
	ConfigUnavailable                 bool
	Tools, Branches, Views            []NavItem
	CurrentView                       string
	ContextSection                    *NavSection
}

func shellWithMeta(path, heading, scenario, rangeID, theme string, meta ShellMeta) Shell {
	host := meta.Hostname
	if host == "" {
		host = "vyos"
	}
	footer := meta.Footer
	if footer == "" {
		footer = "vyview · Read-only live router telemetry"
	}
	s := Shell{Scenario: scenario, RangeID: rangeID, Theme: theme, Heading: heading,
		Live: meta.Live, Hostname: host, Footer: footer, User: meta.User, LogoutCSRF: meta.LogoutCSRF,
		AssetVer:  assetVersion,
		SearchURL: viewURLMode(meta.Live, "/search", scenario, rangeID, "scoutTheme", theme),
		Home:      viewURLMode(meta.Live, "/", scenario, rangeID, "scoutTheme", theme)}
	s.setRelease(meta.Release)
	s.buildNavigation(path, meta)
	return s
}

func (s *Shell) setRelease(rel release.Status) {
	if rel.Current == "" {
		rel.Current = release.Version
	}
	s.Version, s.VersionURL = rel.Current, release.ReleaseURL(rel.Current)
	s.VersionNote = "vyview " + rel.Current
	switch {
	case rel.Available:
		s.UpdateVersion, s.UpdateURL = rel.Latest, rel.URL
		s.VersionNote += "; " + rel.Latest + " is available"
	case rel.Latest != "":
		s.VersionNote += "; newest release " + rel.Latest
	case rel.Err != "":
		s.VersionNote += "; update check failed, see the vyview log"
	}
	if !rel.CheckedAt.IsZero() {
		s.VersionNote += ", checked " + rel.CheckedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
}

var destinations = []Destination{
	{"/", "Overview", "icon-overview"}, {"/health", "Health & Alerts", "icon-health"}, {"/interfaces", "Interfaces", "icon-interfaces"},
	{"/clients", "Traffic & Clients", "icon-clients"}, {"/routing", "Routing", "icon-routing"}, {"/firewall", "Firewall", "icon-firewall"},
	{"/conntrack", "conntrack", "icon-connections"}, {"/nat", "nat", "icon-nat"}, {"/vpn/wireguard", "WireGuard", "icon-vpn"}, {"/qos", "QoS", "icon-qos"},
	{"/topology", "Topology", "icon-topology"}, {"/services", "Services", "icon-services"}, {ContainersPath, "Containers", "icon-container"}, {"/system", "System", "icon-system"},
	{"/dataplane", "Dataplane", "icon-acceleration"}, {"/config", "Configuration", "icon-configuration"}, {"/logs", "Logs & Events", "icon-logs"},
	{"/internet", "WAN", "icon-internet"}, {"/diagnostics", "Diagnostics", "icon-diagnostics"}, {"/ai-diagnostics", "AI Diagnostics", "icon-health"},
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

type RecordGroup struct {
	Name, Hint string
	Records    []RecordView
}

type Tab struct {
	Title, Href, Icon string
	Current           bool
}

type InterfaceSectionView struct {
	ID, Title string
	Columns   []string
	Records   []RecordView
	HasTrends bool
}

type PageView struct {
	Shell
	Page
	ShowNetMap                     bool
	CLI                            cliView
	TabID, Query, Sort, SelectedID string
	TabNote                        string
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
	SingleInterface                bool
	InterfaceSections              []InterfaceSectionView
	SummaryMetrics                 []KPI
	EvidencePanels                 []EvidencePanelView
	ZoneFilter, ZoneFilterLabel    string
	ClearZone                      string
	AllSetURL                      string
	PhysicalPorts                  []PhysicalPort
	ViewMode                       string
	ViewModeLinks                  []NavItem
	RecordGroups                   []RecordGroup
	GroupSpan                      int // Name, Status and the section's columns
	LogCards                       *LogCardsView
}

// LogCardsView is the /logs window switch and the source cards that toggle the journal filter.
type LogCardsView struct {
	Window, Sources      string
	Priority             int
	Priorities           []LogPriority
	Windows              []NavItem
	Cards                []LogCard
	Images               []LogImage // running image first, then archived images
	Image                string     // label of the journal being read
	Clear, Note          string
	Pending              string // window label while its counts are scanned
	Scope                string
	Older, Newer, Latest string
}

// LogImage selects whose journal /logs reads; Name is "running" for the booted image.
type LogImage struct {
	Name, Title, Href string
	Current           bool
}

type LogPriority struct {
	Number                int
	Keyword, Label, Count string
	Exact                 string
	Href                  string
	Current, Included     bool
}

type LogCard struct {
	LogSource
	Label    string
	Href     string
	Selected bool
	Tone     string
	Counts   []LogPriority
}

type VisualMark struct{ Name, Value, Href string }
type ZoneSegment struct {
	Family, FamilyLabel, Label, Value, Action, Href string
}
type ZoneCell struct {
	Label    string
	Segments []ZoneSegment
}
type ZoneRow struct {
	Name  string
	Cells []ZoneCell
}

func zoneFamilyLabel(family string) string {
	switch family {
	case "ipv4":
		return "IPv4"
	case "ipv6":
		return "IPv6"
	default:
		return ""
	}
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
	for i := 0; i+1 < len(pairs); i += 2 {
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
		if path == page.Path {
			pairs = appendCLIScope(path, query, pairs)
		}
		if path == page.Path && query.Get("node") != "" && shared.Node != "" {
			pairs = append(pairs, "node", shared.Node)
		}
		if path == page.Path && page.LogSummary != nil {
			pairs = appendLogScope(pairs, page.LogSummary)
		}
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
	selectedTab := &page.Sections[0]
	v.SingleInterface = strings.HasPrefix(page.Path, "/interfaces/")
	if v.SingleInterface {
		v.TabID = selectedTab.ID
		v.addInterfaceSections(link)
	} else {
		if v.TabID == "" {
			v.TabID = selectedTab.ID
		}
		found := false
		for i := range page.Sections {
			if v.TabID == page.Sections[i].ID {
				selectedTab, found = &page.Sections[i], true
			}
		}
		if !found {
			if !shared.Live {
				return v, ErrNotFound
			}
			v.TabID = selectedTab.ID
		}
		for _, tab := range page.Sections {
			if !tab.Root {
				v.Tabs = append(v.Tabs, Tab{Title: tab.Title, Href: link(page.Path, "tab", tab.ID), Icon: subviewIcon(tab.ID), Current: v.TabID == tab.ID})
			}
		}
		if len(v.Tabs) > 1 || (len(v.Tabs) > 0 && len(v.Tabs) < len(page.Sections)) {
			v.CurrentView = selectedTab.Title
			if selectedTab.Root {
				v.CurrentView = strings.ToLower(page.Title)
			}
			v.Shell.placeSubviews(page.Path, link(page.Path), v.Tabs, selectedTab.Root)
		}
	}
	v.Columns = selectedTab.Columns
	v.TabNote = page.TabNotes[v.TabID]
	if page.LogSummary != nil && v.TabID == "journal" {
		v.LogCards = logCardsView(page.LogSummary, link, page.Path, query)
	}
	if page.Path == "/config" && v.TabID == "set" && shared.Node != "" {
		v.AllSetURL = viewURLMode(shared.Live, page.Path, scenario, rangeID, "tab", "set", "scoutTheme", theme)
	}
	var filteredRules []string
	if page.Path == "/firewall" && v.TabID == "rules" && query.Get("zone") != "" {
		v.ZoneFilter = query.Get("zone")
		for _, policy := range page.ZonePolicies {
			baseID := policy.From + "--" + policy.To
			if policy.Family != "" && v.ZoneFilter == baseID+"--"+policy.Family {
				filteredRules = policy.RuleIDs
				v.ZoneFilterLabel = policy.From + " → " + policy.To + " · " + zoneFamilyLabel(policy.Family)
				break
			}
			if v.ZoneFilter == baseID {
				filteredRules = append(filteredRules, policy.RuleIDs...)
				v.ZoneFilterLabel = policy.From + " → " + policy.To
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
	var records []Record
	if !v.SingleInterface {
		v.Close = link(page.Path, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "types", types, "ip", query.Get("ip"), "zone", v.ZoneFilter)
		records = selectedTab.Records
	}
	for _, record := range records {
		if record.ID == v.SelectedID {
			copy := record
			v.Selected = &copy
			if record.Related != "" {
				v.Related = link(record.Related)
			}
		}
		if record.matches(v.Query) && (types == "" || slices.Contains(v.SelectedCategories, record.Category)) &&
			(v.ZoneFilter == "" || slices.Contains(filteredRules, record.ID)) &&
			(page.Path != "/firewall" || v.TabID != "rules" || v.ZoneFilter != "" || record.Category != "zone-policy") {
			href := link(page.Path,
				"tab", v.TabID, "q", v.Query, "sort", v.Sort, "types", types, "zone", v.ZoneFilter, "sel", record.ID) + "#details"
			if (page.Path == "/interfaces" || page.Path == ContainersPath) && record.Related != "" {
				href = link(record.Related)
			}
			underlayLink := ""
			if record.UnderlayHref != "" {
				underlayLink = link(record.UnderlayHref)
			}
			countersHref := ""
			if page.Path == "/interfaces" && record.Related != "" {
				countersHref = link(record.Related) + "#counters"
			}
			txLine, txArea, rxLine, rxArea := btopLines(record.Spark, record.SparkTX)
			v.Records = append(v.Records, RecordView{Record: record, Href: href, SparkPath: sparkline(record.Spark), UnderlayLink: underlayLink, CountersHref: countersHref, TXLine: txLine, TXArea: txArea, RXLine: rxLine, RXArea: rxArea})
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
	grouped := page.Path == "/interfaces" && v.ViewMode == "hierarchy" ||
		page.Path != "/interfaces" && slices.ContainsFunc(v.Records, func(r RecordView) bool { return r.Group != "" })
	if grouped {
		v.GroupSpan = len(v.Columns) + 2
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
				idx = len(v.RecordGroups)
				groupIndex[g] = idx
				v.RecordGroups = append(v.RecordGroups, RecordGroup{Name: g, Hint: groupHints[g]})
			}
			v.RecordGroups[idx].Records = append(v.RecordGroups[idx].Records, rec)
		}
	}
	if v.SelectedID != "" && v.Selected == nil {
		return v, ErrNotFound
	}
	v.ShowNetMap = page.NetMap != nil && page.NetMapTab == v.TabID
	if page.ContainerMap != nil {
		m := *page.ContainerMap
		m.Nodes = slices.Clone(m.Nodes)
		for i := range m.Nodes {
			if m.Nodes[i].Kind == "container" {
				m.Nodes[i].Href = link(ContainerDetailPath(m.Nodes[i].Title))
			}
		}
		v.ContainerMap = &m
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
	if page.Path == "/settings" {
		if !shared.Live {
			for _, candidate := range []string{"normal", "warning", "unavailable"} {
				v.Options = append(v.Options, NavItem{Title: candidate + " scenario",
					Href: viewURLMode(shared.Live, page.Path, candidate, rangeID, "scoutTheme", theme), Current: scenario == candidate})
			}
		}
	}
	rangeChoices := []string{"1h", "6h", "24h", "7d"}
	if shared.Live {
		rangeChoices = []string{"live", "1h", "6h", "24h", "7d", "30d", "90d"}
	}
	if series := page.Series[v.TabID]; series != nil && ((series.Max > 0 && len(series.Points) > 1) || (shared.Live && series.Metric != "")) {
		chart := &SeriesView{Series: *series, Range: rangeID}
		if shared.Live && len(series.Ranges) > 0 {
			rangeChoices = series.Ranges
			if !slices.Contains(rangeChoices, rangeID) {
				chart.Range = rangeChoices[0]
			}
		}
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
		tab := v.TabID
		if v.SingleInterface {
			tab = ""
		}
		for _, option := range rangeChoices {
			label := option
			if option == "live" {
				label = "Live (5m)"
			}
			chart.Options = append(chart.Options, NavItem{Title: label,
				Href: viewURLMode(shared.Live, page.Path, scenario, option, "tab", tab, "q", v.Query, "sort", v.Sort, "sel", v.SelectedID, "scoutTheme", theme), Current: option == chart.Range})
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
				Href: viewURLMode(shared.Live, page.Path, scenario, option, "tab", v.TabID, "q", v.Query, "sort", v.Sort, "scoutTheme", theme), Current: option == rangeID})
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
	if page.Path == "/firewall" && v.TabID == "zones" && len(page.ZonePolicies) > 0 {
		v.ZoneNames = page.ZoneNames
		for _, source := range page.ZoneNames {
			hasSource := false
			row := ZoneRow{Name: source}
			for _, target := range page.ZoneNames {
				cell := ZoneCell{Label: source + " → " + target}
				var v4, v6, legacy *ZonePolicy
				for i := range page.ZonePolicies {
					p := &page.ZonePolicies[i]
					if p.From != source || p.To != target {
						continue
					}
					switch p.Family {
					case "ipv4":
						v4 = p
					case "ipv6":
						v6 = p
					default:
						legacy = p
					}
				}
				makeSeg := func(p *ZonePolicy) ZoneSegment {
					val := p.Action
					if len(p.RuleIDs) > 1 {
						val += fmt.Sprintf(" +%d", len(p.RuleIDs)-1)
					}
					id := source + "--" + target
					label := source + " → " + target + " · " + val
					famLabel := zoneFamilyLabel(p.Family)
					if p.Family != "" {
						id += "--" + p.Family
						label = source + " → " + target + " · " + famLabel + " " + val
					}
					return ZoneSegment{
						Family:      p.Family,
						FamilyLabel: famLabel,
						Label:       label,
						Value:       val,
						Action:      p.Action,
						Href:        link(page.Path, "tab", "rules", "zone", id) + "#firewall-rules",
					}
				}
				if v4 != nil || v6 != nil {
					hasSource = true
					if v4 != nil {
						cell.Segments = append(cell.Segments, makeSeg(v4))
					}
					if v6 != nil {
						cell.Segments = append(cell.Segments, makeSeg(v6))
					}
				} else if legacy != nil {
					hasSource = true
					cell.Segments = append(cell.Segments, makeSeg(legacy))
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

// appendLogScope keeps the /logs window and source filter on links that do not set them.
func appendLogScope(pairs []string, summary *LogSummary) []string {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i] == "tab" && pairs[i+1] == "events" {
			return pairs
		}
	}
	has := func(key string) bool {
		for i := 0; i+1 < len(pairs); i += 2 {
			if pairs[i] == key {
				return true
			}
		}
		return false
	}
	if !has("window") && summary.Query.Window != DefaultLogWindow {
		pairs = append(pairs, "window", summary.Query.Window)
	}
	if !has("image") {
		pairs = append(pairs, "image", summary.Query.Image)
	}
	if !has("sources") {
		pairs = append(pairs, "sources", strings.Join(summary.Query.Sources, ","))
	}
	if !has("priority") && summary.Query.Priority != 7 {
		pairs = append(pairs, "priority", strconv.Itoa(summary.Query.Priority))
	}
	if !has("older") && !has("newer") {
		pairs = append(pairs, "older", summary.Query.Older, "newer", summary.Query.Newer)
	}
	return pairs
}

// toggleLogSource adds or removes name from the selected sources. Firewall
// lines are read with a grep that would hide every source but kernel, so
// kernel-firewall pairs only with kernel and selecting either side of that
// boundary drops the other.
func toggleLogSource(selected []string, name string) []string {
	if slices.Contains(selected, name) {
		return slices.DeleteFunc(slices.Clone(selected), func(s string) bool { return s == name })
	}
	next := slices.Clone(selected)
	switch {
	case name == logs.KernelFirewallSource:
		next = slices.DeleteFunc(next, func(s string) bool { return s != vyexec.KernelIdentifier })
	case name != vyexec.KernelIdentifier && !slices.Contains(next, vyexec.KernelIdentifier):
		next = slices.DeleteFunc(next, func(s string) bool { return s == logs.KernelFirewallSource })
	}
	return append(next, name)
}

func logCardsView(summary *LogSummary, link func(string, ...string) string, path string, query url.Values) *LogCardsView {
	q := summary.Query
	out := &LogCardsView{Window: q.Window, Sources: strings.Join(q.Sources, ","), Priority: q.Priority, Note: summary.Note, Scope: summary.Scope}
	filter := func(pairs ...string) string {
		return link(path, append(pairs, "q", query.Get("q"), "sort", query.Get("sort"))...)
	}
	for i, priority := range logs.Priorities {
		value := strconv.Itoa(i)
		if i == len(logs.Priorities)-1 {
			value = ""
		}
		out.Priorities = append(out.Priorities, LogPriority{
			Number: i, Keyword: priority.Keyword, Label: priority.Label,
			Href: filter("priority", value, "older", ""), Current: i == q.Priority, Included: i <= q.Priority,
		})
	}
	for _, w := range LogWindows {
		out.Windows = append(out.Windows, NavItem{Title: w.Label, Href: filter("window", w.ID, "older", ""), Current: w.ID == q.Window})
		if summary.Pending && w.ID == q.Window {
			out.Pending = w.Label
		}
	}
	sources := slices.Clone(summary.Sources)
	for _, name := range q.Sources {
		if !slices.ContainsFunc(sources, func(s LogSource) bool { return s.Name == name }) {
			sources = append(sources, LogSource{SourceCounts: logs.SourceCounts{Name: name}, Selectable: true})
		}
	}
	for _, src := range sources {
		// Cards count only the levels the priority filter includes.
		for i := q.Priority + 1; i < len(src.Levels); i++ {
			src.Levels[i] = 0
		}
		card := LogCard{LogSource: src, Selected: slices.Contains(q.Sources, src.Name), Tone: "info"}
		if src.Total() == 0 && !card.Selected {
			continue
		}
		card.Tone, card.Counts = levelCounts(src.Levels, out.Priorities)
		if src.Selectable && (card.Selected || len(q.Sources) < MaxLogSources) {
			card.Href = filter("sources", strings.Join(toggleLogSource(q.Sources, src.Name), ","), "older", "")
		}
		out.Cards = append(out.Cards, card)
	}
	out.Image = "Running image"
	if len(summary.Images) > 0 || q.Image != "" {
		out.Images = append(out.Images, LogImage{Name: "running", Title: "Running image", Href: filter("image", "", "older", ""), Current: q.Image == ""})
		for _, image := range summary.Images {
			title := image.Name
			if !image.LastWrite.IsZero() {
				title += " · " + image.LastWrite.Format("Jan 2, 2006")
			}
			out.Images = append(out.Images, LogImage{Name: image.Name, Title: title, Href: filter("image", image.Name, "older", ""), Current: image.Name == q.Image})
		}
		if q.Image != "" {
			out.Image = q.Image
		}
	}
	if len(q.Sources) > 0 {
		out.Clear = filter("sources", "", "older", "")
	}
	if summary.Older != "" {
		out.Older = filter("older", summary.Older)
	}
	if summary.Newer != "" {
		out.Newer = filter("newer", summary.Newer)
	}
	if q.Older != "" || q.Newer != "" {
		out.Latest = filter("older", "")
	}
	return out
}

// levelCounts returns the tone and the non-zero compact counts of one card.
func levelCounts(levels [8]int, priorities []LogPriority) (string, []LogPriority) {
	tone := "info"
	switch {
	case levels[0]+levels[1]+levels[2]+levels[3] > 0:
		tone = "critical"
	case levels[4] > 0:
		tone = "warning"
	}
	var counts []LogPriority
	for i, n := range levels {
		if n > 0 {
			level := priorities[i]
			level.Count = compactCount(n)
			level.Exact = groupDigits(n)
			counts = append(counts, level)
		}
	}
	return tone, counts
}

// groupDigits renders n with thin-space thousands separators, e.g. 1 069 999.
// compactCount keeps card counts on one short line: 940, 9.4k, 294k, 1.3M.
func compactCount(n int) string {
	format := func(tenths int, unit string) string {
		if tenths%10 == 0 || tenths >= 1000 {
			return strconv.Itoa((tenths+5)/10) + unit
		}
		return strconv.Itoa(tenths/10) + "." + strconv.Itoa(tenths%10) + unit
	}
	switch {
	case n < 1000:
		return strconv.Itoa(n)
	case (n+500)/1000 < 1000:
		if tenths := (n + 50) / 100; tenths < 1000 {
			return format(tenths, "k")
		}
		return strconv.Itoa((n+500)/1000) + "k"
	}
	return format((n+50_000)/100_000, "M")
}

func groupDigits(n int) string {
	digits := strconv.Itoa(n)
	if n < 0 || len(digits) <= 3 {
		return digits
	}
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteString("\u2009")
		}
		b.WriteRune(c)
	}
	return b.String()
}

// CountNoun renders n with the singular or plural noun, e.g. "1 entry", "150 entries".
func CountNoun(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return groupDigits(n) + " " + plural
}
