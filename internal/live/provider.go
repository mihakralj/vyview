package live

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/mihakralj/vyview/internal/clients"
	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/containers"
	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/diag"
	vyexec "github.com/mihakralj/vyview/internal/exec"
	"github.com/mihakralj/vyview/internal/logs"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/release"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/routing"
	"github.com/mihakralj/vyview/internal/services"
	"github.com/mihakralj/vyview/internal/sse"
	"github.com/mihakralj/vyview/internal/system"
	"github.com/mihakralj/vyview/internal/vyosconfig"
	"github.com/mihakralj/vyview/internal/wan"
)

// Provider adapts live router telemetry from a ring.Store into the read-only
// demo.Provider, demo.MetaProvider, demo.StreamProvider, and demo.SeriesProvider contracts.
type Provider struct {
	store           *ring.Store
	hub             *sse.Hub
	SampleInterval  time.Duration
	Probe           *probe.Client
	Diag            *diag.Collector
	ConfigRoot      fs.FS
	JournalFn       func(ctx context.Context, lines int, rangeID string, sources ...string) (logs.Snapshot, error)
	JournalPageFn   func(context.Context, logs.PageQuery) (logs.Page, error)
	JournalCountFn  func(ctx context.Context, image, window string) (logs.Counts, error)
	JournalImagesFn func() []logs.Image
	RoutingFn       func(ctx context.Context) (routing.Snapshot, error)
	ServicesFn      func(ctx context.Context) services.Snapshot
	WAN             *wan.Service

	cacheMu          sync.Mutex
	sfGroup          singleflight.Group
	journalCache     map[string]cachedJournal
	journalPages     map[string]cachedJournalPage
	countCache       map[string]cachedCounts
	countScan        chan struct{}   // holds one token while a journal count scan runs
	countRunning     map[string]bool // image|window keys with a queued or running background scan
	configCache      vyosconfig.Snapshot
	configCachedAt   time.Time
	hasConfigCache   bool
	namesCache       clients.NameMap
	namesCachedAt    time.Time
	hasNamesCache    bool
	routingCache     routing.Snapshot
	routingCachedAt  time.Time
	hasRoutingCache  bool
	servicesCache    services.Snapshot
	servicesCachedAt time.Time
	hasServicesCache bool
	nftCache         probe.NftSnapshot
	nftCachedAt      time.Time
	hasNftCache      bool
	ctCache          probe.ConntrackSnapshot
	ctCachedAt       time.Time
	hasCTCache       bool
	qdiscCache       []probe.Qdisc
	qdiscCachedAt    time.Time
	hasQdiscCache    bool
	wgCache          probe.WGSnapshot
	wgCachedAt       time.Time
	hasWGCache       bool
	podCache         containers.Snapshot
	podCachedAt      time.Time
	counterPrev      map[string]counterSample
	addrSeen         map[string]seenAddr
	hasPodCache      bool
	dpCache          probe.DataplaneSnapshot
	dpCachedAt       time.Time
	hasDPCache       bool
	modCache         map[string]cachedModule
	poolConfig       string
	poolCachedAt     time.Time
	poolReadings     []services.DHCPPool
}

type cachedModule struct {
	info probe.ModuleInfo
	ok   bool
	at   time.Time
}

type cachedJournal struct {
	snap logs.Snapshot
	at   time.Time
}

func NewProvider(store *ring.Store) *Provider {
	return NewProviderWithHub(store, nil)
}

func NewProviderWithHub(store *ring.Store, hub *sse.Hub) *Provider {
	return &Provider{
		store:           store,
		hub:             hub,
		ConfigRoot:      os.DirFS("/"),
		JournalFn:       logs.CollectEvents,
		JournalPageFn:   logs.CollectPage,
		JournalCountFn:  logs.CountSources,
		JournalImagesFn: logs.ArchivedImages,
		RoutingFn:       routing.Collect,
		ServicesFn:      services.Collect,
		journalCache:    make(map[string]cachedJournal),
		countScan:       make(chan struct{}, 1),
	}
}

func (p *Provider) Subscribe() (<-chan struct{}, func()) {
	if p.hub == nil {
		ch := make(chan struct{})
		return ch, func() {}
	}
	return p.hub.Subscribe()
}

func (p *Provider) QuerySeries(_ context.Context, metric, rangeID string) (any, bool) {
	if metric == "wan:speedtest" {
		return p.store.SpeedtestSeries(rangeID), true
	}
	snap, hasSnap := p.store.Latest()
	if rangeID == "live" && !sensorMetricAvailable(metric, snap, hasSnap) {
		return nil, false
	}
	if metric == "diag:rtt" && p.Diag != nil {
		ts, gw, up, dns := p.Diag.QueryRTT()
		window := ring.RangeDuration(rangeID)
		// The collector keeps a short in-memory history; the chart still spans the selected range.
		since := float64(time.Now().Add(-window).Unix())
		first, _ := slices.BinarySearch(ts, since)
		ts, gw, up, dns = ts[first:], gw[first:], up[first:], dns[first:]
		return ring.ColumnarSeries{
			Metric:    "diag:rtt",
			Range:     rangeID,
			Unit:      "ms",
			Mode:      "line",
			WindowSec: int(window.Seconds()),
			Series: []ring.ColumnarMeta{
				{Label: "Gateway", Color: "--chart-1"},
				{Label: "Upstream", Color: "--chart-6"},
				{Label: "DNS", Color: "--chart-3"},
			},
			Timestamps: ts,
			Values:     [][]float64{gw, up, dns},
		}, true
	}
	return p.store.QueryColumnar(metric, rangeID)
}

func sensorMetricAvailable(metric string, snap ring.Snapshot, hasSnap bool) bool {
	switch metric {
	case "sys:cpu":
		return hasSnap && snap.HasCPU
	case "sys:power":
		return hasSnap && len(snap.System.PowerRails) > 0
	case "sys:temp":
		return hasSnap && len(snap.System.Thermals) > 0
	}
	if strings.HasPrefix(metric, "iface:") {
		if metric == "iface:all" {
			return hasSnap && snap.HasThroughput
		}
		return hasSnap && snap.Rates[strings.TrimPrefix(metric, "iface:")].HasRate
	}
	return true
}

func (p *Provider) LatestTick(_ context.Context) (any, bool) {
	tick, ok := p.store.LatestTick()
	if !ok {
		return nil, false
	}
	snap, hasSnap := p.store.Latest()
	for metric := range tick.Metrics {
		if !sensorMetricAvailable(metric, snap, hasSnap) {
			delete(tick.Metrics, metric)
		}
	}
	if p.Diag != nil {
		if vals, ok := p.Diag.LatestTickValues(); ok {
			tick.Metrics["diag:rtt"] = vals
		}
	}
	return tick, true
}

func (p *Provider) Meta(ctx context.Context) demo.ShellMeta {
	host := "vyos"
	snap, hasSnap := p.store.Latest()
	if hasSnap && snap.System.Hostname != "" {
		host = snap.System.Hostname
	}
	dp := p.dataplanePage(ctx, snap, hasSnap)
	hidden := map[string]bool{"/dataplane": len(dp.Sections) == 0}
	_, conntrack := p.loadConntrackCached(ctx)
	_, qos := p.loadQdiscsCached(ctx)
	wg, wireguard := p.loadWGCached(ctx)
	hidden["/conntrack"] = !conntrack
	hidden["/qos"] = !qos
	hidden["/vpn/wireguard"] = !wireguard || len(wg.Interfaces) == 0
	var config *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		config = cfg.Root
	}
	hidden["/nat"] = !conntrack && len(vyosconfig.ExtractNATRules(config)) == 0
	pod, podman := p.loadContainersCached(ctx)
	var podSnap *containers.Snapshot
	if podman {
		podSnap = &pod
	}
	hidden[demo.ContainersPath] = !demo.HasContainers(podSnap, config)
	zones, _ := vyosconfig.ExtractZones(config)
	_, flowtables, _ := vyosconfig.ExtractFirewall(config)
	ifaces := make(map[string]bool, len(snap.Interfaces.Interfaces))
	for _, iface := range snap.Interfaces.Interfaces {
		if !iface.KernelInternal {
			ifaces[iface.Name] = true
		}
	}
	return demo.ShellMeta{
		Config:     config,
		Interfaces: ifaces,
		RootSections: map[string][]demo.Section{
			"/config": configSections, "/logs": logSections, "/clients": hostSections,
			"/internet": wanSections(probeSections, hasSnap && pickWAN(snap.Interfaces) != nil),
			"/firewall": firewallSections(len(zones) > 0, len(flowtables) > 0, false),
			"/routing":  routingSections, "/services": serviceSections,
		},
		RuntimeRoots: map[string]bool{
			"interfaces": hasSnap && len(snap.Interfaces.Interfaces) > 0,
			"protocols":  hasSnap && snap.Interfaces.DefaultRoute != nil,
			"system":     hasSnap || !hidden["/dataplane"] || conntrack,
			"container":  podman && len(pod.Containers) > 0,
		},
		Live:        true,
		Hostname:    host,
		Footer:      fmt.Sprintf("vyview %s · Read-only live telemetry on %s", release.Version, host),
		HiddenPaths: hidden,
	}
}

func (p *Provider) Overview(ctx context.Context, rangeID, scenario string) (demo.Overview, error) {
	ranges := []demo.RangeOption{
		{ID: "live", Label: "Live (5m)", Selected: rangeID == "live"},
		{ID: "1h", Label: "1h", Selected: rangeID == "1h"},
		{ID: "24h", Label: "24h", Selected: rangeID == "24h"},
	}
	if rangeID == "6h" || rangeID == "7d" || rangeID == "30d" || rangeID == "90d" {
		ranges = append(ranges, demo.RangeOption{ID: rangeID, Label: rangeID, Selected: true})
	}
	rangeLabel := "Live (5m)"
	for _, r := range ranges {
		if r.Selected {
			rangeLabel = r.Label
			break
		}
	}

	snap, ok := p.store.Latest()
	interval := p.SampleInterval
	if interval <= 0 {
		interval = time.Second
	}
	// Evaluate snapshot staleness immediately before cached config/journal I/O
	// so a slow background command never falsely wipes a fresh live sample.
	stale := ok && time.Since(snap.Timestamp) > 2*interval
	o := demo.Overview{
		Scenario:     scenario,
		RangeID:      rangeID,
		RangeLabel:   rangeLabel,
		Ranges:       ranges,
		WANState:     "Unknown",
		ConfigState:  "Parity unknown",
		ConfigDetail: "The read-only collector can read saved configuration, but does not compare it with the running configuration.",
		RootDetails:  make(map[string]string),
		Verdict:      demo.Verdict{State: "Unknown", Status: "unknown", Detail: "Waiting for a current router sample."},
	}
	cfg, hasConfig := p.loadConfigCached()
	journal, hasJournal := p.loadJournalCached(ctx, "24h")
	o.Events = curatedEvents(cfg, journal, 5, time.Now().Add(-24*time.Hour))
	switch {
	case !hasConfig && !hasJournal:
		o.EventsEmpty = "Journal and commit history unavailable."
	case !hasConfig || !hasJournal:
		o.EventsEmpty = "No recent events in the available source · journal or commit history unavailable."
	default:
		o.EventsEmpty = "No events in the last 24 h."
		if len(o.Events) == 0 {
			if latest := curatedEvents(cfg, journal, 1, time.Time{}); len(latest) > 0 {
				o.EventsEmpty += " Most recent recorded event: " + latest[0].Time() + "."
			}
		}
	}
	counts, countErr, countPending := p.countsFor("", "24h")
	p.cacheMu.Lock()
	countRefreshing := p.countRunning["|24h"]
	p.cacheMu.Unlock()
	o.FirewallPending = countPending || countRefreshing
	if !o.FirewallPending {
		switch {
		case countErr != nil || counts.Partial:
			o.FirewallCountUnavailable = true
		default:
			hasKernel := false
			o.FirewallCount = "0"
			for _, source := range counts.Sources {
				if source.Name == vyexec.KernelIdentifier {
					hasKernel = true
				}
				if source.Name == logs.KernelFirewallSource {
					o.FirewallCount = formatCount(uint64(max(source.Total(), 0)))
				}
			}
			if counts.KernelSplit || !hasKernel {
				o.FirewallCountAvailable = true
			} else {
				o.FirewallCountUnavailable = true
			}
		}
	}
	o.Refreshed = demo.EvidenceTime(snap.Timestamp)
	if stale {
		snap = ring.Snapshot{}
	}
	o.PromptHost, o.Version, o.Kernel = snap.System.Hostname, snap.System.OSPrettyName, snap.System.Kernel
	if snap.System.UptimeSeconds != nil {
		o.Uptime = system.FormatUptime(*snap.System.UptimeSeconds)
	}
	// Only the interface named by the selected default route is WAN evidence.
	var wan *collect.Interface
	if dr := snap.Interfaces.DefaultRoute; dr != nil {
		o.WANGateway = dr.Gateway
		o.RootDetails["protocols"] = fmt.Sprintf("IPv%d default route · %s", dr.Family, dr.IfName)
		for i := range snap.Interfaces.Interfaces {
			if snap.Interfaces.Interfaces[i].Name == dr.IfName {
				wan = &snap.Interfaces.Interfaces[i]
				break
			}
		}
	}
	if wan != nil {
		o.WANName = wan.Name
		o.WANState = wan.State
		if addr := firstAddrOfScope(wan.Addresses, "IPv4"); addr != nil {
			o.WANAddress = addr.CIDR
			if strings.HasPrefix(addr.Meta, "DHCP · ") {
				o.WANLease = strings.TrimPrefix(addr.Meta, "DHCP · ")
			}
			if addr.Peer != "" && o.WANGateway == "" {
				o.WANGateway = strings.Split(addr.Peer, "/")[0]
			}
		} else if len(wan.Addresses) > 0 {
			o.WANAddress = wan.Addresses[0].CIDR
		} else {
			o.WANAddress = "Unassigned"
		}
		if v6 := firstAddrOfScope(wan.Addresses, "IPv6 GUA"); v6 != nil {
			o.WANPrefix = v6.CIDR
		} else if v6u := firstAddrOfScope(wan.Addresses, "IPv6 ULA"); v6u != nil {
			o.WANPrefix = v6u.CIDR
		}
		if snap.Interfaces.DefaultRoute != nil && snap.Interfaces.DefaultRoute.Gateway != "" {
			o.WANGateway = snap.Interfaces.DefaultRoute.Gateway
		}
		if r := snap.Rates[wan.Name]; r.HasRate && wan.LinkUp {
			o.WANRX, o.WANTX = formatRate(r.RxBps), formatRate(r.TxBps)
			o.HasThroughput = true
		}
	}

	// All non-kernel, non-loopback interfaces in router order (no 6-link truncation).
	for _, iface := range snap.Interfaces.Interfaces {
		if iface.KernelInternal || iface.Kind == "Loopback" {
			continue
		}
		rxStr, txStr := "", ""
		if r, ok := snap.Rates[iface.Name]; ok && r.HasRate && iface.LinkUp {
			rxStr = formatRate(r.RxBps)
			txStr = formatRate(r.TxBps)
		}
		desc := iface.Description
		if desc == "" {
			desc = iface.Kind
		}
		link := demo.Link{
			Name:        iface.Name,
			Description: desc,
			State:       iface.State,
			Speed:       formatSpeedShort(iface.SpeedMbps),
			RX:          rxStr,
			TX:          txStr,
			SL:          iface.SL, Parent: iface.Parent,
		}
		if len(iface.Addresses) > 0 {
			link.Address = iface.Addresses[0].CIDR
		}
		if iface.HasStats {
			link.Fault, _, _ = buildErrorNote(iface.Counters, snap.Rates[iface.Name])
		}
		o.Links = append(o.Links, link)
	}

	var d diag.Snapshot
	if p.Diag != nil {
		d = p.Diag.Latest()
	}
	overviewVerdict(&o, snap, d, time.Now())
	if stale && o.Verdict.State == "Unknown" {
		o.Verdict.Detail = "Router sample is stale. Current interface and resource readings are unavailable."
	}
	if hasConfig && cfg.Root != nil {
		p.overviewConfigured(ctx, &o, cfg, snap)
	}
	p.overviewHosts(ctx, snap, &o)
	o.Clusters = p.overviewClusters(ctx, &o, snap, ok && !stale, wan, d, cfg)
	overviewTop(&o, snap, ok && !stale)
	return o, nil
}

func overviewChild(n *vyosconfig.Node, name string) *vyosconfig.Node {
	if n != nil {
		for _, c := range n.Children {
			if c.Name == name {
				return c
			}
		}
	}
	return nil
}

func (p *Provider) overviewConfigured(ctx context.Context, o *demo.Overview, cfg vyosconfig.Snapshot, snap ring.Snapshot) {
	for _, root := range cfg.Root.Children {
		if !root.Block || root.Redacted {
			continue
		}
		switch root.Name {
		case "service":
			p.overviewServices(ctx, o, cfg, root)
		case "high-availability":
			var groups []string
			for _, g := range services.CollectVRRP(cfg.Root, snap.Interfaces.Interfaces) {
				// A locally bound VIP is observable; absence alone is not a BACKUP role.
				if g.State == "MASTER" {
					groups = append(groups, g.Name+": local VIP")
				}
			}
			if len(groups) > 0 {
				o.HA = strings.Join(groups, ", ")
				o.RootDetails[root.Name] = o.HA
			}
		case "firewall":
			if o.FirewallCountAvailable {
				o.RootDetails[root.Name] = o.FirewallCount + " firewall packet logs · last 24 h"
			}
		case "protocols":
			if overviewChild(root, "bgp") != nil || overviewChild(root, "bfd") != nil {
				if s, found := p.loadRoutingCached(ctx); found && len(s.Neighbors) > 0 {
					up := 0
					for _, n := range s.Neighbors {
						if strings.EqualFold(n.State, "established") || strings.EqualFold(n.State, "up") {
							up++
						}
					}
					o.RootDetails[root.Name] = fmt.Sprintf("%d of %d observed BGP/BFD peers established or up", up, len(s.Neighbors))
				}
			}
		}
	}
}

