package live

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// firewallSections lists the firewall views; Zones and Flowtables appear only when configured.
func firewallSections(zones, flowtables, counters bool) []demo.Section {
	var out []demo.Section
	if zones {
		out = append(out, demo.Section{ID: "zones", Title: "Zones", Columns: []string{"Interfaces", "Default action", "From zones"}})
	}
	rules := demo.Section{ID: "rules", Title: "Rules", Columns: []string{"Match", "Action"}}
	if counters {
		rules.Columns = []string{"Match", "Verdict", "Packets", "Bytes"}
	}
	out = append(out, rules, demo.Section{ID: "groups", Title: "Groups", Columns: []string{"Members", "Description"}})
	if flowtables {
		out = append(out, demo.Section{ID: "flowtables", Title: "Flowtables", Columns: []string{"Offload", "Interfaces"}})
	}
	return out
}

func (p *Provider) firewallPage(ctx context.Context) demo.Page {
	var cfgRoot *vyosconfig.Node
	if cfg, ok := p.loadConfigCached(); ok {
		cfgRoot = cfg.Root
	}
	nft, ok := p.loadNftCached(ctx)
	return firewallView(cfgRoot, nft, ok)
}

func firewallView(cfg *vyosconfig.Node, nft probe.NftSnapshot, hasNft bool) demo.Page {
	counters := hasNft && (len(nft.Rules) > 0 || len(nft.Flowtables) > 0)
	zones, _ := vyosconfig.ExtractZones(cfg)
	rules, tables, _ := vyosconfig.ExtractFirewall(cfg)
	page := demo.Page{
		Path:        "/firewall",
		Title:       "Firewall",
		Description: "Zones, rules grouped by chain, reusable groups and flowtables from the VyOS firewall configuration.",
		Source:      "/config/config.boot (firewall stanza)",
		Sections:    firewallSections(len(zones) > 0, len(tables) > 0 || (counters && len(nft.Flowtables) > 0), counters),
	}
	if counters {
		page.Description = "Zones, live nftables rule counters grouped by chain, reusable groups and flowtables."
		page.Source = "nftables JSON via vyview-probe & /config/config.boot"
	}
	section := func(id string) *demo.Section {
		i := slices.IndexFunc(page.Sections, func(s demo.Section) bool { return s.ID == id })
		if i < 0 {
			return nil
		}
		return &page.Sections[i]
	}

	// Rule IDs per "ipv4:CHAIN" key, so zone policies resolve to the rules they reference.
	byChain := make(map[string][]string)
	ruleSec := section("rules")
	if counters {
		for i, r := range nft.Rules {
			family, chain, ok := nftChain(r.Family, r.Table, r.Chain)
			if !ok {
				continue
			}
			name := r.Comment
			if name == "" {
				name = fmt.Sprintf("handle %d", r.Handle)
			}
			id := fmt.Sprintf("nft-%d", i)
			byChain[strings.ToLower(family)+":"+chain] = append(byChain[strings.ToLower(family)+":"+chain], id)
			ruleSec.Records = append(ruleSec.Records, demo.Record{
				ID: id, Name: name, Status: titleWord(r.Verdict), Group: family + " " + chain,
				Detail:  fmt.Sprintf("%s/%s · %s: %s → %s (%s packets, %s).", r.Family, r.Table, r.Chain, r.Match, r.Verdict, formatCount(r.Packets), formatBytes(r.Bytes)),
				Related: "/conntrack",
				Values:  []string{r.Match, r.Verdict, formatCount(r.Packets), formatBytes(r.Bytes)},
			})
		}
	} else {
		for i, r := range rules {
			chain := strings.ReplaceAll(strings.TrimPrefix(r.Chain, "name "), " / ", " ")
			detail := r.Description
			if detail == "" {
				detail = fmt.Sprintf("%s %s rule %s (%s).", r.Family, chain, r.RuleID, r.Match)
			}
			id := fmt.Sprintf("fw-%d", i)
			byChain[strings.ToLower(r.Family)+":"+chain] = append(byChain[strings.ToLower(r.Family)+":"+chain], id)
			ruleSec.Records = append(ruleSec.Records, demo.Record{
				ID: id, Name: "Rule " + r.RuleID, Status: titleWord(r.Action), Group: r.Family + " " + chain,
				Detail: detail, Related: "/dataplane", Values: []string{r.Match, r.Action},
			})
		}
	}

	if zs := section("zones"); zs != nil {
		for _, z := range zones {
			page.ZoneNames = append(page.ZoneNames, z.Name)
			ifaces := strings.Join(z.Interfaces, ", ")
			if z.LocalZone {
				ifaces = "router (local zone)"
			}
			var from []string
			for _, fp := range z.From {
				from = append(from, fp.FromZone)
			}
			zs.Records = append(zs.Records, demo.Record{
				ID: "zone-" + z.Name, Name: z.Name, Status: titleWord(z.DefaultAction),
				Detail: fmt.Sprintf("Zone %s: %s; default %s for traffic without a from-zone policy.", z.Name, cmp.Or(ifaces, "no interfaces"), z.DefaultAction),
				Values: []string{cmp.Or(ifaces, "—"), z.DefaultAction, cmp.Or(strings.Join(from, ", "), "—")},
			})
		}
		for _, dst := range zones {
			for _, src := range zones {
				if src.Name == dst.Name {
					continue
				}
				pol4 := demo.ZonePolicy{From: src.Name, To: dst.Name, Family: "ipv4", Action: dst.DefaultAction}
				pol6 := demo.ZonePolicy{From: src.Name, To: dst.Name, Family: "ipv6", Action: dst.DefaultAction}
				if i := slices.IndexFunc(dst.From, func(fp vyosconfig.ZoneFromPolicy) bool { return fp.FromZone == src.Name }); i >= 0 {
					fp := dst.From[i]
					pol4.Action = fp.IPv4Action
					if fp.IPv4Chain != "" {
						pol4.RuleIDs = append(pol4.RuleIDs, byChain["ipv4:"+fp.IPv4Chain]...)
					}
					pol6.Action = fp.IPv6Action
					if fp.IPv6Chain != "" {
						pol6.RuleIDs = append(pol6.RuleIDs, byChain["ipv6:"+fp.IPv6Chain]...)
					}
				}
				page.ZonePolicies = append(page.ZonePolicies, pol4, pol6)
			}
		}
	}

	groups := vyosconfig.ExtractFirewallGroups(cfg)
	slices.SortStableFunc(groups, func(a, b vyosconfig.FirewallGroup) int { return cmp.Compare(groupRank(a.Kind), groupRank(b.Kind)) })
	groupSec := section("groups")
	for _, g := range groups {
		groupSec.Records = append(groupSec.Records, demo.Record{
			ID: "grp-" + strings.ReplaceAll(g.Kind, " ", "-") + "-" + g.Name, Name: g.Name,
			Status: fmt.Sprintf("%d members", len(g.Members)), Group: groupLabel(g.Kind),
			Detail: cmp.Or(g.Description, fmt.Sprintf("Firewall %s %s.", g.Kind, g.Name)),
			Values: []string{cmp.Or(strings.Join(g.Members, ", "), "—"), cmp.Or(g.Description, "—")},
		})
	}

	if fs := section("flowtables"); fs != nil {
		if counters && len(nft.Flowtables) > 0 {
			for i, ft := range nft.Flowtables {
				mode := "software"
				if ft.Offload {
					mode = "hardware"
				}
				fs.Records = append(fs.Records, demo.Record{
					ID: fmt.Sprintf("ft-%d", i), Name: ft.Name, Status: "Active", Related: "/dataplane",
					Detail: fmt.Sprintf("nftables flowtable %s/%s %s (%s offload) across %s.", ft.Family, ft.Table, ft.Name, mode, strings.Join(ft.Devices, ", ")),
					Values: []string{mode, strings.Join(ft.Devices, ", ")},
				})
			}
		} else {
			for _, ft := range tables {
				fs.Records = append(fs.Records, demo.Record{
					ID: "ft-" + ft.Name, Name: ft.Name, Status: "Configured", Related: "/dataplane",
					Detail: fmt.Sprintf("Firewall flowtable %s with %s offload across %s.", ft.Name, ft.Offload, strings.Join(ft.Interfaces, ", ")),
					Values: []string{ft.Offload, strings.Join(ft.Interfaces, ", ")},
				})
			}
		}
	}
	return page
}

