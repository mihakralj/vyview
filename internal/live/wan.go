package live

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/wan"
)

// vitalsRefreshWhileMeasuring is how often, in seconds, an open WAN page
// re-fetches vitals while a speed test runs. Network checks stay cached by TTL.
const vitalsRefreshWhileMeasuring = 15

// WANVitals collects the /internet key vitals for the async fragment. Page
// renders only show the placeholder, so SSE re-renders never touch the network.
func (p *Provider) WANVitals(ctx context.Context, _ string) (demo.WANVitals, error) {
	snap, _ := p.store.Latest()
	var v wan.Vitals
	if p.WAN != nil {
		v = p.WAN.Vitals(ctx)
	}
	wan4, wan6 := wanAddrKPIs(snap.Interfaces)
	out := demo.WANVitals{Metrics: []demo.KPI{
		wan4,
		wan6,
		publicIPKPI("Public IPv4", 4, v.PublicV4, wan4.Value, p.WAN != nil),
		publicIPKPI("Public IPv6", 6, v.PublicV6, wan6.Value, p.WAN != nil),
		dnsKPI(v.DNS, p.WAN != nil),
		clockKPI(v.NTP, p.WAN != nil),
	}}
	down, up := speedKPIs(v.Speed, p.storedSpeed())
	out.Metrics = append(out.Metrics, down, up)
	out.Tables = []demo.VitalsTable{dnsTable(v.DNS, p.WAN != nil), ntpTable(v.NTP, p.WAN != nil)}
	if v.Speed.Running != "" {
		out.Refresh = vitalsRefreshWhileMeasuring
	}
	if p.WAN == nil {
		out.Updated = "Interface data only; network checks are off"
	} else {
		out.Updated = "Checked " + v.At.Format("15:04:05") + " UTC · refreshed at most once a minute"
	}
	return out, nil
}

func wanAddrKPIs(snap collect.InterfaceSnapshot) (v4, v6 demo.KPI) {
	v4 = demo.KPI{Name: "WAN IPv4", Value: "—", Detail: "No IPv4 default route", Status: "warning"}
	if dr := snap.DefaultRoute; dr != nil && dr.Family != 6 {
		v4.Detail = routeDetail(dr)
		if iface := findIface(snap, dr.IfName); iface != nil {
			if a := firstAddrOfScope(iface.Addresses, "IPv4"); a != nil {
				v4.Value, v4.Status = addrOnly(a.CIDR), "ok"
				if a.Meta != "" {
					v4.Detail += " · " + a.Meta
				}
				if ip, err := netip.ParseAddr(v4.Value); err == nil {
					switch {
					case wan.IsSharedAddr(ip):
						v4.Detail += " · CGNAT address"
					case ip.IsPrivate():
						v4.Detail += " · behind upstream NAT"
					}
				}
			} else {
				v4.Detail = "No IPv4 address on " + dr.IfName
			}
		}
	}
	v6 = demo.KPI{Name: "WAN IPv6", Value: "—", Detail: "No IPv6 default route", Status: "info"}
	if dr := snap.DefaultRoute6; dr != nil {
		v6.Detail, v6.Status = routeDetail(dr), "ok"
		var gua *collect.Address
		if iface := findIface(snap, dr.IfName); iface != nil {
			for i := range iface.Addresses {
				if a := &iface.Addresses[i]; a.Scope == "IPv6 GUA" && !a.Tentative {
					gua = a
					break
				}
			}
		}
		if gua != nil {
			v6.Value = addrOnly(gua.CIDR)
			if gua.Meta != "" {
				v6.Detail += " · " + gua.Meta
			}
		} else {
			v6.Detail, v6.Status = "No global IPv6 address on "+dr.IfName, "warning"
		}
	}
	return v4, v6
}

func findIface(snap collect.InterfaceSnapshot, name string) *collect.Interface {
	for i := range snap.Interfaces {
		if snap.Interfaces[i].Name == name {
			return &snap.Interfaces[i]
		}
	}
	return nil
}