func (p *Provider) overviewServices(ctx context.Context, o *demo.Overview, cfg vyosconfig.Snapshot, svc *vyosconfig.Node) {
	dhcp := overviewChild(svc, "dhcp-server")
	checks := []struct {
		node *vyosconfig.Node
		unit string
	}{
		{dhcp, "Kea DHCPv4"}, {overviewChild(svc, "dhcpv6-server"), "Kea DHCPv6"},
		{overviewChild(overviewChild(svc, "dns"), "forwarding"), "PowerDNS Recursor"},
		{overviewChild(svc, "ntp"), "Chrony NTP"},
	}
	var evidence []string
	var current *services.Snapshot
	missing := false
	failure := func(text, object string, t time.Time) {
		if o.Verdict.State != "Down" {
			o.Verdict.State, o.Verdict.Status = "Degraded", "warning"
		}
		o.Verdict.Detail = "Current evidence requires attention."
		if len(o.Verdict.Reasons) < 3 {
			o.Verdict.Reasons = append(o.Verdict.Reasons, demo.VerdictReason{Text: text, Object: object, Path: "/services", Observed: demo.EvidenceTime(t)})
		}
	}
	for _, check := range checks {
		if check.node == nil || overviewChild(check.node, "disable") != nil {
			continue
		}
		if current == nil {
			s := p.loadServicesCached(ctx)
			current = &s
		}
		seen := false
		for _, unit := range current.Units {
			if unit.DisplayName != check.unit {
				continue
			}
			seen = true
			evidence = append(evidence, unit.Unit+": "+unit.Active)
			if unit.Active == "failed" {
				p.cacheMu.Lock()
				observed := p.servicesCachedAt
				p.cacheMu.Unlock()
				failure("Configured service unit failed: "+unit.Unit, "service "+check.node.Name, observed)
			} else if unit.Active != "active" {
				missing = true
			}
		}
		if !seen {
			missing = true
		}
	}
	if dhcp != nil && overviewChild(dhcp, "disable") == nil {
		pools, at := p.overviewPools(cfg, dhcp)
		if len(pools) == 0 {
			missing = true
		}
		for _, pool := range pools {
			label := fmt.Sprintf("%s DHCP pool %.1f%% (%d / %d)", pool.Network, pool.UtilizationPct, pool.ActiveLeases, pool.Capacity)
			if pool.UtilizationPct > 90 {
				failure(label, "service dhcp-server "+pool.Subnet, at)
			}
			evidence = append(evidence, label)
		}
	}
	if len(evidence) > 0 {
		o.RootDetails["service"] = strings.Join(evidence, " · ")
	}
	if missing && o.Verdict.State == "Healthy" {
		o.Verdict = demo.Verdict{State: "Unknown", Status: "unknown", Detail: "WAN checks passed; configured service evidence is incomplete."}
	}
}

// CollectDHCPPools also estimates capacity from subnet size and cannot distinguish
// an empty lease database from a missing one. Neither is measured pool occupancy.
func (p *Provider) overviewPools(cfg vyosconfig.Snapshot, dhcp *vyosconfig.Node) ([]services.DHCPPool, time.Time) {
	p.cacheMu.Lock()
	if cfg.SetBlock == p.poolConfig && time.Since(p.poolCachedAt) < 30*time.Second {
		pools, at := p.poolReadings, p.poolCachedAt
		p.cacheMu.Unlock()
		return pools, at
	}
	p.cacheMu.Unlock()
	measured := map[string]bool{}
	for _, nw := range dhcp.Children {
		for _, sub := range nw.Children {
			cidr, ok := strings.CutPrefix(sub.Name, "subnet ")
			if !ok {
				continue
			}
			var valid bool
			for _, r := range sub.Children {
				if !strings.HasPrefix(r.Name, "range ") {
					continue
				}
				start, stop := overviewChild(r, "start"), overviewChild(r, "stop")
				if start == nil || stop == nil {
					valid = false
					break
				}
				lo, e1 := netip.ParseAddr(start.Value)
				hi, e2 := netip.ParseAddr(stop.Value)
				if e1 != nil || e2 != nil || !lo.Is4() || !hi.Is4() || lo.Compare(hi) > 0 {
					valid = false
					break
				}
				valid = true
			}
			measured[strings.TrimPrefix(nw.Name, "shared-network-name ")+" "+cidr] = valid
		}
	}
	now := time.Now()
	var result []services.DHCPPool
	for _, pool := range services.CollectDHCPPools(p.ConfigRoot, cfg.Root, now.Unix()) {
		if measured[pool.Network+" "+pool.Subnet] && pool.ActiveLeases > 0 && pool.Capacity > 0 {
			result = append(result, pool)
		}
	}
	p.cacheMu.Lock()
	p.poolReadings, p.poolConfig, p.poolCachedAt = result, cfg.SetBlock, now
	p.cacheMu.Unlock()
	return result, now
}

func overviewVerdict(o *demo.Overview, snap ring.Snapshot, d diag.Snapshot, now time.Time) {
	v := demo.Verdict{State: "Unknown", Status: "unknown", Detail: "Current WAN, gateway, upstream and DNS evidence is needed."}
	o.CheckState = "Not run"
	var missingChecks []string
	var unknownDetail string
	reason := func(text, object, path string, at time.Time) {
		if len(v.Reasons) < 3 {
			v.Reasons = append(v.Reasons, demo.VerdictReason{Text: text, Object: object, Path: path, Observed: demo.EvidenceTime(at)})
		}
	}
	if d.HasRun && !d.Timestamp.IsZero() && now.Sub(d.Timestamp) <= 30*time.Second {
		o.CheckState = "Checked " + demo.EvidenceTime(d.Timestamp)
		gw, up, dns := d.Gateway, d.Upstream, d.DNS
		if gw.Target != o.WANGateway || o.WANGateway == "" {
			gw.HasData = false
		}
		for _, check := range []struct {
			name string
			got  diag.ProbeResult
		}{{"gateway", gw}, {"upstream", up}, {"DNS", dns}} {
			if !check.got.HasData {
				missingChecks = append(missingChecks, check.name)
			}
		}
		checkLevel := func(pr diag.ProbeResult) int {
			if !pr.HasData {
				return -1
			}
			if !pr.Reachable || (pr.LossMeasured && pr.LossPct >= 20) || pr.AvgMS >= 500 {
				return 2
			}
			if (pr.LossMeasured && pr.LossPct >= 10) || pr.AvgMS >= 200 {
				return 1
			}
			return 0
		}
		for _, c := range []struct {
			name string
			pr   diag.ProbeResult
		}{{"Gateway", gw}, {"Upstream", up}, {"DNS", dns}} {
			r := c.pr
			if !r.HasData {
				continue
			}
			value := "Unreachable"
			if r.Reachable {
				value = fmt.Sprintf("%.1f ms", r.AvgMS)
			}
			detail := strings.TrimSpace(r.Target + " · " + r.Method)
			if r.LossMeasured {
				detail += fmt.Sprintf(" · %.0f%% loss", r.LossPct)
			}
			o.WANChecks = append(o.WANChecks, demo.KPI{Name: c.name, Value: value, Detail: detail})
		}
		gl, ul := checkLevel(gw), checkLevel(up)
		if gl >= 1 || ul >= 1 {
			unknownDetail = "One reachability check crossed its threshold; a second independent check is needed to classify WAN health."
		}
		if gl >= 1 && ul >= 1 && gw.Target != up.Target {
			v.State, v.Status = "Degraded", "warning"
			if gl == 2 && ul == 2 {
				v.State, v.Status = "Down", "critical"
			}
			reason("Gateway and upstream reachability checks crossed their thresholds.", gw.Target+" / "+up.Target, "/diagnostics", d.Timestamp)
		} else if gl >= 1 && ul >= 1 {
			unknownDetail = "Gateway and upstream checks target the same address; independent reachability evidence is missing."
		}
		if dns.HasData && !dns.Reachable {
			if v.State != "Down" {
				v.State, v.Status = "Degraded", "warning"
			}
			reason("The scheduled DNS lookup failed.", dns.Target, "/diagnostics", d.Timestamp)
		}
		if gl == 0 && ul == 0 && gw.Target != up.Target && dns.HasData && dns.Reachable && o.WANState == "Up" {
			v = demo.Verdict{State: "Healthy", Status: "ok", Detail: "WAN link, gateway, upstream and DNS checks passed."}
		}
	} else if d.HasRun {
		o.CheckState = "Scheduled results stale"
	}
	if o.WANState == "Down" {
		if v.State != "Down" {
			v.State, v.Status = "Degraded", "warning"
		}
		reason("The default-route interface reports link down.", o.WANName, "/interfaces", snap.Timestamp)
	}
	if ct := snap.System.Conntrack; ct != nil && ct.Max > 0 {
		pct := 100 * float64(ct.Count) / float64(ct.Max)
		if pct > 90 {
			if v.State != "Down" {
				v.State, v.Status = "Degraded", "warning"
			}
			reason(fmt.Sprintf("Conntrack is %.1f%% full (%d / %d).", pct, ct.Count, ct.Max), "system conntrack", "/system", snap.Timestamp)
		}
	}
	if len(v.Reasons) > 0 {
		v.Detail = "Current evidence requires attention."
	}
	if v.State == "Unknown" && len(v.Reasons) == 0 {
		observed := d.Timestamp
		switch {
		case !d.HasRun:
			v.Detail = "No scheduled WAN checks have run yet."
		case d.Timestamp.IsZero() || now.Sub(d.Timestamp) > 30*time.Second:
			v.Detail = "The latest scheduled WAN checks are stale; waiting for fresh results."
		case len(missingChecks) > 0:
			v.Detail = "Missing current " + strings.Join(missingChecks, ", ") + " evidence."
		case unknownDetail != "":
			v.Detail = unknownDetail
		case o.WANName == "":
			v.Detail = "No current default-route interface is available to verify WAN health."
		case o.WANState == "" || o.WANState == "Unknown":
			v.Detail = "WAN interface link state is not available from the current sample."
		default:
			v.Detail = "The available WAN checks do not yet establish a healthy or failed state."
		}
		reason(v.Detail, "WAN diagnostics", "/diagnostics", observed)
	}
	o.Verdict = v
}

func (p *Provider) Page(ctx context.Context, path, rangeID, _ string) (demo.Page, error) {
	snap, hasSnap := p.store.Latest()

	switch {
	case path == "/interfaces":
		return p.interfacesPage(snap, hasSnap), nil
	case strings.HasPrefix(path, "/interfaces/"):
		name := strings.TrimPrefix(path, "/interfaces/")
		return p.interfaceDetailPage(ctx, name, rangeID, snap, hasSnap)
	case path == "/system":
		return p.systemPage(rangeID, snap, hasSnap), nil
	case path == "/health":
		return p.healthPage(snap, hasSnap), nil
	case path == "/config":
		return p.configPage(), nil
	case path == "/logs":
		timeline, available := p.loadJournalCached(ctx, "24h")
		cfg, _ := p.loadConfigCached()
		return journalView(timeline, available, timeline, cfg), nil
	case path == "/routing":
		return p.routingPage(ctx), nil
	case path == "/clients":
		return p.clientsPage(ctx, snap, hasSnap), nil
	case path == "/topology":
		return p.topologyPage(ctx, snap, hasSnap), nil
	case path == "/services":
		return p.servicesPage(ctx, snap, hasSnap), nil
	case path == demo.ContainersPath:
		return p.containersPage(ctx)
	case strings.HasPrefix(path, demo.ContainersPath+"/"):
		return p.containerDetailPage(ctx, strings.TrimPrefix(path, demo.ContainersPath+"/"))
	case path == "/firewall":
		return p.firewallPage(ctx), nil
	case path == "/conntrack":
		if _, ok := p.loadConntrackCached(ctx); !ok {
			return demo.Page{}, demo.ErrNotFound
		}
		return p.conntrackPage(ctx), nil
	case path == "/nat":
		rules := p.natRules()
		ct, ok := p.loadConntrackCached(ctx)
		if !ok && len(rules) == 0 {
			return demo.Page{}, demo.ErrNotFound
		}
		return natView(ct, ok, rules), nil
	case path == "/qos":
		if _, ok := p.loadQdiscsCached(ctx); !ok {
			return demo.Page{}, demo.ErrNotFound
		}
		return p.qosPage(ctx), nil
	case path == "/vpn/wireguard":
		if wg, ok := p.loadWGCached(ctx); !ok || len(wg.Interfaces) == 0 {
			return demo.Page{}, demo.ErrNotFound
		}
		return p.wireguardPage(ctx), nil
	case path == "/dataplane":
		page := p.dataplanePage(ctx, snap, hasSnap)
		if len(page.Sections) == 0 {
			return demo.Page{}, demo.ErrNotFound
		}
		return page, nil
	case path == "/diagnostics":
		return p.diagnosticsPage(rangeID, snap, hasSnap), nil
	case path == "/internet":
		page := p.diagnosticsPage(rangeID, snap, hasSnap)
		page.Path, page.Title = path, "WAN"
		page.Description = "Default-route uplink and scheduled gateway, DNS, and upstream checks."
		page.Source = "Kernel default route and link counters; scheduled probes"
		wan := pickWAN(snap.Interfaces)
		page.Sections = wanSections(page.Sections, hasSnap && wan != nil)
		if hasSnap && wan != nil {
			rx, tx := "Collecting…", "Collecting…"
			if r := snap.Rates[wan.Name]; r.HasRate {
				rx, tx = formatRate(r.RxBps), formatRate(r.TxBps)
			}
			page.Sections[len(page.Sections)-1].Records = []demo.Record{
				{ID: "uplink", Name: wan.Name, Status: wan.State, Detail: "Kernel default-route interface.", Related: "/interfaces/" + url.PathEscape(wan.Name), Values: []string{rx, tx}},
			}
		}
		bandwidth, note := p.bandwidthTab()
		page.Sections[1] = bandwidth
		page.TabNotes = map[string]string{"bandwidth": note}
		if p.speedStatus().Enabled {
			page.Series = map[string]*demo.Series{"bandwidth": {Title: "Speed tests", Unit: "bps",
				Metric: "wan:speedtest", Mode: "speed", Ranges: []string{"24h", "7d", "30d", "90d"}}}
		}
		page.Vitals = demo.WANVitalsPlaceholder(p.vitalsFromMemory(snap.Interfaces, hasSnap)...)
		return page, nil
	case path == "/settings":
		return demo.Page{
			Path:        "/settings",
			Title:       "Settings",
			Description: "Appearance preferences for this browser view.",
			Source:      "Local preferences",
			Sections:    []demo.Section{{ID: "display", Title: "Display"}},
			DataStore:   p.dataStore(),
		}, nil
	default:
		return demo.Page{}, demo.ErrNotFound
	}
}

func (p *Provider) interfacesPage(snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/interfaces",
		Title:       "Interfaces",
		Description: "Live kernel link inventory, addresses, and throughput.",
		Source:      "Linux Netlink & /sys/class/net",
		Sections: []demo.Section{
			{
				ID:      "links",
				Title:   "All interfaces",
				Columns: []string{"Addresses", "VRF", "Link", "Throughput (1h)"},
			},
		},
	}
	if !hasSnap {
		return page
	}

	page.PhysicalPorts = portTiles(snap)

	records := make([]demo.Record, 0, len(snap.Interfaces.Interfaces))
	for i, iface := range snap.Interfaces.Interfaces {
		if iface.KernelInternal {
			continue
		}
		addrs := make([]demo.InterfaceAddress, len(iface.Addresses))
		addrParts := make([]string, len(iface.Addresses))
		for idx, a := range iface.Addresses {
			addrs[idx] = demo.InterfaceAddress{
				CIDR:  a.CIDR,
				Scope: a.Scope,
				Peer:  a.Peer,
				Meta:  a.Meta,
			}
			if a.Peer != "" {
				addrParts[idx] = a.CIDR + " ↔ " + a.Peer
			} else {
				addrParts[idx] = a.CIDR
			}
		}
		addrSummary := "—"
		if len(addrParts) > 0 {
			addrSummary = strings.Join(addrParts, " · ")
		}

		linkDesc := formatLinkSummary(iface)
		rxLabel, txLabel := "—", "—"
		tpSummary := "—"
		var sparkRX, sparkTX []int
		var errNote string
		var errs, drops int

		if r, ok := snap.Rates[iface.Name]; ok && r.HasRate && iface.LinkUp && iface.Kind != "Loopback" {
			rxLabel = formatRate(r.RxBps)
			txLabel = formatRate(r.TxBps)
			tpSummary = rxLabel + " / " + txLabel
			sparkRX, sparkTX = p.store.InterfaceSpark(iface.Name, 20)
			if len(sparkRX) == 0 {
				sparkRX, sparkTX = []int{0}, []int{0}
			}
			errNote, errs, drops = buildErrorNote(iface.Counters, r)
		} else if iface.LinkUp && iface.Kind != "Loopback" {
			errNote, errs, drops = buildErrorNote(iface.Counters, ring.InterfaceRates{})
		}

		desc := iface.Description
		if desc == "" {
			if iface.Parent != "" {
				desc = "Over " + iface.Parent
			} else if iface.AltName != "" {
				desc = "altname " + iface.AltName
			} else {
				desc = iface.Kind
			}
		}

		prefix := ""
		if iface.Depth > 0 {
			prefix = "└─"
		}
		rec := demo.Record{
			ID:         iface.Name,
			Name:       iface.Name,
			Status:     iface.State,
			Detail:     desc,
			Related:    "/interfaces/" + iface.Name,
			Values:     []string{addrSummary, iface.VRF, linkDesc, tpSummary},
			Category:   iface.Kind,
			Icon:       interfaceIcon(iface.Kind),
			Color:      i%16 + 1,
			Errors:     errs,
			Drops:      drops,
			ErrorNote:  errNote,
			AltName:    iface.AltName,
			Group:      iface.Group,
			Parent:     iface.Parent,
			Depth:      iface.Depth,
			TreePrefix: prefix,
			SL:         iface.SL,
			MAC:        iface.MAC,
			VRF:        iface.VRF,
			MTU:        fmt.Sprintf("%d", iface.MTU),
			Addresses:  addrs,
			RXLabel:    rxLabel,
			TXLabel:    txLabel,
			Spark:      sparkRX,
			SparkTX:    sparkTX,
		}
		records = append(records, rec)
	}
	page.Sections[0].Records = records
	return page
}

