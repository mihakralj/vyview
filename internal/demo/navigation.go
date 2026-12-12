package demo

import (
	"encoding/json"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// Keep the fixture independent of the workstation's configuration and CLI.
var fixtureTree = vyosconfig.Parse(`interfaces {
 ethernet eth0 {
  address 203.0.113.42/24
 }
 ethernet eth3 {
  description Lab
 }
 wireguard wg0 {
  description VPN
 }
}
firewall {
 zone WAN {
  default-action drop
 }
}
protocols {
 static {
  route 0.0.0.0/0 {
   next-hop 203.0.113.1 {
   }
  }
 }
}
qos {
 interface eth0 {
 }
}
service {
 dhcp-server {
  shared-network-name LAN {
  }
 }
 ntp {
  server 192.0.2.123 {
  }
 }
}
system {
 host-name demo-router
}`)

var lenses = []Destination{
	{"/", "Overview", "icon-overview"}, {"/internet", "WAN", "icon-internet"},
	{"/clients", "Hosts", "icon-clients"}, {"/logs", "Log", "icon-logs"},
}

// These map existing operational views, not the inventory of configuration roots.
var rootPages = map[string][]string{
	"interfaces": {"/interfaces", "/vpn/wireguard", "/topology"},
	"system":     {"/system", "/conntrack", "/dataplane"},
	"firewall":   {"/firewall"}, "protocols": {"/routing"}, "service": {"/services"}, "qos": {"/qos"},
}

func configFor(meta ShellMeta) *vyosconfig.Node {
	if !meta.Live && meta.Config == nil {
		return fixtureTree
	}
	return meta.Config
}

func branchChildren(n *vyosconfig.Node) []*vyosconfig.Node {
	if n == nil {
		return nil
	}
	var children []*vyosconfig.Node
	for _, c := range n.Children {
		if c.Block && !c.Redacted && c.Name != "" {
			children = append(children, c)
		}
	}
	slices.SortFunc(children, func(a, b *vyosconfig.Node) int { return strings.Compare(a.Name, b.Name) })
	return children
}

// A tagged node such as "ethernet eth0" is one branch, not two path components.
func resolveBranch(root *vyosconfig.Node, wanted string) (selected *vyosconfig.Node, node, parent string) {
	selected = root
	for rest := wanted; rest != "" && selected != nil; {
		var next *vyosconfig.Node
		for _, c := range selected.Children {
			if c.Block && !c.Redacted && (rest == c.Name || strings.HasPrefix(rest, c.Name+" ")) {
				if next == nil || len(c.Name) > len(next.Name) {
					next = c
				}
			}
		}
		if next == nil {
			break
		}
		parent, selected = node, next
		node = strings.TrimSpace(node + " " + next.Name)
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, next.Name), " ")
	}
	return
}

func inferredNode(route string, root *vyosconfig.Node) string {
	if strings.HasPrefix(route, "/interfaces/") {
		name := strings.TrimPrefix(route, "/interfaces/")
		interfaces, selected, _ := resolveBranch(root, "interfaces")
		if selected == "interfaces" {
			for _, child := range branchChildren(interfaces) {
				_, tag, _ := strings.Cut(child.Name, " ")
				if tag == name {
					return "interfaces " + child.Name
				}
				if suffix, ok := strings.CutPrefix(name, tag+"."); ok && tag != "" {
					_, n, _ := resolveBranch(root, "interfaces "+child.Name+" vif "+suffix)
					if strings.HasSuffix(n, " vif "+suffix) {
						return n
					}
				}
			}
		}
		return "interfaces"
	}
	for rootName, routes := range rootPages {
		if slices.Contains(routes, route) {
			return rootName
		}
	}
	return ""
}