func routeDetail(dr *collect.DefaultRoute) string {
	if dr.Gateway == "" {
		return dr.IfName
	}
	return dr.IfName + " · via " + dr.Gateway
}

func addrOnly(cidr string) string {
	if i := strings.IndexByte(cidr, '/'); i >= 0 {
		return cidr[:i]
	}
	return cidr
}

func publicIPKPI(name string, family int, ip wan.PublicIP, wanAddr string, enabled bool) demo.KPI {
	k := demo.KPI{Name: name, Value: "—", Detail: "Not checked", Status: "unknown"}
	if !enabled {
		return k
	}
	if ip.Addr == "" {
		k.Detail, k.Status = ip.Err, "warning"
		if family == 6 {
			k.Status = "info"
		}
		if k.Detail == "" {
			k.Detail = "No answer"
		}
		return k
	}
	k.Value, k.Status = ip.Addr, "ok"
	switch {
	case ip.Addr == wanAddr:
		k.Detail = ip.Source + " · matches WAN"
		if family == 4 {
			k.Detail += " (no NAT)"
		}
	case family == 4:
		k.Detail = ip.Source + " · upstream NAT"
	default:
		k.Detail = ip.Source + " · differs from WAN address"
	}
	return k
}

func formatLatency(ms float64) string {
	if ms >= 999.5 {
		return fmt.Sprintf("%.2f s", ms/1000)
	}
	return fmt.Sprintf("%.3g ms", ms)
}

// upstreamRank orders resolvers by how directly they reflect upstream DNS.
var upstreamRank = map[string]int{"Forwarder": 0, "System resolver": 1, "Router recursor": 2, "Zone forwarder": 3}