func (p *Provider) interfaceDetailPage(ctx context.Context, name, rangeID string, snap ring.Snapshot, hasSnap bool) (demo.Page, error) {
	if !hasSnap {
		return demo.Page{}, demo.ErrNotFound
	}
	var target *collect.Interface
	for i := range snap.Interfaces.Interfaces {
		if snap.Interfaces.Interfaces[i].Name == name {
			target = &snap.Interfaces.Interfaces[i]
			break
		}
	}
	if target == nil {
		return demo.Page{}, demo.ErrNotFound
	}

	rates := snap.Rates[target.Name]
	rxVal, txVal, rxPkts, txPkts := "—", "—", "—", "—"
	if rates.HasRate && target.LinkUp {
		rxVal = formatRate(rates.RxBps)
		txVal = formatRate(rates.TxBps)
		rxPkts = formatPps(rates.RxPps)
		txPkts = formatPps(rates.TxPps)
	}

	descParts := []string{}
	if target.Description != "" {
		descParts = append(descParts, target.Description)
	}
	descParts = append(descParts, target.Kind, "VRF "+target.VRF)
	if target.AltName != "" {
		descParts = append(descParts, "altname "+target.AltName)
	}
	if target.Parent != "" {
		descParts = append(descParts, "parent "+target.Parent)
	}

	totalErr := target.Counters.RxErrors + target.Counters.TxErrors
	totalDrop := target.Counters.RxDropped + target.Counters.TxDropped
	errStatus := "ok"
	if totalErr > 0 {
		errStatus = "warning"
	}
	dropStatus := "ok"
	if rates.RxDropWin+rates.TxDropWin > 0 {
		dropStatus = "warning"
	}

	detail := &demo.InterfaceDetail{
		State:  target.State + " (" + target.SL + ")",
		Mode:   formatLinkSummary(*target),
		Driver: target.Driver,
		MAC:    target.MAC,
		Metrics: []demo.KPI{
			{Name: "RX", Value: rxVal, Detail: rxPkts + " packets", Status: "ok"},
			{Name: "TX", Value: txVal, Detail: txPkts + " packets", Status: "ok"},
			{Name: "MTU", Value: fmt.Sprintf("%d", target.MTU), Detail: "VRF " + target.VRF, Status: "ok"},
			{Name: "Errors", Value: fmt.Sprintf("%d", totalErr), Detail: fmt.Sprintf("RX %d · TX %d (boot)", target.Counters.RxErrors, target.Counters.TxErrors), Status: errStatus},
			{Name: "Drops", Value: fmt.Sprintf("%d", totalDrop), Detail: fmt.Sprintf("RX %d · TX %d (boot)", target.Counters.RxDropped, target.Counters.TxDropped), Status: dropStatus},
		},
	}
	if !rates.HasRate || !target.HasStats {
		detail.Metrics = detail.Metrics[2:]
	}
	if !target.HasStats {
		detail.Metrics = detail.Metrics[:1]
	}
	if target.HasCarrierChanges {
		detail.Metrics = append(detail.Metrics, demo.KPI{
			Name: "Carrier changes", Value: fmt.Sprintf("%d", target.CarrierChanges), Detail: "link state transitions", Status: "ok",
		})
	}

	addrRecords := make([]demo.Record, 0, len(target.Addresses))
	for i, a := range target.Addresses {
		val := a.CIDR
		if a.Peer != "" {
			val += " ↔ " + a.Peer
		}
		scope := a.Scope
		if a.Meta != "" {
			scope += " · " + a.Meta
		}
		addrRecords = append(addrRecords, demo.Record{
			ID:      fmt.Sprintf("addr-%d", i),
			Name:    a.Scope,
			Status:  target.State,
			Detail:  fmt.Sprintf("Active %s address on %s.", scope, target.Name),
			Related: "/interfaces",
			Values:  []string{val, scope},
		})
	}
	if len(addrRecords) == 0 {
		addrRecords = append(addrRecords, demo.Record{
			ID: "addr-none", Name: "No addresses", Status: target.State,
			Detail: "No IPv4 or IPv6 addresses assigned.", Values: []string{"—", "Unassigned"},
		})
	}

	counterRecords := []demo.Record{
		{ID: "rx-bytes", Name: "rx_bytes", Status: "OK", Detail: "Total received bytes since boot.", Values: []string{formatBytes(target.Counters.RxBytes), rxVal}},
		{ID: "tx-bytes", Name: "tx_bytes", Status: "OK", Detail: "Total transmitted bytes since boot.", Values: []string{formatBytes(target.Counters.TxBytes), txVal}},
		{ID: "rx-packets", Name: "rx_packets", Status: "OK", Detail: "Total received packets since boot.", Values: []string{formatCount(target.Counters.RxPackets), rxPkts}},
		{ID: "tx-packets", Name: "tx_packets", Status: "OK", Detail: "Total transmitted packets since boot.", Values: []string{formatCount(target.Counters.TxPackets), txPkts}},
		{ID: "rx-errors", Name: "rx_errors", Status: statusForNonZero(target.Counters.RxErrors), Detail: fmt.Sprintf("CRC %d · FIFO %d.", target.Counters.RxCRCErr, target.Counters.RxFifoErr), Values: []string{formatCount(target.Counters.RxErrors), fmt.Sprintf("+%d in window", rates.RxErrWin)}},
		{ID: "tx-errors", Name: "tx_errors", Status: statusForNonZero(target.Counters.TxErrors), Detail: fmt.Sprintf("Collisions %d.", target.Counters.Collisions), Values: []string{formatCount(target.Counters.TxErrors), fmt.Sprintf("+%d in window", rates.TxErrWin)}},
		{ID: "rx-dropped", Name: "rx_dropped", Status: statusForNonZero(rates.RxDropWin), Detail: "Received packets dropped by kernel/driver.", Values: []string{formatCount(target.Counters.RxDropped), fmt.Sprintf("+%d in window", rates.RxDropWin)}},
		{ID: "tx-dropped", Name: "tx_dropped", Status: statusForNonZero(rates.TxDropWin), Detail: "Transmitted packets dropped by kernel/driver.", Values: []string{formatCount(target.Counters.TxDropped), fmt.Sprintf("+%d in window", rates.TxDropWin)}},
	}

	page := demo.Page{
		Path:            "/interfaces/" + target.Name,
		Title:           target.Name,
		Description:     strings.Join(descParts, " · "),
		Source:          "Linux Netlink & /sys/class/net",
		InterfaceDetail: detail,
		Sections: []demo.Section{
			{
				ID: "overview", Title: "Overview", Columns: []string{"RX", "TX", "Link", "MTU", "VRF"},
				Records: []demo.Record{{
					ID: "rate", Name: "Live snapshot", Status: target.State + " (" + target.SL + ")",
					Detail: strings.Join(descParts, " · "), Related: "/interfaces",
					Values: []string{rxVal, txVal, formatLinkSummary(*target), fmt.Sprintf("%d", target.MTU), target.VRF},
				}},
			},
			{ID: "counters", Title: "Counters", Columns: []string{"Total", "Rate / Window"}, Records: counterRecords},
			{ID: "addresses", Title: "Addresses", Columns: []string{"Address", "Scope"}, Records: addrRecords},
		},
	}
	if !target.HasStats {
		page.Sections = append(page.Sections[:1], page.Sections[2:]...)
	}

	// Enrich physical Ethernet/SFP+ interfaces with live transceiver / DOM data from vyview-probe.
	if target.Kind == "Ethernet" && target.Depth == 0 {
		if mod, ok := p.loadModuleCached(ctx, target.Name); ok && (mod.PartNumber != "" || mod.Vendor != "" || mod.HasDOM) {
			var modRecs []demo.Record
			if mod.Vendor != "" || mod.PartNumber != "" {
				modRecs = append(modRecs, demo.Record{
					ID: "mod-id", Name: "Transceiver", Status: "Present",
					Detail: strings.TrimSpace(mod.Vendor + " " + mod.PartNumber),
					Values: []string{strings.TrimSpace(mod.Vendor + " " + mod.PartNumber), mod.Connector},
				})
			}
			if mod.Transceiver != "" || mod.Length != "" {
				modRecs = append(modRecs, demo.Record{
					ID: "mod-type", Name: "Media / Cable", Status: "OK",
					Detail: mod.Transceiver + " · " + mod.Length,
					Values: []string{mod.Transceiver, mod.Length},
				})
			}
			for _, reading := range []struct {
				id, name, format string
				value            *float64
			}{
				{"dom-rx", "RX optical power", "%.2f dBm", mod.RxPowerDBm},
				{"dom-tx", "TX optical power", "%.2f dBm", mod.TxPowerDBm},
				{"dom-temp", "Module temperature", "%.1f °C", mod.TempC},
				{"dom-voltage", "Module supply", "%.2f V", mod.VoltageV},
				{"dom-bias", "Laser bias", "%.1f mA", mod.BiasMA},
			} {
				if reading.value != nil {
					modRecs = append(modRecs, demo.Record{
						ID: reading.id, Name: reading.name, Status: "Measured",
						Detail: "Transceiver DOM reading; alarm thresholds not collected.",
						Values: []string{fmt.Sprintf(reading.format, *reading.value), "DOM"},
					})
				}
			}
			if len(modRecs) > 0 {
				page.Sections = append(page.Sections, demo.Section{
					ID: "optics", Title: "Transceiver", Columns: []string{"Value", "Detail"}, Records: modRecs,
				})
			}
		}
	}

	if !target.HasStats || !rates.HasRate {
		return page, nil
	}
	if pts := p.store.InterfaceSeriesRange(target.Name, rangeID, 12); len(pts) >= 2 {
		maxBps := 0.0
		for _, pt := range pts {
			maxBps = math.Max(maxBps, math.Max(pt.RxBps, pt.TxBps))
		}
		scale, unit := 1_000_000.0, "Mb/s"
		if maxBps < 1_000_000 {
			scale, unit = 1_000.0, "kb/s"
		}
		rxS := make([]int, len(pts))
		txS := make([]int, len(pts))
		peak := 1
		for i, pt := range pts {
			rxS[i] = int(math.Round(pt.RxBps / scale))
			txS[i] = int(math.Round(pt.TxBps / scale))
			peak = max(peak, rxS[i], txS[i])
		}
		page.Series = map[string]*demo.Series{
			"overview": {
				Title:  "Throughput · TX above / RX below",
				Unit:   unit,
				Max:    niceCeiling(peak),
				Points: rxS,
				TX:     txS,
				Metric: "iface:" + target.Name,
				Mode:   "btop",
			},
		}
	} else {
		page.Series = map[string]*demo.Series{
			"overview": {
				Title:  "Throughput · TX above / RX below",
				Unit:   "bps",
				Metric: "iface:" + target.Name,
				Mode:   "btop",
			},
		}
	}
	return page, nil
}

func (p *Provider) systemPage(rangeID string, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/system",
		Title:       "System",
		Description: "Live CPU, memory, thermal, storage wear, and OS telemetry.",
		Source:      "/proc & /sys",
		Sections: []demo.Section{
			{ID: "resources", Title: "Resources", Columns: []string{"Reading", "Detail"}},
			{ID: "storage", Title: "Storage & images", Columns: []string{"Reading", "Detail"}},
		},
	}
	if !hasSnap {
		return page
	}

	var resRecords []demo.Record
	var meters []demo.Meter

	// CPU
	cpuReading, cpuStatus := "Sampling…", "Unknown"
	cpuDetail := snap.System.CPUModel
	if snap.HasCPU {
		cpuPct := int(math.Round(snap.CPUTotal))
		cpuReading = fmt.Sprintf("%d%%", cpuPct)
		cpuStatus = "Healthy"
		if cpuPct >= 85 {
			cpuStatus = "Warning"
		}
		if len(snap.CPUCores) > 0 {
			parts := make([]string, len(snap.CPUCores))
			for i, v := range snap.CPUCores {
				parts[i] = fmt.Sprintf("C%d %d%%", i, int(math.Round(v)))
			}
			if cpuDetail != "" {
				cpuDetail += " · "
			}
			cpuDetail += strings.Join(parts, ", ")
		}
		meters = append(meters, demo.Meter{ID: "cpu", Label: "CPU utilization", Reading: cpuReading, Value: cpuPct, Capacity: 100})
	}
	if snap.System.Load != nil {
		loadStr := fmt.Sprintf("load %.2f / %.2f / %.2f", snap.System.Load[0], snap.System.Load[1], snap.System.Load[2])
		if cpuDetail != "" {
			cpuDetail += " · " + loadStr
		} else {
			cpuDetail = loadStr
		}
	}
	if snap.HasCPU {
		resRecords = append(resRecords, demo.Record{
			ID: "cpu", Name: "CPU", Status: cpuStatus, Detail: cpuDetail, Values: []string{cpuReading, cpuDetail},
		})
	}

	// Memory
	if m := snap.System.Memory; m != nil && m.TotalBytes > 0 {
		used := m.TotalBytes - m.AvailableBytes
		pct := int(math.Round(100.0 * float64(used) / float64(m.TotalBytes)))
		st := "Healthy"
		if pct >= 85 {
			st = "Warning"
		}
		readStr := fmt.Sprintf("%s (%d%%)", formatGiB(used), pct)
		detStr := fmt.Sprintf("%s total · %s available", formatGiB(m.TotalBytes), formatGiB(m.AvailableBytes))
		resRecords = append(resRecords, demo.Record{
			ID: "memory", Name: "Memory", Status: st, Detail: detStr, Values: []string{readStr, detStr},
		})
		meters = append(meters, demo.Meter{ID: "memory", Label: "Memory used", Reading: fmt.Sprintf("%d%%", pct), Value: pct, Capacity: 100})
	}

	// Thermals
	for i, th := range snap.System.Thermals {
		st := "Healthy"
		det := "hwmon / thermal sensor"
		if th.CritC != nil {
			det = fmt.Sprintf("critical %.0f °C", *th.CritC)
			if th.TempC >= *th.CritC-10 {
				st = "Warning"
			}
		} else if th.MaxC != nil {
			det = fmt.Sprintf("max %.0f °C", *th.MaxC)
			if th.TempC >= *th.MaxC {
				st = "Warning"
			}
		} else if th.TempC >= 80 {
			st = "Warning"
		}
		resRecords = append(resRecords, demo.Record{
			ID:     fmt.Sprintf("thermal-%d", i),
			Name:   "Thermal · " + th.Name,
			Status: st,
			Detail: det,
			Values: []string{fmt.Sprintf("%.1f °C", th.TempC), det},
		})
	}

	// Fans
	for i, fan := range snap.System.Fans {
		resRecords = append(resRecords, demo.Record{
			ID:     fmt.Sprintf("fan-%d", i),
			Name:   "Fan · " + fan.Name,
			Status: "Healthy",
			Detail: "Tachometer reading from hwmon.",
			Values: []string{fmt.Sprintf("%d rpm", fan.RPM), "Active"},
		})
	}

	// Power rails (e.g. INA234 USB-PD & board PSUs on Mono Gateway)
	for i, rail := range snap.System.PowerRails {
		det := "Board power rail (hwmon)"
		if rail.HasVolts {
			det += fmt.Sprintf(" · %.2f V", rail.Volts)
		}
		if rail.HasAmps {
			det += fmt.Sprintf(" · %.0f mA", rail.Amps*1000)
		}
		resRecords = append(resRecords, demo.Record{
			ID:     fmt.Sprintf("power-%d", i),
			Name:   "Power · " + rail.Name,
			Status: "Healthy",
			Detail: det,
			Values: []string{fmt.Sprintf("%.2f W", rail.Watts), det},
		})
	}

	// Conntrack
	if ct := snap.System.Conntrack; ct != nil && ct.Max > 0 {
		pct := 100.0 * float64(ct.Count) / float64(ct.Max)
		st := "Healthy"
		if pct >= 80 {
			st = "Warning"
		}
		resRecords = append(resRecords, demo.Record{
			ID:     "conntrack",
			Name:   "Conntrack table",
			Status: st,
			Detail: fmt.Sprintf("%s of %s entries (%.1f%%).", formatCount(ct.Count), formatCount(ct.Max), pct),
			Values: []string{formatCount(ct.Count), fmt.Sprintf("of %s (%.1f%%)", formatCount(ct.Max), pct)},
		})
	}
	page.Sections[0].Records = resRecords
	if len(meters) > 0 {
		page.Meters = map[string][]demo.Meter{"resources": meters}
	}

	// Live CPU chart & per-core heatmap from persisted T2 / RAM ring.
	if labels, total, cores := p.store.CPUSeriesRange(rangeID, 7); snap.HasCPU && len(total) >= 2 {
		page.Series = map[string]*demo.Series{
			"resources": {Title: "CPU utilization", Unit: "%", Max: 100, Points: total, Metric: "sys:cpu", Mode: "line"},
		}
		if len(cores) > 0 {
			rows := make([]demo.HeatmapRow, len(cores))
			for i, c := range cores {
				rows[i] = demo.HeatmapRow{
					ID:       fmt.Sprintf("core%d", i),
					RecordID: "cpu",
					Label:    fmt.Sprintf("Core %d", i),
					Samples:  c,
				}
			}
			page.Heatmaps = map[string]*demo.Heatmap{
				"resources": {
					Title:    "Per-core CPU utilization",
					Unit:     "%",
					Capacity: 100,
					Buckets:  labels,
					Rows:     rows,
				},
			}
		}
	} else if snap.HasCPU {
		page.Series = map[string]*demo.Series{
			"resources": {Title: "CPU utilization", Unit: "%", Max: 100, Metric: "sys:cpu", Mode: "line"},
		}
	}
	if len(snap.System.PowerRails) > 0 {
		page.ResourceCharts = append(page.ResourceCharts, demo.Series{
			Title: "Power · " + snap.System.PowerRails[0].Name, Unit: "W", Metric: "sys:power", Mode: "line",
		})
	}
	if len(snap.System.Thermals) > 0 {
		page.ResourceCharts = append(page.ResourceCharts, demo.Series{
			Title: "Peak thermal", Unit: "°C", Metric: "sys:temp", Mode: "line",
		})
	}

	// Storage & OS info tab.
	var storRecords []demo.Record
	for _, bw := range snap.System.Storage {
		st := "Healthy"
		if bw.MaxPct >= 50 || bw.PreEOL == "Warning" || bw.PreEOL == "Urgent" {
			st = "Warning"
		}
		det := fmt.Sprintf("Type A: %s · Type B: %s", bw.TypeAPct, bw.TypeBPct)
		if bw.PreEOL != "" {
			det += " · Pre-EOL: " + bw.PreEOL
		}
		if bw.Model != "" {
			det = bw.Model + " · " + det
		}
		storRecords = append(storRecords, demo.Record{
			ID:     "wear-" + bw.Device,
			Name:   "eMMC wear (" + bw.Device + ")",
			Status: st,
			Detail: det,
			Values: []string{bw.LifeTimeRaw, det},
		})
	}
	// Persistent vyview.ring datastore self-monitoring.
	if h, adv := p.store.StorageHealth(); h != nil {
		st := "Healthy"
		if !h.SuperblockAOK || !h.SuperblockBOK || h.TornSlots > 0 {
			st = "Warning"
		}
		sbStr := fmt.Sprintf("SB A %s · SB B %s · gen %d", okLabel(h.SuperblockAOK), okLabel(h.SuperblockBOK), h.Generation)
		tierStr := fmt.Sprintf("T2 %d/%d", h.T2SlotsWritten, h.T2Capacity)
		if h.T3Capacity > 0 {
			tierStr += fmt.Sprintf(" · T3 %d/%d", h.T3SlotsWritten, h.T3Capacity)
		}
		if h.T4Capacity > 0 {
			tierStr += fmt.Sprintf(" · T4 %d/%d", h.T4SlotsWritten, h.T4Capacity)
		}
		det := fmt.Sprintf("%s · %d/%d series · %s · %d torn · %s written",
			sbStr, h.SeriesCount, h.SeriesCap, tierStr, h.TornSlots, formatBytes(h.HostWriteBytes))
		storRecords = append(storRecords, demo.Record{
			ID:     "vyview-ring",
			Name:   "Datastore (vyview.ring)",
			Status: st,
			Detail: h.Path + " · " + det,
			Values: []string{fmt.Sprintf("%s · %s", h.Profile, formatBytes(uint64(max(h.FileBytes, 0)))), det},
		})
	} else {
		det := "RAM-only hot ring (no persistent vyview.ring attached)."
		st := "Info"
		if adv != "" {
			det = adv
			st = "Warning"
		}
		storRecords = append(storRecords, demo.Record{
			ID:     "vyview-ring",
			Name:   "Datastore (vyview.ring)",
			Status: st,
			Detail: det,
			Values: []string{"Live-only", det},
		})
	}

	osName := snap.System.OSPrettyName
	if osName == "" {
		osName = "Linux"
	}
	uptimeStr := "Unavailable"
	if snap.System.UptimeSeconds != nil {
		uptimeStr = system.FormatUptime(*snap.System.UptimeSeconds) + " uptime"
	}
	storRecords = append(storRecords, demo.Record{
		ID:     "boot",
		Name:   "Operating system",
		Status: "Running",
		Detail: "Kernel " + snap.System.Kernel,
		Values: []string{osName, uptimeStr},
	})
	if snap.System.Kernel != "" {
		storRecords = append(storRecords, demo.Record{
			ID:     "kernel",
			Name:   "Kernel",
			Status: "Running",
			Detail: snap.System.CPUModel,
			Values: []string{snap.System.Kernel, snap.System.Hostname},
		})
	}
	page.Sections[1].Records = storRecords
	return page
}

