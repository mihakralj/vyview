package demo

import (
	"context"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/mihakralj/vyview/internal/opmode"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// OpModeProvider supplies immutable documentation, never a command runner.
type OpModeProvider interface {
	OpModeCatalog() opmode.Catalog
}

func loadCatalog(provider Provider) func() opmode.Catalog {
	return sync.OnceValue(func() opmode.Catalog {
		if p, ok := provider.(OpModeProvider); ok {
			return p.OpModeCatalog()
		}
		return opmode.Catalog{Message: "CLI definitions unavailable from this provider."}
	})
}

// PalettePages supplies evidence that can be indexed without starting collectors.
type palettePageProvider interface {
	PalettePages(context.Context, string, string) []Page
}

type paletteData struct {
	CLI      opmode.Catalog    `json:"cli"`
	Views    map[string]string `json:"views"`
	Branches map[string]string `json:"branches"` // Configured path -> actual parent.
	Evidence []SearchHit       `json:"evidence"`
}

type SearchHit struct{ Title, Context, Href string }
type SearchView struct {
	Shell
	Results []SearchHit
	Palette paletteData
}

var argument = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

func (s Shell) paletteLink(path string, pairs ...string) string {
	return viewURLMode(s.Live, path, s.Scenario, s.RangeID, append(pairs, "scoutTheme", s.Theme)...)
}

func newSearchView(ctx context.Context, p Provider, shell Shell, meta ShellMeta, cli opmode.Catalog) SearchView {
	s := SearchView{Shell: shell, Palette: paletteData{CLI: cli, Views: map[string]string{}, Branches: map[string]string{}}}
	var visit func(*vyosconfig.Node, string)
	visit = func(n *vyosconfig.Node, parent string) {
		for _, child := range branchChildren(n) {
			key := strings.TrimSpace(parent + " " + child.Name)
			if len(s.Palette.Branches) >= 4096 {
				return
			}
			if len(key) > 512 {
				continue
			}
			s.Palette.Branches[key] = parent
			visit(child, key)
		}
	}
	visit(configFor(meta, shell.Scenario), "")
	available := map[string]bool{"/": true, "/settings": true, "/ai-diagnostics": true}
	for path, hidden := range meta.HiddenPaths {
		available[path] = !hidden
	}
	if pp, ok := p.(palettePageProvider); ok {
		for _, page := range pp.PalettePages(ctx, shell.RangeID, shell.Scenario) {
			if meta.HiddenPaths[page.Path] {
				continue
			}
			for _, section := range page.Sections {
				if len(section.Records) > 0 {
					available[page.Path] = true
				}
				for _, c := range viewCommands(page, section, cli) {
					if strings.HasPrefix(c.text, "monitor ") && (!shell.Live || shell.RangeID != "live") {
						continue
					}
					s.Palette.Views[c.text] = shell.paletteLink(c.path, c.query...)
				}
				for i, r := range section.Records {
					if i >= 128 || len(s.Palette.Evidence) >= 2048 {
						break
					}
					// Never bulk-index command blocks, journal messages or config values.
					if page.Path == "/config" && (section.ID == "set" || section.ID == "tree") {
						break
					}
					detail := page.Title + " / " + section.Title + " · " + r.Status
					href := shell.paletteLink(page.Path, "tab", section.ID, "sel", r.ID) + "#details"
					if page.Path == "/interfaces" && argument.MatchString(r.Name) {
						href = shell.paletteLink("/interfaces/" + r.Name)
						for _, a := range r.Addresses {
							detail += " · " + a.CIDR
						}
					}
					s.Palette.Evidence = append(s.Palette.Evidence, SearchHit{r.Name, detail, href})
				}
			}
		}
	}
	for _, d := range destinations {
		if !meta.HiddenPaths[d.Path] && (available[d.Path] || !meta.Live) {
			s.Results = append(s.Results, SearchHit{d.Title, "", shell.paletteLink(d.Path)})
		}
	}
	return s
}

type viewCommand struct {
	text, path string
	query      []string
}

// A mapping exists only at the intersection of installed documentation, a
// known read-only route, and actual section evidence. Never use a typed URL.
func viewCommands(page Page, section Section, cli opmode.Catalog) []viewCommand {
	configContent := section.ID == "tree" && len(page.ConfigTree) > 0 || section.ID == "set" && page.SetBlock != ""
	if len(section.Records) == 0 && !configContent && page.Series[section.ID] == nil {
		return nil
	}
	var out []viewCommand
	add := func(pattern, text, target string, query ...string) {
		if _, ok := cli.Nodes[pattern]; ok {
			out = append(out, viewCommand{text, target, query})
		}
	}
	direct := func(text string) { add(text, text, page.Path, "tab", section.ID) }
	switch page.Path + "/" + section.ID {
	case "/interfaces/links":
		add("show interfaces", "show interfaces", page.Path)
		for _, r := range section.Records {
			kind := strings.ToLower(r.Category)
			if slices.Contains([]string{"ethernet", "wireguard", "bridge", "loopback", "pppoe", "bonding"}, kind) && argument.MatchString(r.Name) {
				prefix := "show interfaces " + kind + " "
				add(prefix+"node.tag", prefix+r.Name, "/interfaces/"+r.Name)
			}
		}
	case "/config/tree":
		direct("show configuration")
	case "/config/set":
		direct("show configuration commands")
	case "/config/history":
		direct("show system commit")
	case "/logs/journal":
		direct("show log")
		if page.Series["journal"] != nil {
			add("monitor log priority err", "monitor log priority err", page.Path, "tab", "journal", "priority", "err")
		}
	case "/system/resources":
		for _, r := range section.Records {
			if r.ID == "memory" || r.ID == "cpu" {
				command := "show system " + r.ID
				add(command, command, page.Path, "tab", section.ID, "sel", r.ID)
			}
		}
	case "/vpn/wireguard/peers":
		direct("show interfaces wireguard")
	case "/conntrack/flows":
		direct("show conntrack table")
	case "/firewall/chains":
		direct("show firewall")
	case "/services/leases":
		direct("show dhcp server leases")
		seen := map[string]bool{}
		for _, r := range section.Records {
			if pool := r.Category; argument.MatchString(pool) && !seen[pool] {
				seen[pool] = true
				add("show dhcp server leases pool node.tag", "show dhcp server leases pool "+pool, page.Path, "tab", "leases", "pool", pool)
			}
		}
	case "/routing/routes":
		var v4, v6 bool
		for _, r := range section.Records {
			if prefix, err := netip.ParsePrefix(r.Name); err == nil {
				v4 = v4 || prefix.Addr().Is4()
				v6 = v6 || prefix.Addr().Is6()
			}
		}
		if v4 {
			add("show ip route", "show ip route", page.Path, "tab", "routes", "family", "ipv4")
		}
		if v6 {
			add("show ipv6 route", "show ipv6 route", page.Path, "tab", "routes", "family", "ipv6")
		}
	}
	return out
}

// A lease listing and a DHCP utilization summary are deliberately different
// views. Apply exact pool/family selectors before building records or lookups.
func filterCLIPage(p Page, q url.Values) Page {
	family, pool := q.Get("family"), q.Get("pool")
	errorsOnly := p.Path == "/logs" && q.Get("priority") == "err"
	if !errorsOnly && !(p.Path == "/routing" && (family == "ipv4" || family == "ipv6")) && !(p.Path == "/services" && pool != "") {
		return p
	}
	p.Sections = slices.Clone(p.Sections)
	for i, s := range p.Sections {
		if p.Path == "/routing" && s.ID == "routes" {
			p.Sections[i].Records = slices.DeleteFunc(slices.Clone(s.Records), func(r Record) bool {
				p, err := netip.ParsePrefix(r.Name)
				return err != nil || (family == "ipv4") != p.Addr().Is4()
			})
		}
		if p.Path == "/services" && s.ID == "leases" {
			p.Sections[i].Records = slices.DeleteFunc(slices.Clone(s.Records), func(r Record) bool { return r.Category != pool })
		}
		if errorsOnly && s.ID == "journal" {
			p.Sections[i].Records = slices.DeleteFunc(slices.Clone(s.Records), func(r Record) bool { return r.Status != "Critical" && r.Status != "Error" })
		}
	}
	return p
}

func cliScope(path, tab string, q url.Values) (key, value string) {
	switch {
	case path == "/services" && tab == "leases" && argument.MatchString(q.Get("pool")):
		return "pool", q.Get("pool")
	case path == "/routing" && tab == "routes" && (q.Get("family") == "ipv4" || q.Get("family") == "ipv6"):
		return "family", q.Get("family")
	case path == "/logs" && tab == "journal" && q.Get("priority") == "err":
		return "priority", "err"
	}
	return "", ""
}

func appendCLIScope(path string, q url.Values, pairs []string) []string {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i] == "tab" {
			if key, val := cliScope(path, pairs[i+1], q); key != "" {
				return append(pairs, key, val)
			}
		}
	}
	return pairs
}