func dnsKPI(d wan.DNSSetup, enabled bool) demo.KPI {
	k := demo.KPI{Name: "DNS", Value: "—", Detail: "Not checked", Status: "unknown"}
	if !enabled {
		return k
	}
	if len(d.Resolvers) == 0 {
		k.Detail, k.Status = "No resolvers configured", "warning"
		return k
	}
	var best *wan.Resolver
	answered, total := 0, 0
	protocols := []string{}
	for i := range d.Resolvers {
		r := &d.Resolvers[i]
		if r.Role == "Zone forwarder" {
			continue
		}
		total++
		if !contains(protocols, r.Protocol) {
			protocols = append(protocols, r.Protocol)
		}
		if !r.Answered {
			continue
		}
		answered++
		if best == nil || upstreamRank[r.Role] < upstreamRank[best.Role] ||
			(upstreamRank[r.Role] == upstreamRank[best.Role] && r.LatencyMs < best.LatencyMs) {
			best = r
		}
	}
	k.Detail = strings.Join(append([]string{d.Mode}, protocols...), " · ")
	if total > 0 {
		k.Detail += fmt.Sprintf(" · %d of %d answered", answered, total)
	}
	switch {
	case best == nil:
		k.Status = "critical"
	case answered < total:
		k.Value, k.Status = formatLatency(best.LatencyMs), "warning"
	default:
		k.Value, k.Status = formatLatency(best.LatencyMs), "ok"
	}
	return k
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func dnsTable(d wan.DNSSetup, enabled bool) demo.VitalsTable {
	t := demo.VitalsTable{ID: "dns", Title: "DNS resolvers", Caption: d.Mode,
		Columns: []string{"Role", "Server", "Zone", "Protocol", "Latency", "State"}, Empty: "No resolvers configured."}
	if !enabled {
		t.Empty = "Not checked."
		return t
	}
	for _, r := range d.Resolvers {
		zone := r.Zone
		if zone == "" {
			zone = "—"
		}
		row := demo.VitalsRow{Cells: []string{r.Role, r.Server, zone, r.Protocol, "—"}}
		if r.Answered {
			row.Cells[4] = formatLatency(r.LatencyMs)
			if r.Probe == "TCP connect" {
				row.Cells[4] += " (TCP connect)"
			}
			row.State, row.Status = "Answered", "ok"
		} else {
			row.State, row.Status = r.Err, "warning"
			if row.State == "" {
				row.State = "No answer"
			}
		}
		t.Rows = append(t.Rows, row)
	}
	return t
}

func clockKPI(n wan.NTPStatus, enabled bool) demo.KPI {
	k := demo.KPI{Name: "Clock offset", Value: "—", Detail: "Not checked", Status: "unknown"}
	if !enabled {
		return k
	}
	tr := n.Tracking
	if tr == nil {
		k.Detail, k.Status = n.Err, "warning"
		return k
	}
	k.Value = wan.DescribeClockOffset(tr.OffsetMs)
	parts := []string{fmt.Sprintf("Stratum %d", tr.Stratum)}
	if tr.Reference != "" {
		parts = append(parts, tr.Reference)
	}
	parts = append(parts, wan.DescribeFrequency(tr.FreqPPM))
	k.Detail = strings.Join(parts, " · ")
	off := math.Abs(tr.OffsetMs)
	switch {
	case strings.EqualFold(tr.Leap, "Not synchronised"):
		k.Detail, k.Status = "Not synchronised · "+k.Detail, "critical"
	case off < 100:
		k.Status = "ok"
	case off < 1000:
		k.Status = "warning"
	default:
		k.Status = "critical"
	}
	return k
}

var sourceStatus = map[string]string{"Selected": "ok", "Combined": "ok", "Not combined": "info"}

func ntpTable(n wan.NTPStatus, enabled bool) demo.VitalsTable {
	t := demo.VitalsTable{ID: "ntp", Title: "Time sources", Caption: "chrony",
		Columns: []string{"Source", "Mode", "Stratum", "Poll", "Reach", "Last sample", "Offset", "Error"}, Empty: "chrony reports no sources."}
	if !enabled {
		t.Empty = "Not checked."
		return t
	}
	if n.Tracking == nil && n.Err != "" {
		t.Empty = n.Err + "."
	}
	if n.Tracking != nil && n.Tracking.Reference != "" {
		t.Caption = "chrony · reference " + n.Tracking.Reference
	}
	for _, s := range n.Sources {
		last, offset, errMs := "never", "—", "—"
		if s.LastRxSec >= 0 {
			last = fmt.Sprintf("%d s ago", s.LastRxSec)
			offset = fmt.Sprintf("%+.3f ms", s.OffsetMs)
			errMs = "±" + wan.FormatDuration(s.ErrorMs)
		}
		status := sourceStatus[s.State]
		if status == "" {
			status = "warning"
		}
		t.Rows = append(t.Rows, demo.VitalsRow{
			Cells: []string{s.Address, s.Mode, fmt.Sprint(s.Stratum), fmt.Sprintf("%d s", s.PollSec),
				fmt.Sprintf("%d/8", wan.ReachCount(s.Reach)), last, offset, errMs},
			State: s.State, Status: status,
		})
	}
	if len(t.Rows) > 0 {
		t.Columns = append(t.Columns, "State")
	}
	return t
}

// speedKPIs are the Vitals Download and Upload cards: the latest run's medians,
// or the newest run kept in the ring until this process has measured one.
func speedKPIs(s wan.SpeedStatus, stored *ring.SpeedPoint) (down, up demo.KPI) {
	down = demo.KPI{Name: "Download", Value: "—", Status: "info"}
	up = demo.KPI{Name: "Upload", Value: "—", Status: "info"}
	now := time.Now()
	switch {
	case !s.Enabled:
		down.Detail, up.Detail = "Speed tests are turned off", "Speed tests are turned off"
		down.Status, up.Status = "unknown", "unknown"
	case s.HasRun:
		d, u, _ := s.Latest.Medians()
		at := runAt(s.Latest.Done, now)
		down = speedKPI("Download", d, countUsable(s.Latest, true), at)
		up = speedKPI("Upload", u, countUsable(s.Latest, false), at)
	case stored != nil:
		at := runAt(stored.At, now)
		down = speedKPI("Download", stored.DownBps, countStored(stored, true), at)
		up = speedKPI("Upload", stored.UpBps, countStored(stored, false), at)
	case s.Running != "":
		down.Detail = "First run in progress · " + s.Running
		up.Detail = down.Detail
	case s.Offline != "":
		down.Detail, up.Detail = "Waiting for an internet connection", "Waiting for an internet connection"
	default:
		down.Detail = "First run at " + s.Next.UTC().Format("15:04") + " UTC"
		up.Detail = down.Detail
	}
	return down, up
}

// runAt names a run's time, with the date when it was not today (UTC).
// countdown is the time left until a scheduled test, as app.js ticks it.
func countdown(d time.Duration) string {
	if d <= 0 {
		return "due now"
	}
	sec := int(d / time.Second)
	if h := sec / 3600; h > 0 {
		return fmt.Sprintf("in %d:%02d:%02d", h, sec/60%60, sec%60)
	}
	return fmt.Sprintf("in %d:%02d", sec/60, sec%60)
}

func runAt(t, now time.Time) string {
	t, now = t.UTC(), now.UTC()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04") + " UTC"
	}
	return t.Format("2 Jan 15:04") + " UTC"
}