func (p *Provider) healthPage(snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/health",
		Title:       "Health & Alerts",
		Description: "Live threshold checks across interfaces, CPU, memory, thermals, eMMC wear, and router security posture.",
		Source:      "Live threshold & read-only security checks",
		Sections: []demo.Section{
			{ID: "active", Title: "Active alerts", Columns: []string{"Observed", "Threshold"}},
			{ID: "security", Title: "Security posture", Columns: []string{"Category", "Observed", "Guidance"}},
		},
	}
	if hasSnap {
		alerts := activeAlerts(snap)
		if h, adv := p.store.StorageHealth(); h != nil {
			if !h.SuperblockAOK || !h.SuperblockBOK {
				alerts = append(alerts, demo.Record{
					ID: "ring-sb", Name: "Datastore superblock degraded", Status: "Warning",
					Detail:  fmt.Sprintf("%s: Superblock A=%v, B=%v.", h.Path, h.SuperblockAOK, h.SuperblockBOK),
					Related: "/system", Values: []string{"Degraded", "Both OK"},
				})
			}
		} else if adv != "" {
			alerts = append(alerts, demo.Record{
				ID: "ring-fallback", Name: "Datastore fallback to live-only", Status: "Warning",
				Detail:  adv,
				Related: "/system", Values: []string{"Live-only", "Persistent"},
			})
		}
		page.Sections[0].Records = alerts
	}

	// Security posture tab (read-only config analysis).
	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	secChecks := vyosconfig.AnalyzeSecurity(cfgRoot, false)
	var passCnt, warnCnt, infoCnt int
	for _, sc := range secChecks {
		switch sc.Status {
		case "Pass":
			passCnt++
		case "Warning":
			warnCnt++
		default:
			infoCnt++
		}
		guidance := sc.Remediation
		if guidance == "" {
			guidance = "OK"
		}
		page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
			ID:      sc.ID,
			Name:    sc.Name,
			Status:  sc.Status,
			Detail:  sc.Detail,
			Related: sc.Related,
			Values:  []string{sc.Category, sc.Reading, guidance},
		})
	}
	warnStatus := "ok"
	if warnCnt > 0 {
		warnStatus = "warning"
	}
	page.Summaries = map[string][]demo.KPI{
		"security": {
			{Name: "Passed", Value: fmt.Sprintf("%d", passCnt), Detail: "hardening checks passed", Status: "ok"},
			{Name: "Warnings", Value: fmt.Sprintf("%d", warnCnt), Detail: "recommended actions", Status: warnStatus},
			{Name: "Informational", Value: fmt.Sprintf("%d", infoCnt), Detail: "optional improvements", Status: "ok"},
		},
	}
	return page
}

func okLabel(ok bool) string {
	if ok {
		return "OK"
	}
	return "DEGRADED"
}

func activeAlerts(snap ring.Snapshot) []demo.Record {
	var alerts []demo.Record
	if snap.HasCPU && snap.CPUTotal >= 85 {
		alerts = append(alerts, demo.Record{
			ID: "cpu-high", Name: "High CPU utilization", Status: "Warning",
			Detail:  fmt.Sprintf("Aggregate CPU utilization is %.0f%%.", snap.CPUTotal),
			Related: "/system", Values: []string{fmt.Sprintf("%.0f%%", snap.CPUTotal), "85%"},
		})
	}
	if m := snap.System.Memory; m != nil && m.TotalBytes > 0 {
		pct := 100.0 * float64(m.TotalBytes-m.AvailableBytes) / float64(m.TotalBytes)
		if pct >= 85 {
			alerts = append(alerts, demo.Record{
				ID: "mem-high", Name: "High memory utilization", Status: "Warning",
				Detail:  fmt.Sprintf("Memory utilization is %.0f%%.", pct),
				Related: "/system", Values: []string{fmt.Sprintf("%.0f%%", pct), "85%"},
			})
		}
	}
	for i, th := range snap.System.Thermals {
		thresh := 80.0
		if th.CritC != nil {
			thresh = *th.CritC - 10
		} else if th.MaxC != nil {
			thresh = *th.MaxC
		}
		if th.TempC >= thresh {
			alerts = append(alerts, demo.Record{
				ID: fmt.Sprintf("temp-%d", i), Name: "High temperature · " + th.Name, Status: "Warning",
				Detail:  fmt.Sprintf("%s reached %.1f °C.", th.Name, th.TempC),
				Related: "/system", Values: []string{fmt.Sprintf("%.1f °C", th.TempC), fmt.Sprintf("%.0f °C", thresh)},
			})
		}
	}
	for _, bw := range snap.System.Storage {
		if bw.MaxPct >= 50 || bw.PreEOL == "Warning" || bw.PreEOL == "Urgent" {
			alerts = append(alerts, demo.Record{
				ID: "emmc-" + bw.Device, Name: "eMMC wear advisory · " + bw.Device, Status: "Warning",
				Detail:  fmt.Sprintf("EXT_CSD wear %s (Type B %s).", bw.LifeTimeRaw, bw.TypeBPct),
				Related: "/system", Values: []string{bw.TypeBPct, "50%"},
			})
		}
	}
	for _, iface := range snap.Interfaces.Interfaces {
		if iface.KernelInternal {
			continue
		}
		r := snap.Rates[iface.Name]
		if note, _, _ := buildErrorNote(iface.Counters, r); note != "" {
			alerts = append(alerts, demo.Record{
				ID: "iface-" + iface.Name, Name: "Interface faults · " + iface.Name, Status: "Warning",
				Detail:  fmt.Sprintf("%s reported %s.", iface.Name, note),
				Related: "/interfaces/" + iface.Name, Values: []string{note, "0"},
			})
		}
	}
	return alerts
}

func (p *Provider) loadConfigCached() (vyosconfig.Snapshot, bool) {
	p.cacheMu.Lock()
	if time.Since(p.configCachedAt) < 5*time.Second {
		snap, ok := p.configCache, p.hasConfigCache
		p.cacheMu.Unlock()
		return snap, ok
	}
	root := p.ConfigRoot
	p.cacheMu.Unlock()
	if root == nil {
		return vyosconfig.Snapshot{}, false
	}
	type res struct {
		snap vyosconfig.Snapshot
		ok   bool
	}
	v, _, _ := p.sfGroup.Do("config", func() (any, error) {
		snap, err := vyosconfig.LoadFromFS(root, -1)
		now := time.Now()
		p.cacheMu.Lock()
		p.configCachedAt = now
		if err != nil {
			p.configCache, p.hasConfigCache = vyosconfig.Snapshot{}, false
			p.cacheMu.Unlock()
			return res{}, nil //nolint:nilerr // availability signalled via ok=false in cached result
		}
		p.configCache = snap
		p.hasConfigCache = true
		p.cacheMu.Unlock()
		return res{snap: snap, ok: true}, nil
	})
	r := v.(res)
	return r.snap, r.ok
}

const journalTailTTL = 5 * time.Second

func (p *Provider) loadJournalCached(ctx context.Context, rangeID string, sources ...string) (logs.Snapshot, bool) {
	key := rangeID
	if len(sources) > 0 {
		key += "|" + strings.Join(sources, ",")
	}
	p.cacheMu.Lock()
	if c, ok := p.journalCache[key]; ok && time.Since(c.at) < journalTailTTL {
		p.cacheMu.Unlock()
		return c.snap, true
	}
	fn := p.JournalFn
	p.cacheMu.Unlock()

	if fn == nil {
		return logs.Snapshot{}, false
	}
	snap, err := fn(ctx, 150, rangeID, sources...)
	if err != nil {
		return logs.Snapshot{}, false
	}
	p.cacheMu.Lock()
	if p.journalCache == nil {
		p.journalCache = make(map[string]cachedJournal)
	}
	// Keys include visitor-chosen source sets, so drop expired ones instead of letting the map grow.
	for k, c := range p.journalCache {
		if time.Since(c.at) >= journalTailTTL {
			delete(p.journalCache, k)
		}
	}
	p.journalCache[key] = cachedJournal{snap: snap, at: time.Now()}
	p.cacheMu.Unlock()
	return snap, true
}

type cachedCounts struct {
	counts logs.Counts
	err    error
	at     time.Time
}

// countErrorTTL spaces retries after a failed journal count scan.
const countErrorTTL = 10 * time.Second

// countTTL grows with the window: a 7 d scan reads about a million entries.
func countTTL(window string) time.Duration {
	switch window {
	case "1m":
		return 5 * time.Second
	case "10m":
		return 10 * time.Second
	case "1h":
		return 15 * time.Second
	case "24h":
		return time.Minute
	}
	return 5 * time.Minute
}

// countsFor returns the image's cached per-source counts for window without
// waiting for a journal scan; image "" is the running journal. A missing or
// stale entry starts one background scan; stale counts are served until it
// finishes, and pending reports no counts yet.
func (p *Provider) countsFor(image, window string) (counts logs.Counts, err error, pending bool) {
	key := image + "|" + window
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	c, ok := p.countCache[key]
	ttl := countTTL(window)
	if image != "" {
		// An inactive image's journal no longer changes.
		ttl = 24 * time.Hour
	}
	if c.err != nil {
		ttl = countErrorTTL
	}
	if (!ok || time.Since(c.at) >= ttl) && !p.countRunning[key] {
		if p.JournalCountFn == nil {
			return logs.Counts{}, errors.New("journal counting is not configured"), false
		}
		if p.countRunning == nil {
			p.countRunning = make(map[string]bool)
		}
		if p.countScan == nil {
			p.countScan = make(chan struct{}, 1)
		}
		p.countRunning[key] = true
		go p.scanCounts(image, window, p.JournalCountFn, p.countScan)
	}
	if !ok {
		return logs.Counts{}, nil, true
	}
	return c.counts, c.err, false
}

// scanCounts runs one budgeted journal count scan, at most one at a time
// across all images and windows, and caches its result for later page loads.
func (p *Provider) scanCounts(image, window string, fn func(context.Context, string, string) (logs.Counts, error), scan chan struct{}) {
	key := image + "|" + window
	defer func() {
		p.cacheMu.Lock()
		delete(p.countRunning, key)
		p.cacheMu.Unlock()
	}()
	scan <- struct{}{}
	counts, err := func() (logs.Counts, error) {
		defer func() { <-scan }()
		return fn(context.Background(), image, window)
	}()
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	if p.countCache == nil {
		p.countCache = make(map[string]cachedCounts)
	}
	ttl := countTTL(window)
	if image != "" {
		ttl = 24 * time.Hour
	}
	if prev, ok := p.countCache[key]; err != nil && ok && prev.err == nil {
		// Keep the last good counts and retry after the short error TTL.
		prev.at = time.Now().Add(countErrorTTL - ttl)
		p.countCache[key] = prev
	} else {
		if image != "" && len(p.countCache) >= maxCountCache {
			// Archived images are browsed, not monitored: evict their counts
			// rather than let every image and window stay resident.
			for k := range p.countCache {
				if !strings.HasPrefix(k, "|") {
					delete(p.countCache, k)
				}
			}
		}
		p.countCache[key] = cachedCounts{counts: counts, err: err, at: time.Now()}
	}
}

// maxCountCache bounds cached counts: every running-journal window plus a few archived ones.
const maxCountCache = 16

func curatedEvents(cfg vyosconfig.Snapshot, journal logs.Snapshot, limit int, since time.Time) []demo.Event {
	var events []demo.Event
	var other []demo.Event
	for _, c := range cfg.Commits {
		if c.Timestamp.IsZero() || c.Timestamp.Before(since) {
			continue
		}
		desc := fmt.Sprintf("by %s via %s", c.User, c.Source)
		if c.Comment != "" && c.Comment != "commit" {
			desc += " · " + c.Comment
		}
		events = append(events, demo.Event{
			At: c.Timestamp, ID: fmt.Sprintf("commit-%d", c.Timestamp.UnixNano()), Kind: "Commit " + c.Label, Description: desc,
			Severity: "Info", Status: "info", Object: "config " + c.Label, Related: "/config",
		})
	}
	for _, e := range journal.Entries {
		if e.Priority > 6 || e.Timestamp.IsZero() || e.Timestamp.Before(since) {
			continue
		}
		if vyexec.KernelFirewallMessage([]byte(e.Message)) {
			continue
		}
		// Journal array indices change every time a new message arrives.
		hash := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%d\x00%s", e.Timestamp.UnixMicro(), e.Unit, e.Priority, e.Message)))
		ev := demo.Event{At: e.Timestamp, ID: fmt.Sprintf("journal-%x", hash[:10]), Kind: e.Unit,
			Description: e.Message, Severity: e.Severity, Status: e.Status, Object: e.Unit, Related: e.Related}
		if e.Priority <= 4 {
			events = append(events, ev)
		} else {
			other = append(other, ev)
		}
	}
	if len(events) < 5 {
		events = append(events, demo.RecentEvents(other, 5-len(events))...)
	}
	return demo.RecentEvents(events, limit)
}

