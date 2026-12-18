package live

import (
	"context"
	"os"
	"time"

	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/opmode"
)

func (*Provider) OpModeCatalog() opmode.Catalog {
	root, err := os.OpenRoot("/opt/vyatta/share/vyatta-op/templates")
	if err != nil {
		return opmode.Catalog{Message: "Installed CLI definitions unavailable. Dashboard pages remain accessible."}
	}
	defer func() { _ = root.Close() }()
	return opmode.Load(root.FS())
}

// Only index sources readable without invoking a subprocess or initiating a
// probe. Pool utilization is not an individual lease listing.
func (p *Provider) PalettePages(_ context.Context, rangeID string, _ string) []demo.Page {
	snap, ok := p.store.Latest()
	pages := []demo.Page{p.configPage()}
	if ok {
		pages = append(pages, p.interfacesPage(snap, true), p.systemPage(rangeID, snap, true))
	}
	p.cacheMu.Lock()
	r, hasRoutes := p.routingCache, p.hasRoutingCache && time.Since(p.routingCachedAt) < 5*time.Second
	ct, hasCT := p.ctCache, p.hasCTCache && time.Since(p.ctCachedAt) < 5*time.Second
	wg, hasWG := p.wgCache, p.hasWGCache && time.Since(p.wgCachedAt) < 5*time.Second
	j, hasLog := p.journalCache[demo.DefaultLogWindow]
	cfg := p.configCache
	p.cacheMu.Unlock()
	if hasRoutes {
		r.Routes, r.Neighbors = firstRecords(r.Routes), firstRecords(r.Neighbors)
		pages = append(pages, routingView(r, true))
	}
	if hasCT {
		ct.Flows = firstRecords(ct.Flows)
		pages = append(pages, conntrackView(ct, true))
	}
	if hasWG {
		wg.Interfaces, wg.Peers = firstRecords(wg.Interfaces), firstRecords(wg.Peers)
		pages = append(pages, wireguardView(wg, true))
	}
	if hasLog && time.Since(j.at) < 5*time.Second {
		pages = append(pages, journalView(j.snap, true, j.snap, cfg))
	}
	return pages
}

func firstRecords[T any](items []T) []T { return items[:min(len(items), 128)] }