func countStored(p *ring.SpeedPoint, download bool) int {
	n := 0
	for _, ps := range p.Providers {
		if (download && ps.DownBps > 0) || (!download && ps.UpBps > 0) {
			n++
		}
	}
	return n
}

func speedKPI(name string, bps float64, n int, at string) demo.KPI {
	if !(bps > 0) {
		return demo.KPI{Name: name, Value: "—", Detail: "No provider measured it · " + at, Status: "warning"}
	}
	noun := "providers"
	if n == 1 {
		noun = "provider"
	}
	return demo.KPI{Name: name, Value: formatRate(bps), Detail: fmt.Sprintf("Median of %d %s · %s", n, noun, at), Status: "ok"}
}

func countUsable(run wan.SpeedRun, download bool) int {
	n := 0
	for _, r := range run.Results {
		if r.Usable() && ((download && r.DownBps > 0) || (!download && r.UpBps > 0)) {
			n++
		}
	}
	return n
}

// speedNote is the Bandwidth tab's status line: why there are no results yet,
// or when the latest run, measured or stored, finished and what happens next.
func speedNote(s wan.SpeedStatus, stored *ring.SpeedPoint) string {
	var at time.Time
	switch {
	case !s.Enabled:
		return "Speed tests are turned off. Each full multi-provider sweep moves several GB over WAN, so scheduled tests stay off by default."
	case s.HasRun:
		at = s.Latest.Done
	case stored != nil:
		at = stored.At
	case s.Running != "":
		return "First run in progress: measuring " + s.Running + "."
	case s.Offline != "":
		return "No run yet: waiting for an internet connection (" + s.Offline + "). Next check " + s.Next.UTC().Format("15:04") + " UTC."
	default:
		return "No run yet. " + strings.TrimPrefix(speedNext(s), " · ")
	}
	note := "Run at " + runAt(at, time.Now())
	switch {
	case s.Running != "":
		note += speedNext(s) + " · measuring " + s.Running + " now"
	case s.Offline != "":
		note += " · waiting for an internet connection (" + s.Offline + ") · next check " + s.Next.UTC().Format("15:04") + " UTC"
	default:
		note += speedNext(s)
	}
	return note
}

// bandwidthPoints is how many runs each provider's history chart shows at most.
const bandwidthPoints = 96