func (p *Provider) configPage() demo.Page {
	page := demo.Page{
		Path:        "/config",
		Title:       "Configuration",
		Description: "Server-redacted saved configuration, set commands, two-revision diff, and commit history.",
		Source:      "/config/config.boot & /config/archive",
		Sections:    slices.Clone(configSections),
	}
	cfg, ok := p.loadConfigCached()
	if !ok {
		page.Description = "Unable to read /config/config.boot (requires vyattacfg read access)."
		return page
	}

	page.ConfigTree = demo.ConfigNodes(cfg.Root.Children, "")
	page.SetBlock = cfg.SetBlock

	treeRecords := make([]demo.Record, 0, len(cfg.Lines))
	setRecords := make([]demo.Record, 0, len(cfg.Lines))
	for i, l := range cfg.Lines {
		st := "Configured"
		val := l.Value
		if val == "" {
			val = "(flag)"
		}
		if l.Redacted {
			st = "Redacted"
			val = vyosconfig.RedactedValue
		}
		rel := demo.ConfigEvidencePath(l.Path)
		id := fmt.Sprintf("cfg-%d", i)
		treeRecords = append(treeRecords, demo.Record{
			ID:      id,
			Name:    l.Path,
			Status:  st,
			Detail:  l.Command,
			Related: rel,
			Values:  []string{val},
		})
		setRecords = append(setRecords, demo.Record{
			ID:      id,
			Name:    l.Path,
			Status:  st,
			Detail:  "Read-only VyOS set command.",
			Related: rel,
			Values:  []string{l.Command},
		})
	}
	page.Sections[0].Records = treeRecords
	page.Sections[1].Records = setRecords

	diffRecords := make([]demo.Record, 0, len(cfg.Diff))
	for i, d := range cfg.Diff {
		st := d.Kind
		if d.Redacted {
			st = "Redacted"
		}
		detail := fmt.Sprintf("Compare %s → active configuration.", cfg.CompareLabel)
		if d.Redacted {
			detail += " Secret changed (HMAC-compared without revealing plaintext)."
		}
		diffRecords = append(diffRecords, demo.Record{
			ID:      fmt.Sprintf("diff-%d", i),
			Name:    d.Path,
			Status:  st,
			Detail:  detail,
			Related: demo.ConfigEvidencePath(d.Path),
			Values:  []string{d.Before, d.After},
		})
	}
	page.Sections[2].Records = diffRecords

	histRecords := make([]demo.Record, 0, len(cfg.Commits))
	for _, c := range cfg.Commits {
		st := "Archived"
		if c.Revision == 0 {
			st = "Latest"
		}
		comment := c.Comment
		if comment == "" {
			comment = "—"
		}
		histRecords = append(histRecords, demo.Record{
			ID:      c.Label,
			Name:    "Revision " + c.Label,
			Status:  st,
			Detail:  fmt.Sprintf("Committed by %s via %s at %s.", c.User, c.Source, c.TimeLabel),
			Related: "/logs",
			Values:  []string{c.TimeLabel, c.User, c.Source, comment},
		})
	}
	page.Sections[3].Records = histRecords
	return page
}

type cachedJournalPage struct {
	page logs.Page
	at   time.Time
}

func (p *Provider) loadJournalPage(ctx context.Context, q logs.PageQuery) (logs.Page, error) {
	key := fmt.Sprintf("%s|%d|%s|%s|%s|%s", q.Window, q.Priority, q.Older, q.Newer, strings.Join(q.Sources, ","), q.Image)
	p.cacheMu.Lock()
	c, ok := p.journalPages[key]
	p.cacheMu.Unlock()
	if ok && time.Since(c.at) < journalTailTTL {
		return c.page, nil
	}
	if p.JournalPageFn == nil {
		return logs.Page{}, errors.New("journal paging is not configured")
	}
	page, err := p.JournalPageFn(ctx, q)
	if err != nil {
		return logs.Page{}, err
	}
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	if p.journalPages == nil || len(p.journalPages) >= 8 {
		p.journalPages = make(map[string]cachedJournalPage)
	}
	p.journalPages[key] = cachedJournalPage{page: page, at: time.Now()}
	return page, nil
}

// LogsPage renders the selected journal slice and the window's source counts.
func (p *Provider) LogsPage(ctx context.Context, q logs.PageQuery, _ string) (demo.Page, error) {
	if !slices.Contains(logs.Windows, q.Window) {
		return demo.Page{}, demo.ErrNotFound
	}
	var images []logs.Image
	if p.JournalImagesFn != nil {
		images = p.JournalImagesFn()
	}
	if q.Image != "" && !slices.ContainsFunc(images, func(i logs.Image) bool { return i.Name == q.Image }) {
		return demo.Page{}, demo.ErrNotFound
	}
	jPage, journalErr := p.loadJournalPage(ctx, q)
	page := journalView(logs.Snapshot{Entries: jPage.Entries}, journalErr == nil, logs.Snapshot{}, vyosconfig.Snapshot{})
	summary := &demo.LogSummary{Query: q, Older: jPage.Older, Newer: jPage.Newer, Images: images}
	counts, err, pending := p.countsFor(q.Image, q.Window)
	summary.Pending = pending
	switch {
	case err != nil:
		summary.Note = "Per-source counts are unavailable: the journal could not be scanned."
	case counts.Partial:
		summary.Note = "The journal scan reached its time budget; counts are lower bounds."
	}
	for _, src := range counts.Sources {
		summary.Sources = append(summary.Sources, demo.LogSource{SourceCounts: src, Selectable: src.Name != logs.OtherSources})
	}
	page.LogSummary = summary
	if journalErr == nil {
		scope := "all sources"
		if len(q.Sources) > 0 {
			scope = strings.Join(q.Sources, ", ")
		}
		prefix := "Newest"
		if q.Older != "" || q.Newer != "" {
			prefix = "Showing"
		}
		summary.Scope = fmt.Sprintf("%s %s from %s in the last %s", prefix, demo.CountNoun(len(jPage.Entries), "entry", "entries"), scope, logWindowLabel(q.Window))
		if q.Image != "" && !jPage.End.IsZero() {
			summary.Scope += fmt.Sprintf(" of image %s, which ended %s", q.Image, jPage.End.UTC().Format("2006-01-02 15:04:05 UTC"))
		}
		summary.Scope += "."
	} else {
		summary.Scope = "Journal entries could not be loaded. Try refreshing the page."
	}
	return page, nil
}

func logWindowLabel(window string) string {
	for _, w := range demo.LogWindows {
		if w.ID == window {
			return w.Label
		}
	}
	return window
}

func journalView(jSnap logs.Snapshot, hasJournal bool, timeline logs.Snapshot, cfg vyosconfig.Snapshot) demo.Page {
	page := demo.Page{
		Path:        "/logs",
		Title:       "Logs & Events",
		Description: "Live systemd journald entries by source and curated commit/fault timeline.",
		Source:      "journalctl (allowlisted read-only) & /config/archive/commits",
		Sections:    slices.Clone(logSections),
	}

	if hasJournal {
		jRecords := make([]demo.Record, 0, len(jSnap.Entries))
		for i, e := range jSnap.Entries {
			id := fmt.Sprintf("j-%d", i)
			if e.Cursor != "" {
				id = "j-" + e.Cursor
			}
			jRecords = append(jRecords, demo.Record{
				ID:       id,
				Name:     e.Unit,
				Status:   logs.Priorities[e.Priority].Label,
				Category: e.Source,
				Detail:   e.Message,
				Related:  e.Related,
				Values:   []string{e.TimeLabel, e.Unit, e.Message},
			})
		}
		page.Sections[0].Records = jRecords
	}

	page.Sections[1].Records = demo.TimelineRecords(curatedEvents(cfg, timeline, 40, time.Time{}))
	return page
}

func (p *Provider) loadRoutingCached(ctx context.Context) (routing.Snapshot, bool) {
	p.cacheMu.Lock()
	if p.hasRoutingCache && time.Since(p.routingCachedAt) < 5*time.Second {
		snap := p.routingCache
		p.cacheMu.Unlock()
		return snap, true
	}
	fn := p.RoutingFn
	p.cacheMu.Unlock()
	if fn == nil {
		return routing.Snapshot{}, false
	}
	snap, err := fn(ctx)
	if err != nil {
		return routing.Snapshot{}, false
	}
	p.cacheMu.Lock()
	p.routingCache = snap
	p.routingCachedAt = time.Now()
	p.hasRoutingCache = true
	p.cacheMu.Unlock()
	return snap, true
}

func (p *Provider) loadServicesCached(ctx context.Context) services.Snapshot {
	p.cacheMu.Lock()
	if p.hasServicesCache && time.Since(p.servicesCachedAt) < 5*time.Second {
		snap := p.servicesCache
		p.cacheMu.Unlock()
		return snap
	}
	fn := p.ServicesFn
	p.cacheMu.Unlock()
	if fn == nil {
		return services.Snapshot{}
	}
	snap := fn(ctx)
	p.cacheMu.Lock()
	p.servicesCache = snap
	p.servicesCachedAt = time.Now()
	p.hasServicesCache = true
	p.cacheMu.Unlock()
	return snap
}

func (p *Provider) routingPage(ctx context.Context) demo.Page {
	return routingView(p.loadRoutingCached(ctx))
}

func routingView(rSnap routing.Snapshot, ok bool) demo.Page {
	page := demo.Page{
		Path:        "/routing",
		Title:       "Routing",
		Description: "Live FRR RIB/FIB routes (with longest-prefix IP lookup) and BGP/BFD peer state.",
		Source:      "FRR vtysh JSON (allowlisted read-only)",
		Sections:    slices.Clone(routingSections),
	}
	if !ok {
		page.Description = "FRR routing snapshot unavailable (requires frrvty group access to vtysh)."
		return page
	}
	if len(rSnap.TooLarge) > 0 {
		var fams []string
		for _, f := range rSnap.TooLarge {
			fams = append(fams, fmt.Sprintf("IPv%d", f))
		}
		page.TabNotes = map[string]string{"routes": strings.Join(fams, " and ") +
			" table is too large to read whole: showing kernel, connected, static and OSPF routes. BGP routes are not listed; see the neighbor prefix counts."}
	}
	for i, rt := range rSnap.Routes {
		st := "Installed"
		if !rt.Installed {
			st = "Inactive"
		}
		rel := ""
		if rt.Interface != "" && rt.Interface != "—" {
			rel = "/interfaces/" + rt.Interface
		}
		det := fmt.Sprintf("IPv%d %s route in VRF %s (AD %d / metric %d", rt.Family, rt.Protocol, rt.VRF, rt.Distance, rt.Metric)
		if rt.Uptime != "" {
			det += ", up " + rt.Uptime
		}
		det += ")."
		page.Sections[0].Records = append(page.Sections[0].Records, demo.Record{
			ID:      fmt.Sprintf("rt-%d", i),
			Name:    rt.Prefix,
			Status:  st,
			Detail:  det,
			Related: rel,
			Values:  []string{rt.NextHop, rt.Protocol, rt.Interface, rt.VRF},
		})
	}
	for i, nb := range rSnap.Neighbors {
		info := nb.ASN
		if info == "" {
			info = nb.Interface
		}
		extra := nb.Uptime
		if nb.Protocol == "BGP" {
			extra = fmt.Sprintf("%d prefixes · %s", nb.Prefixes, nb.Uptime)
		}
		rel := "/routing"
		if nb.Interface != "" {
			rel = "/interfaces/" + nb.Interface
		}
		page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
			ID:      fmt.Sprintf("nb-%d", i),
			Name:    nb.Peer,
			Status:  nb.State,
			Detail:  fmt.Sprintf("%s neighbor %s (%s).", nb.Protocol, nb.Peer, info),
			Related: rel,
			Values:  []string{nb.Protocol, info, extra},
		})
	}
	return page
}

func (p *Provider) loadClientNamesCached() clients.NameMap {
	p.cacheMu.Lock()
	if p.hasNamesCache && time.Since(p.namesCachedAt) < 10*time.Second {
		nm := p.namesCache
		p.cacheMu.Unlock()
		return nm
	}
	p.cacheMu.Unlock()

	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	nm := clients.Resolve(p.ConfigRoot, cfgRoot)
	p.cacheMu.Lock()
	p.namesCache = nm
	p.namesCachedAt = time.Now()
	p.hasNamesCache = true
	p.cacheMu.Unlock()
	return nm
}

func (p *Provider) overviewHosts(ctx context.Context, snap ring.Snapshot, o *demo.Overview) {
	ct, ok := p.loadConntrackCached(ctx)
	if !ok {
		o.HostSource = "Flow accounting unavailable"
		if len(snap.Interfaces.Neighbors) > 0 {
			o.HostSummary = fmt.Sprintf("%d neighbor entries · ARP/NDP", len(snap.Interfaces.Neighbors))
		}
		return
	}
	talkers := filterOverviewTalkers(ct.Talkers, snap.Interfaces)
	o.HostSummary = fmt.Sprintf("%d tracked endpoints · conntrack", len(talkers))
	if ct.AcctEnabled {
		o.HostSource = "Byte totals for currently tracked flows"
	} else {
		o.HostSource = "Flow counts only · byte accounting disabled"
	}
	if len(talkers) == 0 {
		return
	}
	names := p.loadClientNamesCached()
	neighByIP := make(map[string]collect.Neighbor, len(snap.Interfaces.Neighbors))
	for _, n := range snap.Interfaces.Neighbors {
		neighByIP[n.IP] = n
	}
	for _, tk := range talkers[:min(len(talkers), 5)] {
		var mac string
		if n, ok := neighByIP[tk.IP]; ok {
			mac = n.MAC
		}
		host, _ := names.Lookup(tk.IP, mac)
		if host == "" {
			host = tk.IP
		}
		var recv, sent string
		if ct.AcctEnabled {
			recv = formatBytes(tk.RxBytes)
			sent = formatBytes(tk.TxBytes)
		}
		o.Talkers = append(o.Talkers, demo.Talker{
			ID: "host-" + tk.IP, Flows: fmt.Sprint(tk.Flows),
			Name:     host,
			Address:  tk.IP,
			Received: recv,
			Sent:     sent,
		})
	}
}

func filterOverviewTalkers(talkers []probe.ClientTalker, interfaces collect.InterfaceSnapshot) []probe.ClientTalker {
	local := make(map[netip.Addr]struct{})
	normalize := func(addr netip.Addr) netip.Addr { return addr.WithZone("").Unmap() }
	addAddress := func(value string) {
		if addr, err := netip.ParseAddr(value); err == nil {
			local[normalize(addr)] = struct{}{}
			return
		}
		if prefix, err := netip.ParsePrefix(value); err == nil {
			local[normalize(prefix.Addr())] = struct{}{}
		}
	}
	for _, iface := range interfaces.Interfaces {
		for _, address := range iface.Addresses {
			addAddress(address.CIDR)
			addAddress(address.Peer)
		}
	}
	if interfaces.DefaultRoute != nil {
		addAddress(interfaces.DefaultRoute.Gateway)
	}
	if interfaces.DefaultRoute6 != nil {
		addAddress(interfaces.DefaultRoute6.Gateway)
	}
	filtered := make([]probe.ClientTalker, 0, len(talkers))
	for _, talker := range talkers {
		addr, err := netip.ParseAddr(talker.IP)
		if err == nil {
			if _, isRouter := local[normalize(addr)]; isRouter {
				continue
			}
		}
		filtered = append(filtered, talker)
	}
	return filtered
}

func (p *Provider) clientsPage(ctx context.Context, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/clients",
		Title:       "Traffic & Clients",
		Description: "Live per-client conntrack traffic accounting, DHCP/hosts name resolution, and ARP/NDP neighbor cache.",
		Source:      "nf_conntrack via vyview-probe & Netlink RTM_GETNEIGH",
		Sections:    slices.Clone(hostSections),
	}

	names := p.loadClientNamesCached()
	neighByIP := make(map[string]collect.Neighbor)
	if hasSnap {
		for _, n := range snap.Interfaces.Neighbors {
			neighByIP[n.IP] = n
		}
	}

	// Tab 1: Top talkers from conntrack aggregation.
	if ct, ok := p.loadConntrackCached(ctx); ok {
		acctLabel := "Enabled"
		acctDetail := "nf_conntrack_acct=1"
		acctStatus := "ok"
		if !ct.AcctEnabled {
			acctLabel = "Flows only"
			acctDetail = "enable nf_conntrack_acct=1 for bytes"
			acctStatus = "warning"
		}
		// The router's own addresses talk too (DNS, NTP, updates); they are not clients.
		talkers := ct.Talkers
		if hasSnap {
			talkers = filterOverviewTalkers(talkers, snap.Interfaces)
		}
		page.Summaries = map[string][]demo.KPI{
			"talkers": {
				{Name: "Active clients", Value: fmt.Sprintf("%d", len(talkers)), Detail: "unicast endpoints in conntrack", Status: "ok"},
				{Name: "Tracked flows", Value: formatCount(uint64(max(ct.Total, 0))), Detail: fmt.Sprintf("%d offloaded", ct.Offloaded), Status: "ok"},
				{Name: "Byte accounting", Value: acctLabel, Detail: acctDetail, Status: acctStatus},
				{Name: "Known neighbors", Value: fmt.Sprintf("%d", len(neighByIP)), Detail: "ARP / NDP cache", Status: "ok"},
			},
		}
		var mapClients []demo.NetMapClient
		for _, tk := range talkers {
			var ifaceName, mac string
			if n, ok := neighByIP[tk.IP]; ok {
				ifaceName = n.IfName
				mac = n.MAC
			}
			host, hostSrc := names.Lookup(tk.IP, mac)
			displayName := host
			if displayName == "" {
				displayName = tk.IP
			}
			if ifaceName == "" {
				ifaceName = "routed"
			}
			recvStr, sentStr := "—", "—"
			if ct.AcctEnabled {
				recvStr = formatBytes(tk.RxBytes)
				sentStr = formatBytes(tk.TxBytes)
			}
			offStr := "Software"
			if tk.OffloadedFlows > 0 {
				offStr = fmt.Sprintf("%d/%d offloaded", tk.OffloadedFlows, tk.Flows)
			}
			rel := "/conntrack"
			if ifaceName != "routed" {
				rel = "/interfaces/" + ifaceName
			}
			det := fmt.Sprintf("%s (%s): %d active flows (%s), %d offloaded.", displayName, tk.IP, tk.Flows, tk.Protocols, tk.OffloadedFlows)
			if ct.AcctEnabled {
				det += fmt.Sprintf(" Received %s (%s pkts), sent %s (%s pkts).", recvStr, formatCount(tk.RxPackets), sentStr, formatCount(tk.TxPackets))
			} else {
				det += " Enable sysctl net.netfilter.nf_conntrack_acct=1 to display per-client byte totals."
			}
			if hostSrc != "" {
				det += " Name via " + hostSrc + "."
			}
			page.Sections[0].Records = append(page.Sections[0].Records, demo.Record{
				ID:      "host-" + tk.IP,
				Name:    displayName,
				Status:  "Active",
				Detail:  det,
				Related: rel,
				MAC:     mac,
				Values:  []string{tk.IP, ifaceName, fmt.Sprintf("%d", tk.Flows), recvStr, sentStr, offStr},
			})
			_, onLink := neighByIP[tk.IP]
			mapClients = append(mapClients, demo.NetMapClient{
				Name: displayName, IP: tk.IP, Iface: ifaceName, OnLink: onLink,
				Href:  "/clients?tab=talkers&sel=" + url.QueryEscape("host-"+tk.IP) + "#details",
				Facts: []demo.NetMapFact{{Key: "Flows", Value: fmt.Sprintf("%d", tk.Flows)}, {Key: "Received", Value: recvStr}, {Key: "Sent", Value: sentStr}},
			})
		}
		page.NetMap = demo.BuildNetMap(p.netMapInput(ctx, snap, hasSnap, mapClients))
		page.NetMapTab = "talkers"
	}

	// Tab 2: Live ARP/NDP neighbor cache enriched with DHCP / /etc/hosts names.
	if hasSnap {
		for i, n := range snap.Interfaces.Neighbors {
			identity := "Hardware MAC"
			if n.RandomizedMAC {
				identity = "Private MAC (LAA)"
			} else if n.MAC == "—" {
				identity = "No link-layer address"
			}
			host, hostSrc := names.Lookup(n.IP, n.MAC)
			hostCol := host
			if hostCol == "" {
				hostCol = "—"
			}
			rel := "/interfaces"
			if n.IfName != "" {
				rel = "/interfaces/" + n.IfName
			}
			det := fmt.Sprintf("Observed on %s (%s, %s).", n.IfName, n.MAC, identity)
			if host != "" {
				det = fmt.Sprintf("%s (%s) on %s (%s, %s).", host, hostSrc, n.IfName, n.MAC, identity)
			}
			page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
				ID:      fmt.Sprintf("neigh-%d", i),
				Name:    n.IP,
				Status:  n.State,
				Detail:  det,
				Related: rel,
				MAC:     n.MAC,
				Values:  []string{hostCol, n.IfName, n.MAC, identity, fmt.Sprintf("IPv%d", n.Family)},
			})
		}
	}
	return page
}