var nftHookChain = regexp.MustCompile(`^VYOS_(?:IPV6_)?(FORWARD|INPUT|OUTPUT|PREROUTING)_(filter|raw)$`)

// nftChain maps a VyOS-generated nftables chain in table vyos_filter back to
// its configured name: NAME_X/NAME6_X to X and VYOS_[IPV6_]HOOK_kind to
// "hook kind". Zone dispatch, state-policy, fragment and other tables are
// VyOS plumbing, so ok is false for them.
func nftChain(family, table, chain string) (label, name string, ok bool) {
	if table != "vyos_filter" {
		return "", "", false
	}
	switch family {
	case "ip":
		family = "IPv4"
	case "ip6":
		family = "IPv6"
	case "bridge":
		family = "Bridge"
	}
	if n, found := strings.CutPrefix(chain, "NAME6_"); found {
		return family, n, true
	}
	if n, found := strings.CutPrefix(chain, "NAME_"); found {
		return family, n, true
	}
	if m := nftHookChain.FindStringSubmatch(chain); m != nil {
		return family, strings.ToLower(m[1]) + " " + m[2], true
	}
	return "", "", false
}

var groupOrder = []string{"address-group", "ipv6-address-group", "network-group", "ipv6-network-group", "port-group", "interface-group"}

func groupRank(kind string) int {
	if i := slices.Index(groupOrder, kind); i >= 0 {
		return i
	}
	return len(groupOrder)
}

// groupLabel turns "ipv6-network-group" into "IPv6 network groups".
func groupLabel(kind string) string {
	dynamic := strings.HasPrefix(kind, "dynamic-group ")
	words := strings.Split(strings.TrimSuffix(strings.TrimPrefix(kind, "dynamic-group "), "-group"), "-")
	for i, w := range words {
		switch w {
		case "ipv4", "ipv6":
			words[i] = "IPv" + w[3:]
		case "mac":
			words[i] = "MAC"
		}
	}
	if dynamic {
		words = append([]string{"dynamic"}, words...)
	}
	label := strings.Join(words, " ") + " groups"
	return strings.ToUpper(label[:1]) + label[1:]
}

func titleWord(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