// bandwidthSection lists every configured provider with its newest usable
// result and charted history; download is drawn above the centerline, upload
// below. A provider finished in the run in progress shows that result, and it
// joins the chart, before the run ends. Until this process measures a provider,
// or when its latest run failed, the row shows the last result kept in the ring.
func bandwidthSection(s wan.SpeedStatus, history map[string][]ring.SpeedSample) demo.Section {
	sec := bandwidthHeader
	now := time.Now()
	for _, name := range s.Providers {
		rec := demo.Record{ID: name, Name: name, Status: "Pending", Detail: "No result yet",
			Values: []string{"—", "—", "—", "—"}}
		if s.Running == name {
			rec.Status, rec.Detail = "Measuring", "Measuring now"
		}
		hist := history[name]
		r, measured := s.Recent[name]
		if measured {
			rec.Status, rec.Detail = speedOutcome(r)
		}
		last := s.Last[name]
		if n := len(hist); n > 0 && hist[n-1].At.After(last) {
			last = hist[n-1].At
		}
		if !last.IsZero() {
			rec.LastTest, rec.LastISO = runAt(last, now), last.UTC().Format(time.RFC3339)
		}
		if next, ok := s.Upcoming[name]; ok {
			rec.NextIn, rec.NextISO = countdown(next.Sub(now)), next.UTC().Format(time.RFC3339)
		}
		switch {
		case measured && r.Usable():
			rec.Values = []string{rateOrDash(r.DownBps), rateOrDash(r.UpBps), msOrDash(r.LatencyMs), msOrDash(r.JitterMs)}
		case len(hist) > 0:
			last := hist[len(hist)-1]
			rec.Values = []string{rateOrDash(last.DownBps), rateOrDash(last.UpBps), msOrDash(last.LatencyMs), msOrDash(last.JitterMs)}
			if measured {
				rec.Detail = strings.TrimPrefix(rec.Detail+" · last result "+runAt(last.At, now), " · ")
			} else {
				rec.Detail = "Last result " + runAt(last.At, now)
			}
		}
		rec.RunState, rec.RunNote = runNowState(s, name)
		if s.RunNow != nil {
			rec.Switch = "on"
			if s.Disabled[name] {
				rec.Switch, rec.Status = "off", "Off"
				rec.Detail = strings.TrimSuffix("Switched off · not scheduled · "+rec.Detail, " · ")
			}
		}
		var peakDown, peakUp float64
		for _, h := range hist {
			down, up := finiteRate(h.DownBps), finiteRate(h.UpBps)
			rec.Spark = append(rec.Spark, int(down))
			rec.SparkTX = append(rec.SparkTX, int(up))
			peakDown, peakUp = max(peakDown, down), max(peakUp, up)
		}
		if len(rec.Spark) > 0 {
			rec.RXLabel, rec.TXLabel = "max "+rateOrDash(peakDown), "max "+rateOrDash(peakUp)
		}
		sec.Records = append(sec.Records, rec)
	}
	return sec
}

// runNowState is the Run now button's state for provider name: "" without an
// on-demand scheduler, "ready", "measuring", "busy" while another test runs,
// or "blocked" with a short reason.
func runNowState(s wan.SpeedStatus, name string) (state, note string) {
	if s.RunNow == nil {
		return "", ""
	}
	err := s.RunNow[name]
	var wait *wan.WaitError
	switch {
	case s.Running == name:
		return "measuring", ""
	case err == nil:
		return "ready", ""
	case errors.Is(err, wan.ErrProviderDisabled):
		return "blocked", "Switched off"
	case errors.Is(err, wan.ErrSpeedTestBusy):
		return "busy", ""
	case errors.Is(err, wan.ErrSpeedTestOffline):
		return "blocked", "Waiting for internet"
	case errors.As(err, &wait):
		return "blocked", "Available " + wait.Until.UTC().Format("15:04") + " UTC"
	default:
		return "blocked", "Unavailable"
	}
}

// RunSpeedTest starts provider's bandwidth test now, outside the rotation.
func (p *Provider) RunSpeedTest(provider string) error {
	var tester *wan.SpeedTester
	if p.WAN != nil {
		tester = p.WAN.Speed
	}
	err := tester.RunNow(provider)
	var wait *wan.WaitError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, wan.ErrUnknownProvider):
		return &demo.ActionError{Status: http.StatusNotFound, Message: "That provider is not configured."}
	case errors.Is(err, wan.ErrProviderDisabled):
		return &demo.ActionError{Status: http.StatusConflict, Message: "That provider is switched off. Switch it on to run it."}
	case errors.Is(err, wan.ErrSpeedTestsOff):
		return &demo.ActionError{Status: http.StatusServiceUnavailable, Message: "Speed tests are turned off."}
	case errors.Is(err, wan.ErrSpeedTestBusy):
		return &demo.ActionError{Status: http.StatusConflict, Message: "Another speed test is running. Try again when it ends."}
	case errors.Is(err, wan.ErrSpeedTestOffline):
		return &demo.ActionError{Status: http.StatusConflict, Message: "Waiting for an internet connection."}
	case errors.As(err, &wait):
		return &demo.ActionError{Status: http.StatusTooManyRequests, Message: "Not yet: " + wait.Error() + "."}
	}
	return err
}