func (p *Provider) topologyPage(ctx context.Context, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/topology",
		Title:       "Topology",
		Description: "Live L2/L3 interface topology, neighbor counts, and default gateway.",
		Source:      "Netlink links, routes & neighbors",
		Sections: []demo.Section{
			{ID: "nodes", Title: "Nodes", Columns: []string{"Via", "Neighbors / Detail"}},
		},
	}
	if !hasSnap {
		return page
	}
	neighCount := map[string]int{}
	for _, n := range snap.Interfaces.Neighbors {
		neighCount[n.IfName]++
	}
	var nodes []demo.Record
	if def := snap.Interfaces.DefaultRoute; def != nil && def.IfName != "" {
		gw := def.Gateway
		if gw == "" {
			gw = "point-to-point"
		}
		nodes = append(nodes, demo.Record{
			ID:      "wan-gw",
			Name:    "Default gateway (" + gw + ")",
			Status:  "Up",
			Detail:  fmt.Sprintf("IPv%d default route via %s.", def.Family, def.IfName),
			Related: "/interfaces/" + def.IfName,
			Values:  []string{def.IfName, "Default route"},
		})
	}
	for _, iface := range snap.Interfaces.Interfaces {
		if iface.KernelInternal || iface.Kind == "Loopback" || !iface.LinkUp {
			continue
		}
		via := iface.Kind
		if iface.Parent != "" {
			via += " on " + iface.Parent
		} else if iface.SpeedMbps > 0 {
			via = formatSpeedShort(iface.SpeedMbps)
		}
		det := fmt.Sprintf("%d neighbors", neighCount[iface.Name])
		if r, ok := snap.Rates[iface.Name]; ok && r.HasRate {
			det += fmt.Sprintf(" · %s ↓ / %s ↑", formatRate(r.RxBps), formatRate(r.TxBps))
		}
		nodes = append(nodes, demo.Record{
			ID:      "node-" + iface.Name,
			Name:    iface.Name,
			Status:  iface.State,
			Detail:  iface.Description,
			Related: "/interfaces/" + iface.Name,
			Values:  []string{via, det},
		})
	}
	if rSnap, ok := p.loadRoutingCached(ctx); ok {
		for i, nb := range rSnap.Neighbors {
			nodes = append(nodes, demo.Record{
				ID:      fmt.Sprintf("peer-%d", i),
				Name:    nb.Protocol + " " + nb.Peer,
				Status:  nb.State,
				Detail:  fmt.Sprintf("Routing peer %s (%s).", nb.Peer, nb.ASN),
				Related: "/routing",
				Values:  []string{nb.ASN, nb.State},
			})
		}
	}
	page.Sections[0].Records = nodes
	return page
}

func (p *Provider) servicesPage(ctx context.Context, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/services",
		Title:       "Services",
		Description: "Live NTP synchronization, router daemons, Kea DHCP pool utilization, Podman containers, IPsec/VRRP, and local DNS names.",
		Source:      "chronyc, systemd, Kea leases, podman.sock & config.boot",
		Sections:    slices.Clone(serviceSections),
	}
	sSnap := p.loadServicesCached(ctx)
	var recs []demo.Record
	activeDaemons := 0
	ntpOffset := "—"
	ntpStatus := "unknown"
	if c := sSnap.Chrony; c != nil {
		st := "Healthy"
		ntpStatus = "ok"
		if c.Stratum == 0 || c.Stratum >= 16 || c.Leap == "Not synchronised" {
			st = "Warning"
			ntpStatus = "warning"
		}
		ntpOffset = c.FormatOffset()
		recs = append(recs, demo.Record{
			ID:      "ntp-chrony",
			Name:    "NTP (chrony)",
			Status:  st,
			Detail:  fmt.Sprintf("Synchronized to %s (stratum %d, offset %s, skew %.3f ppm, leap %s).", c.Reference, c.Stratum, c.FormatOffset(), c.SkewPPM, c.Leap),
			Related: "/system",
			Values:  []string{c.FormatOffset() + " offset", fmt.Sprintf("Stratum %d · %s", c.Stratum, c.Reference)},
		})
	}
	for _, u := range sSnap.Units {
		st := "Healthy"
		if u.Active == "active" {
			activeDaemons++
		} else if u.Active == "failed" {
			st = "Warning"
		} else {
			st = "Stopped"
		}
		recs = append(recs, demo.Record{
			ID:      "unit-" + u.Unit,
			Name:    u.DisplayName,
			Status:  st,
			Detail:  u.Unit + " · " + u.Description,
			Related: u.Related,
			Values:  []string{u.Active + " (" + u.SubState + ")", u.Unit},
		})
	}
	page.Sections[0].Records = recs

	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	var ifaces []collect.Interface
	if hasSnap {
		ifaces = snap.Interfaces.Interfaces
	}

	// Tab 2: Kea / ISC DHCP pool utilization.
	pools := services.CollectDHCPPools(p.ConfigRoot, cfgRoot, time.Now().Unix())
	var dhcpMeters []demo.Meter
	for i, pool := range pools {
		id := fmt.Sprintf("dhcp-%d", i)
		page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
			ID:      id,
			Name:    pool.Network,
			Status:  pool.Status,
			Detail:  fmt.Sprintf("DHCPv4 pool %s (%s): %d active leases out of %d addresses (%.1f%%).", pool.Network, pool.Subnet, pool.ActiveLeases, pool.Capacity, pool.UtilizationPct),
			Related: "/clients",
			Values:  []string{pool.Subnet, fmt.Sprintf("%d / %d", pool.ActiveLeases, pool.Capacity), fmt.Sprintf("%.1f%%", pool.UtilizationPct)},
		})
		if pool.Capacity > 0 {
			dhcpMeters = append(dhcpMeters, demo.Meter{
				ID:       id,
				Label:    fmt.Sprintf("%s (%s)", pool.Network, pool.Subnet),
				Reading:  fmt.Sprintf("%d/%d (%.0f%%)", pool.ActiveLeases, pool.Capacity, pool.UtilizationPct),
				Value:    pool.ActiveLeases,
				Capacity: pool.Capacity,
			})
		}
	}
	if len(dhcpMeters) > 0 {
		page.Meters = map[string][]demo.Meter{"dhcp": dhcpMeters}
	}

	// Tab 3: Podman containers.
	fetchContainers := func(ctx context.Context) (containers.Snapshot, error) {
		if snap, ok := p.loadContainersCached(ctx); ok {
			return snap, nil
		}
		return containers.Snapshot{}, containers.ErrUnavailable
	}
	conts := services.CollectContainers(ctx, fetchContainers, cfgRoot)
	for i, ct := range conts {
		var st string
		switch strings.ToLower(ct.State) {
		case "running":
			st = "Running"
		case "configured":
			st = "Configured"
		default:
			st = "Stopped"
		}
		page.Sections[2].Records = append(page.Sections[2].Records, demo.Record{
			ID:      fmt.Sprintf("cont-%d", i),
			Name:    ct.Name,
			Status:  st,
			Detail:  fmt.Sprintf("Container %s (%s): %s via %s.", ct.Name, ct.Image, ct.Status, ct.Source),
			Related: demo.ContainersPath,
			Values:  []string{ct.Image, ct.Status, ct.Network, ct.Source},
		})
	}

	// Tab 4: VRRP groups & IPsec tunnels.
	vrrpGroups := services.CollectVRRP(cfgRoot, ifaces)
	for i, vg := range vrrpGroups {
		det := fmt.Sprintf("VRRP group %s (VRID %s, priority %s) on %s · VIPs: %s.", vg.Name, vg.VRID, vg.Priority, vg.Interface, strings.Join(vg.Addresses, ", "))
		rel := "/interfaces"
		if vg.Interface != "" {
			rel = "/interfaces/" + vg.Interface
		}
		page.Sections[3].Records = append(page.Sections[3].Records, demo.Record{
			ID:      fmt.Sprintf("vrrp-%d", i),
			Name:    "VRRP · " + vg.Name,
			Status:  vg.State,
			Detail:  det,
			Related: rel,
			Values:  []string{"VRRP", vg.Interface, fmt.Sprintf("VRID %s · %s", vg.VRID, strings.Join(vg.Addresses, ", "))},
		})
	}
	ipsecPeers := services.CollectIPsec(cfgRoot, ifaces)
	for i, ip := range ipsecPeers {
		target := ip.BindIface
		if target == "" {
			target = ip.LocalAddress
		}
		if target == "" {
			target = "—"
		}
		det := ip.Description
		if det == "" {
			det = fmt.Sprintf("IPsec peer %s (auth %s, local %s, bind %s). Secrets redacted.", ip.Name, ip.AuthMode, ip.LocalAddress, target)
		}
		rel := "/interfaces"
		if ip.BindIface != "" {
			rel = "/interfaces/" + ip.BindIface
		}
		page.Sections[3].Records = append(page.Sections[3].Records, demo.Record{
			ID:      fmt.Sprintf("ipsec-%d", i),
			Name:    "IPsec · " + ip.Name,
			Status:  ip.State,
			Detail:  det,
			Related: rel,
			Values:  []string{"IPsec", target, ip.AuthMode},
		})
	}

	// Tab 5: names this router defines itself.
	dns, note := localDNS(cfgRoot)
	page.Sections[4].Records = dns
	page.TabNotes = map[string]string{"dns": note}

	page.Summaries = map[string][]demo.KPI{
		"status": {
			{Name: "Active daemons", Value: fmt.Sprintf("%d", activeDaemons), Detail: fmt.Sprintf("%d tracked units", len(sSnap.Units)), Status: "ok"},
			{Name: "NTP offset", Value: ntpOffset, Detail: "chrony tracking", Status: ntpStatus},
			{Name: "DHCP pools", Value: fmt.Sprintf("%d", len(pools)), Detail: "configured subnets", Status: "ok"},
			{Name: "Containers / HA", Value: fmt.Sprintf("%d / %d", len(conts), len(vrrpGroups)+len(ipsecPeers)), Detail: "Podman · VRRP & IPsec", Status: "ok"},
		},
	}
	return page
}

// localDNS lists the names defined under `system static-host-mapping` and says
// who can resolve them: VyOS writes them to the hosts file, which the DNS
// forwarder serves to clients unless ignore-hosts-file is set.
func localDNS(cfg *vyosconfig.Node) ([]demo.Record, string) {
	hosts := vyosconfig.ExtractHostMappings(cfg)
	if len(hosts) == 0 {
		return nil, ""
	}
	recs := make([]demo.Record, 0, len(hosts))
	for _, h := range hosts {
		addrs, aliases := cmp.Or(strings.Join(h.Addresses, ", "), "—"), cmp.Or(strings.Join(h.Aliases, ", "), "—")
		recs = append(recs, demo.Record{
			ID: "host-" + h.Name, Name: h.Name, Status: "Configured",
			Detail: fmt.Sprintf("Static host mapping: %s → %s.", h.Name, addrs),
			Values: []string{addrs, aliases},
		})
	}
	forwarding := overviewChild(overviewChild(overviewChild(cfg, "service"), "dns"), "forwarding")
	switch {
	case forwarding == nil:
		return recs, "DNS forwarding is not configured, so only the router itself resolves these names."
	case overviewChild(forwarding, "ignore-hosts-file") != nil:
		return recs, "DNS forwarding is set to ignore-hosts-file, so only the router itself resolves these names."
	}
	return recs, "The router's DNS forwarder also answers these names for its clients."
}

func (p *Provider) loadNftCached(ctx context.Context) (probe.NftSnapshot, bool) {
	if p.Probe == nil {
		return probe.NftSnapshot{}, false
	}
	return cachedFetch(p, "probe:nft", 5*time.Second, &p.nftCache, &p.nftCachedAt, &p.hasNftCache, p.Probe.Nft, ctx)
}

func (p *Provider) loadConntrackCached(ctx context.Context) (probe.ConntrackSnapshot, bool) {
	if p.Probe == nil {
		return probe.ConntrackSnapshot{}, false
	}
	return cachedFetch(p, "probe:conntrack", 3*time.Second, &p.ctCache, &p.ctCachedAt, &p.hasCTCache,
		func(c context.Context) (probe.ConntrackSnapshot, error) { return p.Probe.Conntrack(c, 200) }, ctx)
}

func (p *Provider) loadQdiscsCached(ctx context.Context) ([]probe.Qdisc, bool) {
	if p.Probe == nil {
		return nil, false
	}
	return cachedFetch(p, "probe:qdiscs", 5*time.Second, &p.qdiscCache, &p.qdiscCachedAt, &p.hasQdiscCache, p.Probe.Qdiscs, ctx)
}

// loadContainersCached reads the probe's Podman snapshot at most every 10 s.
func (p *Provider) loadContainersCached(ctx context.Context) (containers.Snapshot, bool) {
	if p.Probe == nil {
		return containers.Snapshot{}, false
	}
	return cachedFetch(p, "probe:containers", 10*time.Second, &p.podCache, &p.podCachedAt, &p.hasPodCache, p.Probe.Containers, ctx)
}

// containersPage shows live Podman state, or the saved `container` configuration
// when vyview-probe cannot reach Podman.
func (p *Provider) containersPage(ctx context.Context) (demo.Page, error) {
	var live *containers.Snapshot
	if snap, ok := p.loadContainersCached(ctx); ok {
		live = &snap
	}
	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	page, ok := demo.ContainersPage(live, cfgRoot, time.Now())
	if !ok {
		return demo.Page{}, demo.ErrNotFound
	}
	return page, nil
}

func (p *Provider) containerDetailPage(ctx context.Context, name string) (demo.Page, error) {
	var live *containers.Snapshot
	if snap, ok := p.loadContainersCached(ctx); ok {
		live = &snap
	}
	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	page, ok := demo.ContainerDetailPage(live, cfgRoot, name, time.Now())
	if !ok {
		return demo.Page{}, demo.ErrNotFound
	}
	return page, nil
}

func (p *Provider) loadWGCached(ctx context.Context) (probe.WGSnapshot, bool) {
	if p.Probe == nil {
		return probe.WGSnapshot{}, false
	}
	return cachedFetch(p, "probe:wg", 5*time.Second, &p.wgCache, &p.wgCachedAt, &p.hasWGCache, p.Probe.WireGuard, ctx)
}

func (p *Provider) loadModuleCached(ctx context.Context, iface string) (probe.ModuleInfo, bool) {
	if p.Probe == nil {
		return probe.ModuleInfo{}, false
	}
	p.cacheMu.Lock()
	if c, ok := p.modCache[iface]; ok && time.Since(c.at) < 30*time.Second {
		p.cacheMu.Unlock()
		return c.info, c.ok
	}
	p.cacheMu.Unlock()
	info, err := p.Probe.Module(ctx, iface)
	ok := err == nil
	p.cacheMu.Lock()
	if p.modCache == nil {
		p.modCache = make(map[string]cachedModule)
	}
	p.modCache[iface] = cachedModule{info: info, ok: ok, at: time.Now()}
	p.cacheMu.Unlock()
	return info, ok
}

func (p *Provider) conntrackPage(ctx context.Context) demo.Page {
	return conntrackView(p.loadConntrackCached(ctx))
}

