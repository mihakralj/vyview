package demo

import (
	"context"
	"errors"
	"net/url"
	"testing"
)

func TestFirewallZonePoliciesFilterActualRecords(t *testing.T) {
	page, err := (Fixtures{}).Page(context.Background(), "/firewall", "24h", "warning")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.ZoneNames) != 6 || len(page.ZonePolicies) != 50 {
		t.Fatalf("unexpected matrix dimensions: %d zones, %d policies", len(page.ZoneNames), len(page.ZonePolicies))
	}
	for _, policy := range page.ZonePolicies {
		id := policy.From + "--" + policy.To + "--" + policy.Family
		view, err := pageView(page, shell("/firewall", page.Title, "warning", "24h", ""), url.Values{"tab": {"rules"}, "zone": {id}})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(view.ZoneRows) != 0 || len(view.Records) != len(policy.RuleIDs) {
			t.Fatalf("%s: got %d matrix rows and %d matching records for %d IDs", id, len(view.ZoneRows), len(view.Records), len(policy.RuleIDs))
		}
	}
	// Combined zone filter without family suffix still matches both IPv4 and IPv6 policies.
	combined, err := pageView(page, shell("/firewall", page.Title, "warning", "24h", ""), url.Values{"tab": {"rules"}, "zone": {"IoT--LAN"}})
	if err != nil || len(combined.Records) != 5 {
		t.Fatalf("combined IoT--LAN filter: got %d records, err %v", len(combined.Records), err)
	}
	zones, err := pageView(page, shell("/firewall", page.Title, "warning", "24h", ""), url.Values{})
	if err != nil || zones.TabID != "zones" || len(zones.ZoneRows) != 5 {
		t.Fatalf("matrix belongs to the default Zones view: tab %q, %d rows, %v", zones.TabID, len(zones.ZoneRows), err)
	}
	for _, row := range zones.ZoneRows {
		for _, cell := range row.Cells {
			if len(cell.Segments) == 0 {
				continue
			}
			if len(cell.Segments) != 2 || cell.Segments[0].Family != "ipv4" || cell.Segments[1].Family != "ipv6" {
				t.Fatalf("cell %q segments = %+v, want [ipv4, ipv6]", cell.Label, cell.Segments)
			}
		}
	}
	rules, err := pageView(page, shell("/firewall", page.Title, "warning", "24h", ""), url.Values{"tab": {"rules"}})
	if err != nil || len(rules.RecordGroups) != 2 || rules.RecordGroups[0].Name != "IPv4 WAN-IN" || len(rules.RecordGroups[0].Records) != 2 || len(rules.ZoneRows) != 0 {
		t.Fatalf("rules are not grouped by chain: %+v, %v", rules.RecordGroups, err)
	}
	if _, err := pageView(page, shell("/firewall", page.Title, "warning", "24h", ""), url.Values{"tab": {"rules"}, "zone": {"invalid"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown zone should fail: %v", err)
	}
	missing, err := (Fixtures{}).Page(context.Background(), "/firewall", "24h", "unavailable")
	if err != nil || len(missing.ZonePolicies) != 0 {
		t.Fatalf("unavailable source contains zone policies: %v", err)
	}
}