// speedOutcome names a provider's latest result and the detail line under it.
func speedOutcome(r wan.SpeedResult) (status, detail string) {
	var parts []string
	switch {
	case r.Status == "complete" && r.Usable():
		status = "Complete"
	case r.Usable():
		status = "Partial"
		if r.StopReason != "" {
			parts = append(parts, "stopped: "+r.StopReason)
		}
	default:
		status = "Failed"
		if r.Detail != "" {
			parts = append(parts, r.Detail)
		}
	}
	if b := r.DownBytes + r.UpBytes; b > 0 {
		parts = append(parts, formatBytes(uint64(b))+" transferred")
	}
	return status, strings.Join(parts, " · ")
}

func finiteRate(bps float64) float64 {
	if math.IsNaN(bps) || math.IsInf(bps, 0) || bps < 0 {
		return 0
	}
	return math.Round(bps)
}

func msOrDash(ms float64) string {
	if !(ms > 0) {
		return "—"
	}
	return wan.FormatDuration(ms)
}

func speedNext(s wan.SpeedStatus) string {
	if s.Next.IsZero() {
		return ""
	}
	return " · next " + s.Next.UTC().Format("15:04") + " UTC"
}

func rateOrDash(bps float64) string {
	if !(bps > 0) {
		return "—"
	}
	return formatRate(bps)
}

// bandwidthTab reads tester state and RAM history only; it never touches the
// network or the ring file, so SSE re-renders stay cheap.
func (p *Provider) bandwidthTab() (demo.Section, string) {
	st := p.speedStatus()
	return bandwidthSection(st, p.store.ProviderSpeedHistory(st.Providers, bandwidthPoints)), speedNote(st, p.storedSpeed()) + switchNote(st)
}

// switchNote warns that provider switches are not saved, as with -data-path none.
func switchNote(s wan.SpeedStatus) string {
	if s.RunNow == nil || s.SwitchesSaved {
		return ""
	}
	return " · provider switches last until vyview restarts"
}

// SetSpeedTestProvider switches provider in or out of the scheduled tests.
func (p *Provider) SetSpeedTestProvider(provider string, on bool) error {
	var tester *wan.SpeedTester
	if p.WAN != nil {
		tester = p.WAN.Speed
	}
	err := tester.SetEnabled(provider, on)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, wan.ErrUnknownProvider):
		return &demo.ActionError{Status: http.StatusNotFound, Message: "That provider is not configured."}
	case errors.Is(err, wan.ErrSpeedTestsOff):
		return &demo.ActionError{Status: http.StatusServiceUnavailable, Message: "Speed tests are turned off."}
	}
	return &demo.ActionError{Status: http.StatusInternalServerError, Message: "Unable to save the provider switch."}
}

func (p *Provider) speedStatus() wan.SpeedStatus {
	if p.WAN == nil {
		return wan.SpeedStatus{}
	}
	return p.WAN.Speed.Status()
}

// storedSpeed is the newest run in RAM, measured or restored from the ring.
func (p *Provider) storedSpeed() *ring.SpeedPoint {
	if pt, ok := p.store.LatestSpeed(); ok {
		return &pt
	}
	return nil
}

// vitalsFromMemory are the Vitals cards that need no network check; they render
// with the page while the fragment collects the rest.
func (p *Provider) vitalsFromMemory(snap collect.InterfaceSnapshot, hasSnap bool) []demo.KPI {
	down, up := speedKPIs(p.speedStatus(), p.storedSpeed())
	if !hasSnap {
		return []demo.KPI{down, up}
	}
	wan4, wan6 := wanAddrKPIs(snap)
	return []demo.KPI{wan4, wan6, down, up}
}