func conntrackView(ct probe.ConntrackSnapshot, ok bool) demo.Page {
	page := demo.Page{
		Path:        "/conntrack",
		Title:       "conntrack",
		Description: "Live kernel connection-tracking table and offload path.",
		Source:      "/proc/net/nf_conntrack via vyview-probe",
		Sections: []demo.Section{
			{ID: "flows", Title: "Active flows", Columns: []string{"Protocol", "Source", "Destination", "Path"}},
		},
	}
	if !ok {
		page.Description = "Conntrack table unavailable (start vyview-probe service for CAP_NET_ADMIN read access)."
		page.Source = "vyview-probe offline"
		return page
	}
	offloadPct := 0.0
	if ct.Total > 0 {
		offloadPct = 100.0 * float64(ct.Offloaded) / float64(ct.Total)
	}
	page.Summaries = map[string][]demo.KPI{
		"flows": {
			{Name: "Total flows", Value: formatCount(uint64(max(ct.Total, 0))), Detail: fmt.Sprintf("showing top %d", len(ct.Flows)), Status: "ok"},
			{Name: "Offloaded", Value: fmt.Sprintf("%.1f%%", offloadPct), Detail: fmt.Sprintf("%d HW · %d FT", ct.HardwareOffload, ct.Offloaded-ct.HardwareOffload), Status: "ok"},
			{Name: "Software", Value: formatCount(uint64(max(ct.Software, 0))), Detail: "kernel conntrack", Status: "ok"},
		},
	}
	for i, fl := range ct.Flows {
		det := fmt.Sprintf("%s %s %s → %s (reply %s → %s, TTL %ds, path %s).",
			fl.Family, fl.Protocol, fl.Src, fl.Dst, fl.ReplySrc, fl.ReplyDst, fl.Timeout, fl.Path)
		page.Sections[0].Records = append(page.Sections[0].Records, demo.Record{
			ID:      fmt.Sprintf("ct-%d", i),
			Name:    fmt.Sprintf("%s · %s", fl.Protocol, fl.State),
			Status:  fl.Path,
			Detail:  det,
			Related: "/dataplane",
			Values:  []string{fl.Protocol, fl.Src, fl.Dst, fl.Path},
		})
	}
	return page
}

func (p *Provider) natRules() []vyosconfig.NATRule {
	cfg, ok := p.loadConfigCached()
	if !ok {
		return nil
	}
	return vyosconfig.ExtractNATRules(cfg.Root)
}

// natView shows the configured rules and, when conntrack is readable, the
// translations it currently holds. The two are never derived from each other.
func natView(ct probe.ConntrackSnapshot, hasConntrack bool, rules []vyosconfig.NATRule) demo.Page {
	page := demo.Page{Path: "/nat", Title: "nat", Summaries: map[string][]demo.KPI{}}
	var about, sources []string
	if len(rules) > 0 {
		about = append(about, "NAT rules from the saved configuration")
		sources = append(sources, "/config/config.boot (nat, nat66, nat64)")
		page.Sections = append(page.Sections, natRuleSection(rules))
	}
	if hasConntrack {
		about = append(about, "SNAT and DNAT translations observed in live connection-tracking entries")
		sources = append(sources, "/proc/net/nf_conntrack via vyview-probe")
		page.Sections = append(page.Sections, natTranslationSection(ct))
		page.Summaries["translations"] = []demo.KPI{
			{Name: "NAT translations", Value: formatCount(uint64(max(ct.NATCount, 0))), Detail: "observed in the full conntrack table", Status: "ok"},
		}
	}
	page.Description = strings.Join(about, "; ") + "."
	page.Source = strings.Join(sources, " & ")
	return page
}

func natRuleSection(rules []vyosconfig.NATRule) demo.Section {
	sec := demo.Section{ID: "rules", Title: "Rules", Columns: []string{"Interface", "Protocol", "Source", "Destination", "Translation", "Description"}}
	for _, r := range rules {
		status := "Configured"
		switch {
		case r.Disabled:
			status = "Disabled"
		case r.Exclude:
			status = "Excluded"
		}
		sec.Records = append(sec.Records, demo.Record{
			ID:     strings.ToLower(r.Root + "-" + r.Kind + "-" + r.ID),
			Name:   "Rule " + r.ID,
			Status: status,
			Group:  r.Kind + " " + r.Family(),
			Detail: fmt.Sprintf("%s %s rule %s on %s: %s → %s, translation: %s.", r.Kind, r.Family(), r.ID, r.Interface, r.Source, r.Destination, r.Translation),
			Values: []string{r.Interface, r.Protocol, r.Source, r.Destination, r.Translation, cmp.Or(r.Description, "—")},
		})
	}
	return sec
}

func natTranslationSection(ct probe.ConntrackSnapshot) demo.Section {
	sec := demo.Section{ID: "translations", Title: "Translations", Columns: []string{"Type", "Protocol", "Source", "Destination", "Translation", "Path"}}
	for i, fl := range ct.Flows {
		if fl.NAT == "" {
			continue
		}
		kind, translated, _ := strings.Cut(fl.NAT, " → ")
		sec.Records = append(sec.Records, demo.Record{
			ID:      fmt.Sprintf("nat-%d", i),
			Name:    kind,
			Status:  fl.State,
			Detail:  fmt.Sprintf("%s observed from %s to %s, translating to %s.", kind, fl.Src, fl.Dst, translated),
			Related: "/conntrack",
			Values:  []string{kind, fl.Protocol, fl.Src, fl.Dst, translated, fl.Path},
		})
	}
	return sec
}

func (p *Provider) qosPage(ctx context.Context) demo.Page {
	page := demo.Page{
		Path:        "/qos",
		Title:       "QoS",
		Description: "Live Linux traffic-control (tc) qdiscs, packet drops, overlimits, and backlog per interface.",
		Source:      "tc qdisc JSON via vyview-probe",
		Sections: []demo.Section{
			{ID: "queues", Title: "Qdiscs & queues", Columns: []string{"Qdisc", "Packets", "Bytes", "Drops", "Backlog", "ECN"}},
		},
	}
	qdiscs, ok := p.loadQdiscsCached(ctx)
	if !ok {
		page.Description = "QoS qdisc counters unavailable (start vyview-probe service)."
		page.Source = "vyview-probe offline"
		return page
	}
	for i, q := range qdiscs {
		st := "Healthy"
		if q.Drops > 0 || q.Overlimits > 0 {
			st = "Warning"
		}
		ecn := "No"
		if q.ECN {
			ecn = "Yes"
		}
		name := q.Dev
		if q.Parent != "" {
			name += " (" + q.Parent + ")"
		}
		page.Sections[0].Records = append(page.Sections[0].Records, demo.Record{
			ID:      fmt.Sprintf("qd-%d", i),
			Name:    name,
			Status:  st,
			Detail:  fmt.Sprintf("%s qdisc handle %s on %s: %s packets, %d drops, %d overlimits.", q.Kind, q.Handle, q.Dev, formatCount(q.Packets), q.Drops, q.Overlimits),
			Related: "/interfaces/" + q.Dev,
			Values:  []string{q.Kind, formatCount(q.Packets), formatBytes(q.Bytes), formatCount(q.Drops), formatBytes(q.Backlog), ecn},
		})
	}
	return page
}

func (p *Provider) wireguardPage(ctx context.Context) demo.Page {
	return wireguardView(p.loadWGCached(ctx))
}

func wireguardView(wg probe.WGSnapshot, ok bool) demo.Page {
	page := demo.Page{
		Path:        "/vpn/wireguard",
		Title:       "WireGuard",
		Description: "Live WireGuard tunnels and peers (private keys and preshared keys are discarded at the probe boundary).",
		Source:      "wg dump via vyview-probe (public metadata only)",
		Sections: []demo.Section{
			{ID: "peers", Title: "Peers", Columns: []string{"Tunnel", "Public key", "Endpoint", "Allowed IPs", "Handshake", "RX / TX", "Keepalive"}},
			{ID: "tunnels", Title: "Tunnels", Columns: []string{"Public key", "Listen port", "Peers"}},
		},
	}
	if !ok {
		page.Description = "WireGuard probe unavailable (start vyview-probe service)."
		page.Source = "vyview-probe offline"
		return page
	}
	for i, peer := range wg.Peers {
		st := "Healthy"
		hsStr := "Never"
		if peer.HandshakeAgeSec >= 0 {
			hsStr = formatAgeSec(peer.HandshakeAgeSec)
			if peer.HandshakeAgeSec > 180 {
				st = "Stale"
			}
		} else {
			st = "Idle"
		}
		pubShort := peer.PublicKey
		if len(pubShort) > 16 {
			pubShort = pubShort[:12] + "…"
		}
		page.Sections[0].Records = append(page.Sections[0].Records, demo.Record{
			ID:      fmt.Sprintf("wgp-%d", i),
			Name:    pubShort,
			Status:  st,
			Detail:  fmt.Sprintf("Peer %s on %s (endpoint %s, allowed %s).", peer.PublicKey, peer.Interface, peer.Endpoint, peer.AllowedIPs),
			Related: "/interfaces/" + peer.Interface,
			Values:  []string{peer.Interface, pubShort, peer.Endpoint, peer.AllowedIPs, hsStr, formatBytes(peer.RxBytes) + " / " + formatBytes(peer.TxBytes), peer.PersistentKeepalv},
		})
	}
	for _, iface := range wg.Interfaces {
		pubShort := iface.PublicKey
		if len(pubShort) > 16 {
			pubShort = pubShort[:12] + "…"
		}
		page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
			ID:      "wgi-" + iface.Name,
			Name:    iface.Name,
			Status:  "Up",
			Detail:  fmt.Sprintf("WireGuard interface %s listening on UDP %d (%d peers). Private key never read.", iface.Name, iface.ListenPort, iface.Peers),
			Related: "/interfaces/" + iface.Name,
			Values:  []string{pubShort, fmt.Sprintf("%d", iface.ListenPort), fmt.Sprintf("%d", iface.Peers)},
		})
	}
	return page
}

func (p *Provider) loadDataplaneCached(ctx context.Context) (probe.DataplaneSnapshot, bool) {
	if p.Probe == nil {
		return probe.DataplaneSnapshot{}, false
	}
	return cachedFetch(p, "probe:dataplane", 5*time.Second, &p.dpCache, &p.dpCachedAt, &p.hasDPCache, p.Probe.Dataplane, ctx)
}

func (p *Provider) dataplanePage(ctx context.Context, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/dataplane",
		Title:       "Dataplane & Offload",
		Description: "Observed dataplane counters and configured flowtables. Hardware telemetry appears only when its source is available.",
		Source:      "Available kernel / probe sources & VyOS configuration",
		Sections: []demo.Section{
			{ID: "offload", Title: "Acceleration & offload", Columns: []string{"Mode / Reading", "Detail"}},
			{ID: "bman", Title: "FMan / BMan ports", Columns: []string{"BMan free", "Per-CPU pools", "Congestion", "FMan errors"}},
			{ID: "fallbacks", Title: "Offload fallbacks", Columns: []string{"Count", "Explanation"}},
		},
	}
	var recs []demo.Record
	var meters []demo.Meter
	var kpis []demo.KPI

	dp, hasDP := p.loadDataplaneCached(ctx)

	// 1. NXP LS1046A ASK2 Generic Netlink engine + FMan MURAM.
	if hasDP && dp.ASK2 != nil {
		a := dp.ASK2
		kpis = append(kpis, demo.KPI{
			Name:   "ASK2 engine",
			Value:  fmt.Sprintf("%s flows", formatCount(a.NumFlows)),
			Detail: fmt.Sprintf("%s · ucode %s · max %s", a.DriverVersion, a.UcodeVersion, formatCount(a.MaxFlows)),
			Status: "ok",
		})
		recs = append(recs, demo.Record{
			ID:      "ask2-engine",
			Name:    "ASK2 Hardware Offload (" + a.DriverVersion + ")",
			Status:  "Active",
			Detail:  fmt.Sprintf("FMan ucode %s (%d FMan, capabilities 0x%x, policy epoch %d, %d unresolved flows).", a.UcodeVersion, a.NumFMan, a.Capabilities, a.PolicyEpoch, a.UnresolvedFlows),
			Related: "/conntrack",
			Values:  []string{fmt.Sprintf("%s / %s flows", formatCount(a.NumFlows), formatCount(a.MaxFlows)), fmt.Sprintf("ucode %s · epoch %d", a.UcodeVersion, a.PolicyEpoch)},
		})

		if a.MURAMTotal > 0 {
			var used uint64
			if a.MURAMTotal > a.MURAMFree {
				used = a.MURAMTotal - a.MURAMFree
			}
			usedPct := 100.0 * float64(used) / float64(a.MURAMTotal)
			st := "Active"
			kpiSt := "ok"
			if usedPct >= 85 {
				st = "Warning"
				kpiSt = "warning"
			}
			kpis = append(kpis, demo.KPI{
				Name:   "FMan MURAM",
				Value:  fmt.Sprintf("%.1f%%", usedPct),
				Detail: fmt.Sprintf("%s free of %s", formatBytes(a.MURAMFree), formatBytes(a.MURAMTotal)),
				Status: kpiSt,
			})
			recs = append(recs, demo.Record{
				ID:      "ask2-muram",
				Name:    "FMan MURAM",
				Status:  st,
				Detail:  fmt.Sprintf("FMan internal MURAM: %s flow table, %s free out of %s total (%.1f%% used).", formatBytes(a.MURAMFlowBytes), formatBytes(a.MURAMFree), formatBytes(a.MURAMTotal), usedPct),
				Related: "/dataplane",
				Values:  []string{fmt.Sprintf("%.1f%% used", usedPct), fmt.Sprintf("%s flow table · %s free", formatBytes(a.MURAMFlowBytes), formatBytes(a.MURAMFree))},
			})
			meters = append(meters, demo.Meter{
				ID:       "ask2-muram",
				Label:    "FMan MURAM used",
				Reading:  fmt.Sprintf("%s / %s (%.1f%%)", formatBytes(used), formatBytes(a.MURAMTotal), usedPct),
				Value:    clampUint64ToInt(used),
				Capacity: clampUint64ToInt(a.MURAMTotal),
			})
		}

		// Tab 3: ASK2 why-not-offloaded fallback counters.
		fb := a.Fallbacks
		for _, item := range []struct {
			id, name, desc string
			val            uint64
		}{
			{"fb-adm", "Admission gate", "Flows waiting for admission packet threshold before hardware offload.", fb.AdmissionGate},
			{"fb-pol", "Policy fenced", "Flows skipped while firewall/routing policy epoch updates.", fb.PolicyFenced},
			{"fb-proto", "Unsupported protocol", "Non-TCP/UDP or non-offloadable L4 protocols handled in software.", fb.UnsupportedProto},
			{"fb-act", "Unsupported action", "Flows requiring software NAT/ALG/helper or unsupported nftables action.", fb.UnsupportedAction},
			{"fb-neigh", "Neighbor unresolved", "Flows awaiting ARP/NDP L2 neighbor resolution before programming FMan.", fb.NeighUnresolved},
			{"fb-port", "Port unengaged", "Flows traversing interfaces not engaged in ASK2 hardware acceleration.", fb.PortUnengaged},
			{"fb-max", "Max flow capacity", "Flows rejected because ASK2 hardware flow table reached capacity.", fb.MaxFlows},
			{"fb-hw", "Hardware error", "Flows that failed FMan/CDX hardware programming.", fb.HWError},
		} {
			st := "OK"
			if item.val > 0 && (item.id == "fb-hw" || item.id == "fb-max") {
				st = "Warning"
			} else if item.val > 0 {
				st = "Observed"
			}
			page.Sections[2].Records = append(page.Sections[2].Records, demo.Record{
				ID:      item.id,
				Name:    item.name,
				Status:  st,
				Detail:  item.desc,
				Related: "/conntrack",
				Values:  []string{formatCount(item.val), item.desc},
			})
		}
	}

	// 2. DPAA BMan buffer pools & QMan congestion (Tab 2 + KPI).
	if hasDP && len(dp.Ports) > 0 {
		var totalBPool uint64
		var congestedPorts int
		for _, ps := range dp.Ports {
			totalBPool += ps.BPoolTotal
			if ps.Congested {
				congestedPorts++
			}
			cpuParts := make([]string, len(ps.BPoolPerCPU))
			for i, v := range ps.BPoolPerCPU {
				cpuParts[i] = fmt.Sprintf("C%d:%d", i, v)
			}
			cpuStr := strings.Join(cpuParts, " ")
			if cpuStr == "" {
				cpuStr = "—"
			}
			congStr := "Clear"
			st := "Healthy"
			if ps.Congested {
				congStr = fmt.Sprintf("CONGESTED (%d ms)", ps.CongestionMS)
				st = "Warning"
			} else if ps.EnteredCongestion > 0 {
				congStr = fmt.Sprintf("%d events (%d ms)", ps.EnteredCongestion, ps.CongestionMS)
			}
			errTotal := ps.RxDMAErr + ps.RxPhysErr + ps.RxSizeErr + ps.RxHdrErr
			errStr := "0"
			if errTotal > 0 {
				errStr = fmt.Sprintf("%d (dma:%d phys:%d size:%d hdr:%d)", errTotal, ps.RxDMAErr, ps.RxPhysErr, ps.RxSizeErr, ps.RxHdrErr)
				st = "Warning"
			}
			page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
				ID:      "bman-" + ps.Port,
				Name:    ps.Port,
				Status:  st,
				Detail:  fmt.Sprintf("DPAA FMan/BMan port %s: %s free buffers (%s), congestion %s, FMan RX errors %s.", ps.Port, formatCount(ps.BPoolTotal), cpuStr, congStr, errStr),
				Related: "/interfaces/" + ps.Port,
				Values:  []string{formatCount(ps.BPoolTotal), cpuStr, congStr, errStr},
			})
		}
		bpSt := "ok"
		if congestedPorts > 0 {
			bpSt = "warning"
		}
		kpis = append(kpis, demo.KPI{
			Name:   "BMan buffer pools",
			Value:  formatCount(totalBPool),
			Detail: fmt.Sprintf("across %d DPAA ports · %d congested", len(dp.Ports), congestedPorts),
			Status: bpSt,
		})
	}

	// 3. DPAA WireGuard Fast-Path & CAAM-QI Hardware Crypto.
	if hasDP && dp.WGFP != nil {
		w := dp.WGFP
		st := "Active"
		if w.XmitFail > 0 || w.PoolFailed > 0 {
			st = "Warning"
		}
		mode := "Direct"
		if w.Threaded {
			mode = fmt.Sprintf("Threaded · batch %d", w.TxBatch)
		}
		recs = append(recs, demo.Record{
			ID:      "dpaa-wgfp",
			Name:    "WireGuard DPAA fast-path (dpaa_wgfp)",
			Status:  st,
			Detail:  fmt.Sprintf("Hardware-assisted WireGuard TX/RX path (%s): %s TX ok, %d TX fail, %d pool fail, %d RX ERN.", mode, formatCount(w.XmitOK), w.XmitFail, w.PoolFailed, w.RxERN),
			Related: "/vpn/wireguard",
			Values:  []string{fmt.Sprintf("%s TX ok", formatCount(w.XmitOK)), fmt.Sprintf("%s · %d fail", mode, w.XmitFail+w.PoolFailed)},
		})
	}
	if hasDP && dp.CAAM != nil && dp.CAAM.Available {
		recs = append(recs, demo.Record{
			ID:      "caam-crypto",
			Name:    "NXP CAAM-QI Hardware Crypto",
			Status:  "Active",
			Detail:  fmt.Sprintf("%d kernel CAAM crypto drivers registered (%d Queue Interface / QI hardware offload pipelines for IPsec/TLS/AEAD).", dp.CAAM.DriverCount, dp.CAAM.QICount),
			Related: "/services?tab=ha",
			Values:  []string{fmt.Sprintf("%d QI pipelines", dp.CAAM.QICount), fmt.Sprintf("%d total CAAM drivers", dp.CAAM.DriverCount)},
		})
	}

	// 4. Conntrack offload share, nftables flowtables, and conntrack occupancy (works on all routers including x86_64).
	if ct, ok := p.loadConntrackCached(ctx); ok && ct.Total > 0 {
		offPct := 100.0 * float64(ct.Offloaded) / float64(ct.Total)
		swPct := 100.0 - offPct
		kpis = append(kpis, demo.KPI{
			Name:   "Offloaded flows",
			Value:  fmt.Sprintf("%.1f%%", offPct),
			Detail: fmt.Sprintf("%d HW · %d FT · %d SW", ct.HardwareOffload, ct.Offloaded-ct.HardwareOffload, ct.Software),
			Status: "ok",
		})
		recs = append(recs,
			demo.Record{
				ID: "hardware", Name: "Offloaded flows", Status: "Active",
				Detail:  fmt.Sprintf("%d hardware + %d flowtable offloaded out of %d active conntrack flows.", ct.HardwareOffload, ct.Offloaded-ct.HardwareOffload, ct.Total),
				Related: "/conntrack", Values: []string{fmt.Sprintf("%.1f%%", offPct), fmt.Sprintf("%d flows", ct.Offloaded)},
			},
			demo.Record{
				ID: "software", Name: "Software path", Status: "Active",
				Detail:  fmt.Sprintf("%d flows handled by kernel software path.", ct.Software),
				Related: "/conntrack", Values: []string{fmt.Sprintf("%.1f%%", swPct), fmt.Sprintf("%d flows", ct.Software)},
			},
		)
		page.SplitMeters = map[string]*demo.SplitMeter{
			"offload": {
				Title:        "Offloaded vs. Software share",
				LeftID:       "hardware",
				LeftLabel:    "Offloaded",
				LeftReading:  fmt.Sprintf("%.1f%%", offPct),
				LeftDetail:   fmt.Sprintf("%s flows", formatCount(uint64(max(ct.Offloaded, 0)))),
				RightID:      "software",
				RightLabel:   "Software",
				RightReading: fmt.Sprintf("%.1f%%", swPct),
				RightDetail:  fmt.Sprintf("%s flows", formatCount(uint64(max(ct.Software, 0)))),
				LeftPct:      offPct,
			},
		}
	}
	if cfg, ok := p.loadConfigCached(); ok {
		_, tables, delay := vyosconfig.ExtractFirewall(cfg.Root)
		for _, ft := range tables {
			det := "Devices: " + strings.Join(ft.Interfaces, ", ")
			if delay != "" {
				det += " · delay " + delay + " ms"
			}
			recs = append(recs, demo.Record{
				ID:      "dp-" + ft.Name,
				Name:    "Flowtable " + ft.Name,
				Status:  "Configured",
				Detail:  "Kernel netfilter flowtable configured in VyOS firewall.",
				Related: "/firewall",
				Values:  []string{ft.Offload + " offload", det},
			})
		}
	}
	if hasSnap && snap.System.Conntrack != nil && snap.System.Conntrack.Max > 0 {
		ct := snap.System.Conntrack
		pct := 100.0 * float64(ct.Count) / float64(ct.Max)
		recs = append(recs, demo.Record{
			ID:      "dp-conntrack",
			Name:    "Conntrack table",
			Status:  "Active",
			Detail:  fmt.Sprintf("%s of %s max conntrack entries (%.1f%%).", formatCount(ct.Count), formatCount(ct.Max), pct),
			Related: "/conntrack",
			Values:  []string{formatCount(ct.Count), fmt.Sprintf("of %s (%.1f%%)", formatCount(ct.Max), pct)},
		})
	}
	page.Sections[0].Records = recs
	if len(meters) > 0 {
		page.Meters = map[string][]demo.Meter{"offload": meters}
	}
	if len(kpis) > 0 {
		page.Summaries = map[string][]demo.KPI{"offload": kpis}
	}
	sections := page.Sections[:0]
	for _, section := range page.Sections {
		if len(section.Records) > 0 {
			sections = append(sections, section)
		}
	}
	page.Sections = sections
	return page
}