func (s *Shell) buildNavigation(route string, meta ShellMeta) {
	link := func(route string, pairs ...string) string {
		return viewURLMode(meta.Live, route, s.Scenario, s.RangeID, append(pairs, "scoutTheme", s.Theme)...)
	}
	root := configFor(meta)
	s.ConfigUnavailable = meta.Live && root == nil
	wanted := meta.SelectedNode
	if wanted == "" {
		wanted = inferredNode(route, root)
	}
	roots := make(map[string]bool)
	for _, branch := range branchChildren(root) {
		roots[branch.Name] = true
	}
	for name, available := range meta.RuntimeRoots {
		if available {
			roots[name] = true
		}
	}
	selected, node, parent := resolveBranch(root, wanted)
	if route != "/config" && node == "" && roots[wanted] {
		node, selected = wanted, nil
	}
	s.Configuring = route == "/config"
	s.MissingNode = meta.SelectedNode != "" && node != meta.SelectedNode
	s.Node = node
	browse := "/tree"
	if s.Configuring {
		browse = "/config"
	}
	s.TreeURL, s.ParentURL = link("/tree"), link(browse, "node", parent)
	s.OperateURL, s.ConfigureURL = link("/tree", "node", node), link("/config", "node", node)
	if s.Configuring {
		s.SearchURL = link("/search", "node", node, "mode", "configure")
	} else {
		s.SearchURL = link("/search", "node", node)
	}
	// A runtime-only root has no saved configuration; don't invent a matching node.
	if selected == nil && node != "" {
		s.ConfigureURL = link("/config")
	}
	for _, lens := range lenses {
		item := NavItem{Title: lens.Title, Icon: lens.Icon, Href: link(lens.Path), Current: route == lens.Path}
		s.Mobile = append(s.Mobile, item)
		if !s.Configuring {
			s.Rail = append(s.Rail, NavSection{Title: item.Title, Icon: item.Icon, Href: item.Href, Primary: item.Current})
		}
	}
	s.Mobile = append(s.Mobile, NavItem{Title: "Tree", Href: s.TreeURL, Current: route == "/tree" || s.Configuring})
	items := make(map[string]Destination)
	for _, d := range destinations {
		if !meta.HiddenPaths[d.Path] {
			items[d.Path] = d
		}
	}
	var names []string
	for name := range roots {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		_, cfgNode, _ := resolveBranch(root, name)
		if s.Configuring && cfgNode == "" {
			continue
		}
		icon := "icon-configuration"
		entry := NavSection{Title: name, Href: link(browse, "node", name), TreeRoot: true}
		var views []NavItem
		for _, p := range rootPages[name] {
			if d, ok := items[p]; ok {
				if len(views) == 0 {
					icon = d.Icon
				}
				viewHref := link(p)
				if strings.HasPrefix(node, name+" ") {
					viewHref = link(p, "node", node)
				}
				views = append(views, NavItem{Title: d.Title, Href: viewHref, Current: route == p})
			}
		}
		entry.Icon = icon
		entry.Current = node == name || strings.HasPrefix(node, name+" ")
		entry.Open = entry.Current
		entry.Primary = entry.Current && node == name && route == browse
		if entry.Open {
			for _, child := range branchChildren(selected) {
				item := NavItem{Title: child.Name, Href: link(browse, "node", node+" "+child.Name)}
				s.Branches = append(s.Branches, item)
			}
			s.Views = views
			// A concrete interface path has a more useful destination than its inventory.
			if name == "interfaces" && selected != nil && node != name {
				tokens := strings.Fields(node)
				if len(tokens) == 3 || (len(tokens) == 5 && tokens[3] == "vif") {
					ifName := tokens[2]
					if len(tokens) == 5 {
						ifName += "." + tokens[4]
					}
					if (!meta.Live || meta.Interfaces[ifName]) && path.Base(ifName) == ifName && ifName != "." && ifName != ".." {
						s.Views = append([]NavItem{{Title: "Interface " + ifName, Href: link("/interfaces/" + url.PathEscape(ifName))}}, s.Views...)
					}
				}
			}
			entry.Items = append(entry.Items, s.Branches...)
			if !s.Configuring {
				entry.Items = append(entry.Items, s.Views...)
			}
		}
		s.Rail = append(s.Rail, entry)
	}
	for _, p := range []string{"/health", "/ai-diagnostics", "/search", "/settings"} {
		if p == "/search" {
			s.Tools = append(s.Tools, NavItem{Title: "Search", Href: s.SearchURL})
		} else if d, ok := items[p]; ok {
			s.Tools = append(s.Tools, NavItem{Title: d.Title, Href: link(p), Current: route == p})
		}
	}
	settings := NavSection{Title: "Settings", Href: link("/settings"), Icon: "icon-settings", Primary: route == "/settings", Footer: true}
	if settings.Primary || route == "/ai-diagnostics" {
		settings.Current, settings.Open = true, true
		for _, t := range s.Tools {
			if t.Title == "AI Diagnostics" {
				settings.Items = append(settings.Items, t)
			}
		}
	}
	s.Rail = append(s.Rail, settings)
}

type branchView struct {
	Shell
	Commands, SnapshotJSON string
}

func newBranchView(shell Shell, meta ShellMeta) (branchView, error) {
	v := branchView{Shell: shell}
	if !shell.Configuring || shell.Node == "" {
		return v, nil
	}
	n, found, _ := resolveBranch(configFor(meta), shell.Node)
	if n == nil || found != shell.Node {
		return v, ErrNotFound
	}
	scoped := *n
	scoped.Name = found
	lines, commands := vyosconfig.Flatten(&vyosconfig.Node{Children: []*vyosconfig.Node{&scoped}})
	v.Commands = commands
	// Export only display-safe fields, never secret comparison tags or parser internals.
	values := make(map[string][]string)
	for _, line := range lines {
		values[line.Path] = append(values[line.Path], line.Value)
	}
	raw, err := json.MarshalIndent(values, "", "  ")
	v.SnapshotJSON = string(raw)
	return v, err
}
