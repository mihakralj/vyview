package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/diag"
	"github.com/mihakralj/vyview/internal/logs"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/services"
	"github.com/mihakralj/vyview/internal/system"
)

func TestOverviewVerdictUsesCorroboratedFreshSymptoms(t *testing.T) {
	now := time.Now()
	reads := diag.Snapshot{HasRun: true, Timestamp: now,
		Gateway:  diag.ProbeResult{Target: "192.0.2.1", Reachable: true, HasData: true},
		Upstream: diag.ProbeResult{Target: "198.51.100.1", Reachable: true, HasData: true},
		DNS:      diag.ProbeResult{Target: "192.0.2.53", Reachable: true, HasData: true},
	}
	for _, tc := range []struct {
		name, want string
		change     func(*diag.Snapshot)
	}{
		{"completed", "Healthy", func(d *diag.Snapshot) {}},
		{"not run", "Unknown", func(d *diag.Snapshot) { d.HasRun = false }},
		{"stale", "Unknown", func(d *diag.Snapshot) { d.Timestamp = now.Add(-time.Minute) }},
		{"previous route", "Unknown", func(d *diag.Snapshot) { d.Gateway.Target = "192.0.2.2" }},
		{"one failed target", "Unknown", func(d *diag.Snapshot) { d.Upstream.Reachable = false }},
		{"same target", "Unknown", func(d *diag.Snapshot) {
			d.Upstream.Target = d.Gateway.Target
			d.Upstream.Reachable = false
			d.Gateway.Reachable = false
		}},
		{"two affected targets", "Degraded", func(d *diag.Snapshot) { d.Upstream.AvgMS = 220; d.Gateway.LossPct = 10 }},
		{"two failed targets", "Down", func(d *diag.Snapshot) { d.Upstream.Reachable = false; d.Gateway.Reachable = false }},
		{"no ping measurement", "Unknown", func(d *diag.Snapshot) {
			d.Upstream = diag.ProbeResult{Target: d.Upstream.Target, HasData: true, Method: "ICMP", Detail: "ping: permission denied", LossPct: 100}
			d.Gateway.Reachable = false
		}},
		{"DNS failure", "Degraded", func(d *diag.Snapshot) { d.DNS.Reachable = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := reads
			tc.change(&d)
			o := demo.Overview{WANState: "Up", WANGateway: reads.Gateway.Target}
			overviewVerdict(&o, ring.Snapshot{}, d, now)
			if o.Verdict.State != tc.want {
				t.Fatalf("got %+v, want %s", o.Verdict, tc.want)
			}
			if tc.want == "Down" || tc.want == "Degraded" {
				if len(o.Verdict.Reasons) == 0 || o.Verdict.Reasons[0].Observed != demo.EvidenceTime(now) {
					t.Fatalf("no dated evidence: %+v", o.Verdict)
				}
			}
		})
	}
	o := demo.Overview{}
	snap := ring.Snapshot{Timestamp: now, System: system.Snapshot{Conntrack: &system.ConntrackCount{Count: 90, Max: 100}}}
	overviewVerdict(&o, snap, diag.Snapshot{}, now)
	if o.Verdict.State != "Unknown" {
		t.Fatalf("90%% is not above threshold: %+v", o.Verdict)
	}
	snap.System.Conntrack.Count++
	overviewVerdict(&o, snap, diag.Snapshot{}, now)
	if o.Verdict.State != "Degraded" || !strings.Contains(o.Verdict.Reasons[0].Text, "91 / 100") {
		t.Fatalf("missing capacity risk: %+v", o.Verdict)
	}
}

func TestOverviewDoesNotPromoteLANOrStaleSamples(t *testing.T) {
	store := ring.NewStore(10)
	p := NewProvider(store)
	p.JournalFn = nil
	p.ConfigRoot = nil
	net := collect.InterfaceSnapshot{Interfaces: []collect.Interface{{Name: "eth4", Kind: "Ethernet", State: "Up", LinkUp: true, Addresses: []collect.Address{{CIDR: "192.0.2.10/24"}}}}}
	for _, age := range []time.Duration{time.Minute, 0} {
		store.Record(time.Now().Add(-age), system.Snapshot{}, net)
		o, err := p.Overview(context.Background(), "live", "")
		if err != nil || o.WANName != "" || o.Verdict.State != "Unknown" || (age == 0) != (len(o.Links) > 0) {
			t.Fatalf("age %v: %+v (%v)", age, o, err)
		}
	}
}

func TestOverviewConfiguredDHCPRisk(t *testing.T) {
	text := `service {
	 dhcp-server {
	  shared-network-name LAN {
	   subnet 192.0.2.0/24 {
	    range 0 {
	     start 192.0.2.1
	     stop 192.0.2.10
	    }
	   }
	  }
	 }
	}`
	fsys := fstest.MapFS{"config/config.boot": {Data: []byte(text)}}
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{}, collect.InterfaceSnapshot{})
	p := NewProvider(store)
	p.JournalFn = func(context.Context, int, string) (logs.Snapshot, error) {
		return logs.Snapshot{}, errors.New("unavailable")
	}
	p.ServicesFn = func(context.Context) services.Snapshot { return services.Snapshot{} }
	p.ConfigRoot = fsys
	o, _ := p.Overview(context.Background(), "live", "")
	if o.Verdict.State != "Unknown" || strings.Contains(o.RootDetails["service"], "0%") {
		t.Fatalf("missing leases were measured: %+v", o)
	}
	var leases strings.Builder
	leases.WriteString("address,hwaddr,expire,state\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&leases, "192.0.2.%d,00:00:00:00:00:01,4102444800,0\n", i)
	}
	fsys["run/kea/dhcp4-leases.csv"] = &fstest.MapFile{Data: []byte(leases.String())}
	p.poolCachedAt = time.Time{}
	o, _ = p.Overview(context.Background(), "live", "")
	if o.Verdict.State != "Degraded" || !strings.Contains(o.RootDetails["service"], "10 / 10") {
		t.Fatalf("expected measured pool risk, got %+v", o)
	}
}
func TestOverviewMergedEventOrder(t *testing.T) {
	store := ring.NewStore(10)
	store.Record(time.Now(), system.Snapshot{}, collect.InterfaceSnapshot{})
	p := NewProvider(store)
	p.ConfigRoot = fstest.MapFS{
		"config/config.boot":     {Data: []byte("system {\n host-name edge\n}\n")},
		"config/archive/commits": {Data: []byte("|1795752057|vyos|cli|change|\n")},
	}
	p.JournalFn = func(context.Context, int, string) (logs.Snapshot, error) {
		var entries []logs.Entry
		for _, sec := range []int64{1795752060, 1795752055, 1795752062, 1795752058, 1795752050} {
			entries = append(entries, logs.Entry{Timestamp: time.Unix(sec, 0), Unit: "kernel", Priority: 4, Severity: "Warning", Status: "warning", Message: "link changed"})
		}
		return logs.Snapshot{Entries: entries}, nil
	}
	o, err := p.Overview(context.Background(), "live", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Events) != 5 || o.Events[3].Kind != "Commit r0" || !strings.Contains(o.Events[0].Time(), "2026-") {
		t.Fatalf("expected newest five dated events across sources, got %+v", o.Events)
	}
	for i := 1; i < len(o.Events); i++ {
		if o.Events[i].Time() > o.Events[i-1].Time() {
			t.Errorf("out of order: %+v", o.Events)
		}
	}
}
