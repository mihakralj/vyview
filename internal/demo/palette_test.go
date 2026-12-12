package demo

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mihakralj/vyview/internal/opmode"
)

func TestPaletteInputNeverSubmitsCommand(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/search?q=private-paste", nil))
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "private-paste") || strings.Contains(body, `name="q"`) || !strings.Contains(body, "show interfaces") {
		t.Fatal("expected a local-only palette, without echoed input or a submittable query")
	}
}

type paletteCounter struct {
	Fixtures
	reads int
}

func (p *paletteCounter) OpModeCatalog() opmode.Catalog {
	p.reads++
	return p.Fixtures.OpModeCatalog()
}

func TestPaletteReadsMetadataOnceAndUsesSupportedSources(t *testing.T) {
	p := &paletteCounter{}
	catalog := loadCatalog(p)
	meta := ShellMeta{HiddenPaths: map[string]bool{"/firewall": true}}
	shell := shellWithMeta("/search", "Search", "warning", "24h", "", meta)
	search := newSearchView(context.Background(), p, shell, meta, catalog())
	if len(search.Results) != len(destinations)-1 || search.Palette.Views["show firewall"] != "" || search.Palette.Views["show version"] != "" {
		t.Fatal("duplicate, hidden or unbacked destination was indexed")
	}
	if search.Palette.Views["show interfaces"] != "/interfaces" || search.Palette.Views["show dhcp server leases pool LAN"] != "/services?pool=LAN&tab=leases" {
		t.Fatal("expected inventory and exact pool mappings")
	}
	shell.Scenario = "unavailable"
	search = newSearchView(context.Background(), p, shell, meta, catalog())
	if p.reads != 1 || len(search.Palette.Views) != 0 {
		t.Fatal("commands without current evidence must remain documentation, not links")
	}
}

func TestPaletteLogAndFamilyScopes(t *testing.T) {
	page := Page{Path: "/logs", Sections: []Section{{ID: "journal", Records: []Record{
		{Name: "one", Status: "Error"}, {Name: "two", Status: "Info"}, {Name: "three", Status: "Critical"},
	}}}, Series: map[string]*Series{"journal": {}}}
	q := url.Values{"tab": {"journal"}, "priority": {"err"}}
	filtered := filterCLIPage(page, q)
	if len(filtered.Sections[0].Records) != 2 || len(page.Sections[0].Records) != 3 {
		t.Fatal("priority scope should preserve only errors and more urgent entries without mutating snapshot")
	}
	cli := opmode.Catalog{Nodes: map[string]opmode.Node{"monitor log priority err": {Run: true}}}
	view := PageView{Page: filtered, TabID: "journal", Shell: Shell{Live: true, RangeID: "live"}}
	if result := cliEquivalent(view, cli, q); len(result.Commands) != 1 || result.Commands[0] != "monitor log priority err" {
		t.Fatal("expected live installed priority equivalence", result)
	}
	view.Shell.Live = false
	if result := cliEquivalent(view, cli, q); len(result.Commands) != 0 {
		t.Fatal("fixture is not a live log stream")
	}
	page = Page{Path: "/routing", Sections: []Section{{ID: "routes", Records: []Record{{Name: "192.0.2.0/24"}, {Name: "2001:db8::/32"}}}}}
	filtered = filterCLIPage(page, url.Values{"family": {"ipv6"}})
	if rows := filtered.Sections[0].Records; len(rows) != 1 || rows[0].Name != "2001:db8::/32" {
		t.Fatal("incorrect family scope", rows)
	}
}