func formatAgeSec(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds ago", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm ago", sec/60)
	case sec < 86400:
		return fmt.Sprintf("%dh ago", sec/3600)
	default:
		return fmt.Sprintf("%dd ago", sec/86400)
	}
}

func (p *Provider) diagnosticsPage(rangeID string, snap ring.Snapshot, hasSnap bool) demo.Page {
	page := demo.Page{
		Path:        "/diagnostics",
		Title:       "Diagnostics",
		Description: "Live WAN connectivity chain and scheduled gateway, DNS, and upstream reachability probes.",
		Source:      "Scheduled 15 s ICMP/DNS/TCP probes (in-RAM history)",
		Sections:    slices.Clone(probeSections),
	}

	var ds diag.Snapshot
	if p.Diag != nil {
		ds = p.Diag.Latest()
	}

	// Build 4-step WAN connectivity chain ("Why is my internet not working?").
	wan := (*collect.Interface)(nil)
	if hasSnap {
		wan = pickWAN(snap.Interfaces)
	}
	linkStatus, linkReading, linkDetail, linkTarget := "Unknown", "Not observed", "No default-route interface in the latest sample.", "—"
	if wan != nil {
		linkTarget = wan.Name
		if wan.LinkUp {
			linkStatus = "Healthy"
			linkReading = "Link Up"
			if wan.SpeedMbps > 0 {
				linkReading = fmt.Sprintf("Up · %s", formatSpeedShort(wan.SpeedMbps))
			}
			linkDetail = fmt.Sprintf("Physical carrier up on %s (%s, MTU %d).", wan.Name, wan.Kind, wan.MTU)
		} else {
			linkStatus = "Failed"
			linkReading = "Link Down"
			linkDetail = fmt.Sprintf("No carrier on %s (%s).", wan.Name, wan.SL)
		}
	}

	ipStatus, ipReading, ipDetail, ipTarget := "Warning", "Unassigned", "No IP address or default route present.", "—"
	if hasSnap && snap.Interfaces.DefaultRoute != nil {
		dr := snap.Interfaces.DefaultRoute
		ipTarget = dr.IfName
		gw := dr.Gateway
		if gw == "" {
			gw = "point-to-point"
		}
		var addrStr string
		if wan != nil && len(wan.Addresses) > 0 {
			addrStr = wan.Addresses[0].CIDR
		}
		ipStatus = "Healthy"
		ipReading = "Default route via " + gw
		ipDetail = fmt.Sprintf("IPv%d default route via %s on %s (%s).", dr.Family, gw, dr.IfName, addrStr)
	}

	gwStatus, gwReading, gwDetail, gwTarget := "Pending", "Collecting…", "Waiting for first scheduled probe cycle.", "—"
	dnsStatus, dnsReading, dnsDetail, dnsTarget := "Pending", "Collecting…", "Waiting for first scheduled DNS check.", "—"
	upStatus, upReading, upDetail, upTarget := "Pending", "Collecting…", "Waiting for first upstream probe.", "1.1.1.1"
	if ds.HasRun {
		gwStatus, gwReading, gwDetail, gwTarget = summarizeProbe(ds.Gateway)
		dnsStatus, dnsReading, dnsDetail, dnsTarget = summarizeProbe(ds.DNS)
		upStatus, upReading, upDetail, upTarget = summarizeProbe(ds.Upstream)
	}

	page.Summaries = map[string][]demo.KPI{
		"chain": {
			{Name: "Gateway RTT", Value: gwReading, Detail: gwTarget, Status: diagKPIStatus(gwStatus)},
			{Name: "Gateway loss", Value: formatLossKPI(ds.Gateway, ds.HasRun), Detail: ds.Gateway.Method, Status: diagLossKPIStatus(ds.Gateway, ds.HasRun)},
			{Name: "DNS latency", Value: dnsReading, Detail: dnsTarget, Status: diagKPIStatus(dnsStatus)},
			{Name: "Upstream RTT", Value: upReading, Detail: upTarget, Status: diagKPIStatus(upStatus)},
		},
	}

	page.Sections[0].Records = []demo.Record{
		{ID: "step-link", Name: "1. Physical WAN link", Status: linkStatus, Detail: linkDetail, Related: "/interfaces", Values: []string{linkTarget, linkReading, linkDetail}},
		{ID: "step-route", Name: "2. WAN IP & default route", Status: ipStatus, Detail: ipDetail, Related: "/routing", Values: []string{ipTarget, ipReading, ipDetail}},
		{ID: "step-gw", Name: "3. Default gateway", Status: gwStatus, Detail: gwDetail, Related: "/interfaces", Values: []string{gwTarget, gwReading, gwDetail}},
		{ID: "step-dns", Name: "4. DNS resolver", Status: dnsStatus, Detail: dnsDetail, Related: "/services", Values: []string{dnsTarget, dnsReading, dnsDetail}},
		{ID: "step-upstream", Name: "5. Upstream internet", Status: upStatus, Detail: upDetail, Related: "/health", Values: []string{upTarget, upReading, upDetail}},
	}

	if ds.HasRun {
		for idx, pr := range []diag.ProbeResult{ds.Gateway, ds.DNS, ds.Upstream} {
			st, avgStr, det, tgt := summarizeProbe(pr)
			minMax := "—"
			if pr.Reachable {
				minMax = fmt.Sprintf("%.1f / %.1f ms", pr.MinMS, pr.MaxMS)
			}
			lossStr := "—"
			if pr.LossMeasured {
				lossStr = fmt.Sprintf("%.0f%%", pr.LossPct)
			}
			probeDetail := "—"
			if !pr.HasData || !pr.Reachable {
				if pr.Detail != "" {
					probeDetail = pr.Detail
				}
			}
			page.Sections[1].Records = append(page.Sections[1].Records, demo.Record{
				ID:      fmt.Sprintf("target-%d", idx),
				Name:    pr.Name,
				Status:  st,
				Detail:  det,
				Related: "/diagnostics",
				Values:  []string{tgt, pr.Method, avgStr, minMax, lossStr, probeDetail},
			})
		}
		for idx, ev := range ds.History {
			page.Sections[2].Records = append(page.Sections[2].Records, demo.Record{
				ID:      fmt.Sprintf("hist-%d", idx),
				Name:    ev.Target,
				Status:  ev.Status,
				Detail:  ev.Detail,
				Related: "/diagnostics",
				Values:  []string{ev.Time.Format("15:04:05"), ev.Summary},
			})
		}
	}

	if p.Diag != nil {
		page.Series = map[string]*demo.Series{
			"chain": {
				Title:  "Probe latency · Gateway / Upstream / DNS",
				Unit:   "ms",
				Metric: "diag:rtt",
				Mode:   "line",
			},
		}
	}
	return page
}

func summarizeProbe(pr diag.ProbeResult) (status, reading, detail, target string) {
	target = pr.Target
	if target == "" {
		target = "—"
	}
	detail = pr.Detail
	if !pr.HasData {
		return "Warning", "Unavailable", detail, target
	}
	if !pr.Reachable {
		return "Failed", "Unreachable", detail, target
	}
	reading = fmt.Sprintf("%.1f ms", pr.AvgMS)
	if pr.LossPct > 0 || pr.AvgMS > 150 {
		return "Degraded", reading, detail, target
	}
	return "Healthy", reading, detail, target
}

func diagKPIStatus(st string) string {
	switch st {
	case "Healthy":
		return "ok"
	case "Pending":
		return "unknown"
	default:
		return "warning"
	}
}

func formatLossKPI(pr diag.ProbeResult, hasRun bool) string {
	if !hasRun || !pr.LossMeasured {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", pr.LossPct)
}

func diagLossKPIStatus(pr diag.ProbeResult, hasRun bool) string {
	if !hasRun || !pr.LossMeasured {
		return "unknown"
	}
	if pr.LossPct > 0 {
		return "warning"
	}
	return "ok"
}

func pickWAN(snap collect.InterfaceSnapshot) *collect.Interface {
	if snap.DefaultRoute != nil && snap.DefaultRoute.IfName != "" {
		for i := range snap.Interfaces {
			if snap.Interfaces[i].Name == snap.DefaultRoute.IfName {
				return &snap.Interfaces[i]
			}
		}
	}
	return nil
}

func firstAddrOfScope(addrs []collect.Address, scope string) *collect.Address {
	for i := range addrs {
		if addrs[i].Scope == scope {
			return &addrs[i]
		}
	}
	return nil
}

func buildErrorNote(c collect.Counters, r ring.InterfaceRates) (note string, errs, drops int) {
	rxErr := r.RxErrWin
	txErr := r.TxErrWin
	if rxErr == 0 && c.RxErrors > 0 {
		rxErr = c.RxErrors
	}
	if txErr == 0 && c.TxErrors > 0 {
		txErr = c.TxErrors
	}
	rxDrop := r.RxDropWin
	txDrop := r.TxDropWin

	errs = clampUint64ToInt(rxErr + txErr)
	drops = clampUint64ToInt(rxDrop + txDrop)
	var parts []string
	if rxErr > 0 {
		parts = append(parts, fmt.Sprintf("%d rx err", rxErr))
	}
	if txErr > 0 {
		parts = append(parts, fmt.Sprintf("%d tx err", txErr))
	}
	if rxDrop > 0 {
		parts = append(parts, fmt.Sprintf("%d rx drop", rxDrop))
	}
	if txDrop > 0 {
		parts = append(parts, fmt.Sprintf("%d tx drop", txDrop))
	}
	return strings.Join(parts, " · "), errs, drops
}

func formatLinkSummary(iface collect.Interface) string {
	switch iface.Kind {
	case "VLAN":
		if iface.VLANID > 0 {
			return fmt.Sprintf("802.1Q · ID %d", iface.VLANID)
		}
		return "802.1Q"
	case "PPPoE":
		if iface.Parent != "" {
			return "PPPoE · " + iface.Parent
		}
		return "PPPoE"
	case "Loopback":
		return "Virtual"
	case "WireGuard", "IPsec", "Tunnel":
		return "L3 overlay"
	}
	if !iface.LinkUp {
		if iface.AdminUp {
			return "No carrier"
		}
		return "Admin down"
	}
	if iface.SpeedMbps > 0 {
		sp := formatSpeedShort(iface.SpeedMbps)
		if iface.Duplex != "" {
			sp += " " + iface.Duplex
		}
		return sp
	}
	if iface.Qdisc != "" {
		return iface.Qdisc
	}
	return "Virtual"
}

func interfaceIcon(kind string) string {
	switch kind {
	case "Ethernet":
		return "icon-ethernet"
	case "VLAN":
		return "icon-vlan"
	case "PPPoE":
		return "icon-plug"
	case "Bridge":
		return "icon-bridge"
	case "Bond":
		return "icon-link"
	case "WireGuard":
		return "icon-vpn"
	case "IPsec":
		return "icon-shield"
	case "Loopback":
		return "icon-refresh"
	default:
		return "icon-ethernet"
	}
}

func formatSpeedShort(mbps int) string {
	switch {
	case mbps <= 0:
		return "—"
	case mbps >= 1000 && mbps%1000 == 0:
		return fmt.Sprintf("%dG", mbps/1000)
	case mbps >= 1000:
		return fmt.Sprintf("%.1fG", float64(mbps)/1000.0)
	default:
		return fmt.Sprintf("%dM", mbps)
	}
}

func formatRate(bps float64) string {
	switch {
	case bps >= 1_000_000_000:
		return fmt.Sprintf("%.2f Gb/s", bps/1_000_000_000)
	case bps >= 100_000_000:
		return fmt.Sprintf("%.0f Mb/s", bps/1_000_000)
	case bps >= 1_000_000:
		return fmt.Sprintf("%.1f Mb/s", bps/1_000_000)
	case bps >= 1_000:
		return fmt.Sprintf("%.1f kb/s", bps/1_000)
	default:
		return fmt.Sprintf("%.0f b/s", bps)
	}
}

func formatPps(pps float64) string {
	switch {
	case pps >= 1_000_000:
		return fmt.Sprintf("%.1f M/s", pps/1_000_000)
	case pps >= 1_000:
		return fmt.Sprintf("%.1f k/s", pps/1_000)
	default:
		return fmt.Sprintf("%.0f/s", pps)
	}
}

func formatBytes(b uint64) string {
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	f := float64(b)
	switch {
	case f >= tb:
		return fmt.Sprintf("%.2f TiB", f/tb)
	case f >= gb:
		return fmt.Sprintf("%.2f GiB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MiB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.1f KiB", f/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatGiB(b uint64) string {
	gb := float64(b) / (1024 * 1024 * 1024)
	if gb >= 1 {
		return fmt.Sprintf("%.1f GiB", gb)
	}
	return fmt.Sprintf("%.0f MiB", float64(b)/(1024*1024))
}

func formatCount(n uint64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func formatCompact(n uint64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func statusForNonZero(v uint64) string {
	if v > 0 {
		return "Warning"
	}
	return "OK"
}

func niceCeiling(peak int) int {
	steps := []int{10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 25000}
	for _, s := range steps {
		if peak <= s {
			return s
		}
	}
	return ((peak + 9999) / 10000) * 10000
}

func clampUint64ToInt(v uint64) int {
	if v > math.MaxInt {
		return math.MaxInt
	}
	return int(v)
}