type cliView struct {
	Commands        []string
	Tabs            []NavItem
	Note            string
	ScopeKey, Scope string
}

func cliEquivalent(v PageView, cli opmode.Catalog, q url.Values) cliView {
	out := cliView{Note: "No installed CLI equivalent is mapped to this view."}
	out.ScopeKey, out.Scope = cliScope(v.Path, v.TabID, q)
	if strings.HasPrefix(v.Path, "/interfaces/") && v.InterfaceDetail != nil {
		name := strings.TrimPrefix(v.Path, "/interfaces/")
		parts := strings.Fields(v.Node)
		if len(parts) == 3 && parts[0] == "interfaces" && parts[2] == name && argument.MatchString(name) {
			base, pattern := "show "+v.Node, "show interfaces "+parts[1]+" node.tag"
			for _, s := range v.Sections {
				suffix, ok := map[string]string{"overview": "", "counters": " statistics", "optics": " transceiver"}[s.ID]
				if _, exists := cli.Nodes[pattern+suffix]; !exists || !ok || len(s.Records) == 0 {
					continue
				}
				if s.ID == v.TabID {
					out.Commands = append(out.Commands, base+suffix)
				} else {
					out.Tabs = append(out.Tabs, NavItem{Title: base + suffix, Href: v.paletteLink(v.Path, "tab", s.ID)})
				}
			}
		}
	}
	for _, section := range v.Sections {
		for _, c := range viewCommands(v.Page, section, cli) {
			if c.path != v.Path {
				continue
			}
			if strings.HasPrefix(c.text, "monitor ") && (!v.Live || v.RangeID != "live" || q.Get("priority") != "err") {
				continue
			}
			if c.text == "show log" && q.Get("priority") == "err" {
				continue
			}
			if section.ID == "leases" {
				command := "show dhcp server leases"
				if pool := q.Get("pool"); pool != "" {
					command += " pool " + pool
				}
				if c.text != command {
					continue
				}
			}
			if section.ID != v.TabID {
				out.Tabs = append(out.Tabs, NavItem{Title: c.text, Href: v.paletteLink(c.path, c.query...)})
				continue
			}
			out.Commands = append(out.Commands, c.text)
		}
	}
	if len(out.Commands) == 0 && len(cli.Nodes) == 0 {
		out.Note = cli.Message
	}
	if len(out.Commands) != 0 {
		out.Note = "The dashboard presents collected data, not CLI output. Rates and trends are derived from samples."
	}
	return out
}
