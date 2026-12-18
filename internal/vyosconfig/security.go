package vyosconfig

import (
	"fmt"
	"slices"
	"strings"
)

// FirewallZone represents a configured VyOS firewall zone and its directional policies.
type FirewallZone struct {
	Name          string
	LocalZone     bool
	DefaultAction string // "drop", "reject", "accept"
	Interfaces    []string
	From          []ZoneFromPolicy
}

// ZoneFromPolicy maps traffic entering a zone from another zone to named firewall chains.
type ZoneFromPolicy struct {
	FromZone      string
	IPv4Chain     string
	IPv6Chain     string
	Action        string // "accept", "drop", "reject", "mixed"
	RuleCount     int
	IPv4Action    string // "accept", "drop", "reject", "mixed"
	IPv4RuleCount int
	IPv6Action    string // "accept", "drop", "reject", "mixed"
	IPv6RuleCount int
}

// BaseChainPolicy summarizes a non-zone VyOS ipv4/ipv6 base hook (input, forward, output).
type BaseChainPolicy struct {
	Family        string // "IPv4", "IPv6"
	Hook          string // "input", "forward", "output"
	DefaultAction string
	RuleCount     int
	AcceptRules   int
	DropRules     int
}

// SecurityCheck is a read-only router hardening check result.
type SecurityCheck struct {
	ID          string
	Name        string
	Category    string // "Firewall", "Management", "Dataplane", "System"
	Status      string // "Pass", "Warning", "Info"
	Reading     string
	Detail      string
	Remediation string
	Related     string
}

// ExtractZones parses VyOS `firewall zone` definitions and resolves custom named chains
// to compute directional zone policies (action + rule count).
func ExtractZones(root *Node) ([]FirewallZone, []BaseChainPolicy) {
	if root == nil {
		return nil, nil
	}
	fw := findChild(root, "firewall")
	if fw == nil {
		return nil, nil
	}

	// Collect custom named chains (`firewall ipv4 name <C>` and `firewall ipv6 name <C>`).
	type chainInfo struct {
		defaultAction string
		ruleCount     int
		acceptCount   int
		dropCount     int
	}
	namedChains := make(map[string]chainInfo)
	var baseChains []BaseChainPolicy

	for _, famNode := range fw.Children {
		if famNode.Name != "ipv4" && famNode.Name != "ipv6" {
			continue
		}
		famLabel := "IPv4"
		if famNode.Name == "ipv6" {
			famLabel = "IPv6"
		}
		for _, ch := range famNode.Children {
			if strings.HasPrefix(ch.Name, "name ") {
				cname := strings.TrimPrefix(ch.Name, "name ")
				ci := inspectChainNode(ch)
				namedChains[famNode.Name+":"+cname] = chainInfo(ci)
				continue
			}
			if ch.Name == "input" || ch.Name == "forward" || ch.Name == "output" {
				filterNode := findChild(ch, "filter")
				if filterNode == nil {
					continue
				}
				ci := inspectChainNode(filterNode)
				baseChains = append(baseChains, BaseChainPolicy{
					Family:        famLabel,
					Hook:          ch.Name,
					DefaultAction: ci.defaultAction,
					RuleCount:     ci.ruleCount,
					AcceptRules:   ci.acceptCount,
					DropRules:     ci.dropCount,
				})
			}
		}
	}

	// Parse `firewall zone <name>`.
	var zones []FirewallZone
	for _, ch := range fw.Children {
		if !strings.HasPrefix(ch.Name, "zone ") {
			continue
		}
		z := FirewallZone{
			Name:          strings.TrimPrefix(ch.Name, "zone "),
			DefaultAction: "drop",
		}
		for _, sub := range ch.Children {
			switch {
			case sub.Name == "local-zone":
				z.LocalZone = true
			case sub.Name == "default-action" && sub.Value != "":
				z.DefaultAction = strings.ToLower(sub.Value)
			case sub.Name == "interface" && sub.Value != "":
				z.Interfaces = append(z.Interfaces, sub.Value)
			case sub.Name == "member":
				for _, m := range sub.Children {
					if m.Name == "interface" && m.Value != "" {
						z.Interfaces = append(z.Interfaces, m.Value)
					}
				}
			case strings.HasPrefix(sub.Name, "from "):
				fromName := strings.TrimPrefix(sub.Name, "from ")
				fp := ZoneFromPolicy{FromZone: fromName, Action: z.DefaultAction}
				if fwSub := findChild(sub, "firewall"); fwSub != nil {
					for _, leaf := range fwSub.Children {
						switch leaf.Name {
						case "name":
							fp.IPv4Chain = leaf.Value
						case "ipv6-name":
							fp.IPv6Chain = leaf.Value
						}
					}
				}
				// Resolve rule count and effective action from referenced chain(s).
				var ci chainInfo
				var hasChain bool
				var c4, c6 chainInfo
				var ok4, ok6 bool
				if fp.IPv4Chain != "" {
					if c, ok := namedChains["ipv4:"+fp.IPv4Chain]; ok {
						c4, ok4 = c, true
						ci = c
						hasChain = true
					}
				}
				if fp.IPv6Chain != "" {
					if c, ok := namedChains["ipv6:"+fp.IPv6Chain]; ok {
						c6, ok6 = c, true
						ci.ruleCount += c.ruleCount
						ci.acceptCount += c.acceptCount
						ci.dropCount += c.dropCount
						if !hasChain {
							ci.defaultAction = c.defaultAction
							hasChain = true
						} else if c.defaultAction == "accept" && ci.defaultAction != "accept" {
							// Never let an IPv4 default-drop mask an IPv6 default-accept.
							ci.defaultAction = "accept"
						}
					}
				}
				resolveAction := func(c chainInfo, ok bool) (string, int) {
					if !ok {
						return z.DefaultAction, 0
					}
					act := z.DefaultAction
					if c.defaultAction != "" {
						act = c.defaultAction
					}
					if c.ruleCount > 0 {
						if c.acceptCount > 0 && (c.dropCount > 0 || act == "drop" || act == "reject") {
							act = "mixed"
						} else if c.dropCount > 0 && act == "accept" {
							act = "mixed"
						}
					}
					return act, c.ruleCount
				}
				fp.IPv4Action, fp.IPv4RuleCount = resolveAction(c4, ok4)
				fp.IPv6Action, fp.IPv6RuleCount = resolveAction(c6, ok6)
				fp.Action, fp.RuleCount = resolveAction(ci, hasChain)
				z.From = append(z.From, fp)
			}
		}
		zones = append(zones, z)
	}
	return zones, baseChains
}

type chainInspect struct {
	defaultAction string
	ruleCount     int
	acceptCount   int
	dropCount     int
}

func inspectChainNode(n *Node) chainInspect {
	ci := chainInspect{defaultAction: "accept"}
	if n == nil {
		return ci
	}
	for _, ch := range n.Children {
		if ch.Name == "default-action" && ch.Value != "" {
			ci.defaultAction = strings.ToLower(ch.Value)
			continue
		}
		if strings.HasPrefix(ch.Name, "rule ") {
			ci.ruleCount++
			for _, leaf := range ch.Children {
				if leaf.Name == "action" {
					switch strings.ToLower(leaf.Value) {
					case "accept", "offload", "jump", "return":
						ci.acceptCount++
					case "drop", "reject":
						ci.dropCount++
					}
				}
			}
		}
	}
	return ci
}

// AnalyzeSecurity evaluates read-only VyOS firewall, management, and hardening posture.
func AnalyzeSecurity(root *Node, hasNftRules bool) []SecurityCheck {
	var checks []SecurityCheck
	if root == nil {
		return []SecurityCheck{{
			ID:      "sec-nocfg",
			Name:    "Configuration readability",
			Category: "System",
			Status:  "Warning",
			Reading: "Unavailable",
			Detail:  "Unable to read /config/config.boot for security posture analysis.",
			Related: "/config",
		}}
	}

	fw := findChild(root, "firewall")
	zones, baseChains := ExtractZones(root)
	_, flowtables, _ := ExtractFirewall(root)

	// 1. Router-local / input firewall policy.
	inputProtected := false
	inputSummary := "No input filter or LOCAL zone configured"
	for _, z := range zones {
		if z.LocalZone || strings.EqualFold(z.Name, "LOCAL") {
			if z.DefaultAction == "drop" || z.DefaultAction == "reject" {
				inputProtected = true
				inputSummary = fmt.Sprintf("Zone %s default-action %s (%d inbound zone policies)", z.Name, z.DefaultAction, len(z.From))
			} else {
				inputSummary = fmt.Sprintf("Zone %s default-action is %s", z.Name, z.DefaultAction)
			}
		}
	}
	if !inputProtected {
		for _, bc := range baseChains {
			if bc.Hook == "input" {
				if bc.DefaultAction == "drop" || bc.DefaultAction == "reject" {
					inputProtected = true
					inputSummary = fmt.Sprintf("%s input filter default-action %s (%d rules)", bc.Family, bc.DefaultAction, bc.RuleCount)
				} else {
					inputSummary = fmt.Sprintf("%s input filter default-action is %s (%d rules)", bc.Family, bc.DefaultAction, bc.RuleCount)
				}
			}
		}
	}
	if inputProtected {
		checks = append(checks, SecurityCheck{
			ID:       "sec-input-fw",
			Name:     "Router input protection",
			Category: "Firewall",
			Status:   "Pass",
			Reading:  "Default drop/reject",
			Detail:   inputSummary + ".",
			Related:  "/firewall",
		})
	} else {
		checks = append(checks, SecurityCheck{
			ID:          "sec-input-fw",
			Name:        "Router input protection",
			Category:    "Firewall",
			Status:      "Warning",
			Reading:     "Open / unconfigured",
			Detail:      inputSummary + ".",
			Remediation: "Configure `set firewall ipv4 input filter default-action drop` (with established/related + LAN allow rules) or a LOCAL firewall zone.",
			Related:     "/firewall",
		})
	}

	// 2. Forward / inter-zone firewall policy.
	fwdProtected := false
	fwdDetail := "No forward filter or zone segmentation configured"
	if len(zones) >= 2 {
		dropZones := 0
		for _, z := range zones {
			if z.DefaultAction == "drop" || z.DefaultAction == "reject" {
				dropZones++
			}
		}
		if dropZones == len(zones) {
			fwdProtected = true
			fwdDetail = fmt.Sprintf("%d firewall zones configured, all with default drop/reject", len(zones))
		} else {
			fwdDetail = fmt.Sprintf("%d/%d firewall zones use default drop/reject", dropZones, len(zones))
		}
	} else {
		for _, bc := range baseChains {
			if bc.Hook == "forward" {
				if bc.DefaultAction == "drop" || bc.DefaultAction == "reject" {
					fwdProtected = true
					fwdDetail = fmt.Sprintf("%s forward filter default-action %s (%d rules)", bc.Family, bc.DefaultAction, bc.RuleCount)
				} else {
					fwdDetail = fmt.Sprintf("%s forward filter default-action is %s (%d rules)", bc.Family, bc.DefaultAction, bc.RuleCount)
				}
			}
		}
	}
	if fwdProtected {
		checks = append(checks, SecurityCheck{
			ID:       "sec-fwd-fw",
			Name:     "Forwarding & zone segmentation",
			Category: "Firewall",
			Status:   "Pass",
			Reading:  "Restrictive",
			Detail:   fwdDetail + ".",
			Related:  "/firewall",
		})
	} else {
		st := "Warning"
		if !hasNftRules && fw == nil {
			fwdDetail = "No firewall stanza configured in config.boot"
		}
		checks = append(checks, SecurityCheck{
			ID:          "sec-fwd-fw",
			Name:        "Forwarding & zone segmentation",
			Category:    "Firewall",
			Status:      st,
			Reading:     "Permissive",
			Detail:      fwdDetail + ".",
			Remediation: "Configure `set firewall ipv4 forward filter default-action drop` or segment interfaces with `set firewall zone`.",
			Related:     "/firewall",
		})
	}

	// 3. Global invalid-state drop policy.
	invalidDrop := false
	if fw != nil {
		if gopt := findChild(fw, "global-options"); gopt != nil {
			if sp := findChild(gopt, "state-policy"); sp != nil {
				if inv := findChild(sp, "invalid"); inv != nil {
					if act := findChild(inv, "action"); act != nil && strings.EqualFold(act.Value, "drop") {
						invalidDrop = true
					}
				}
			}
		}
	}
	if invalidDrop {
		checks = append(checks, SecurityCheck{
			ID:       "sec-state-invalid",
			Name:     "Invalid conntrack state drop",
			Category: "Firewall",
			Status:   "Pass",
			Reading:  "Enabled",
			Detail:   "firewall global-options state-policy invalid action drop is active.",
			Related:  "/firewall",
		})
	} else {
		checks = append(checks, SecurityCheck{
			ID:          "sec-state-invalid",
			Name:        "Invalid conntrack state drop",
			Category:    "Firewall",
			Status:      "Info",
			Reading:     "Not set",
			Detail:      "Global invalid-packet state policy is not explicitly set to drop.",
			Remediation: "Consider `set firewall global-options state-policy invalid action drop`.",
			Related:     "/firewall",
		})
	}

	// 4. SSH management hardening.
	svc := findChild(root, "service")
	if svc != nil {
		if sshNode := findChild(svc, "ssh"); sshNode != nil {
			noPass := findChild(sshNode, "disable-password-authentication") != nil
			listenAddrs := findChildValues(sshNode, "listen-address")
			var parts []string
			if noPass {
				parts = append(parts, "key-only auth")
			} else {
				parts = append(parts, "password auth allowed")
			}
			if len(listenAddrs) > 0 {
				parts = append(parts, "listen "+strings.Join(listenAddrs, ", "))
			} else {
				parts = append(parts, "all interfaces")
			}
			if noPass && len(listenAddrs) > 0 {
				checks = append(checks, SecurityCheck{
					ID:       "sec-ssh",
					Name:     "SSH management access",
					Category: "Management",
					Status:   "Pass",
					Reading:  "Key-only & scoped",
					Detail:   "SSH configured with " + strings.Join(parts, "; ") + ".",
					Related:  "/config",
				})
			} else {
				checks = append(checks, SecurityCheck{
					ID:          "sec-ssh",
					Name:        "SSH management access",
					Category:    "Management",
					Status:      "Warning",
					Reading:     strings.Join(parts, " · "),
					Detail:      "SSH management is active (" + strings.Join(parts, "; ") + ").",
					Remediation: "Restrict with `set service ssh listen-address <mgmt-ip>` and `set service ssh disable-password-authentication`.",
					Related:     "/config",
				})
			}
		}

		// 5. HTTPS management ACLs.
		if httpsNode := findChild(svc, "https"); httpsNode != nil {
			var aclAddrs []string
			if ac := findChild(httpsNode, "allow-client"); ac != nil {
				aclAddrs = findChildValues(ac, "address")
			}
			hasCert := findChild(httpsNode, "certificates") != nil
			if len(aclAddrs) > 0 {
				certNote := "self-signed TLS"
				if hasCert {
					certNote = "custom PKI certificate"
				}
				checks = append(checks, SecurityCheck{
					ID:       "sec-https",
					Name:     "HTTPS management ACL",
					Category: "Management",
					Status:   "Pass",
					Reading:  fmt.Sprintf("%d allowed CIDR(s)", len(aclAddrs)),
					Detail:   fmt.Sprintf("service https restricted to %s (%s).", strings.Join(aclAddrs, ", "), certNote),
					Related:  "/config",
				})
			} else {
				checks = append(checks, SecurityCheck{
					ID:          "sec-https",
					Name:        "HTTPS management ACL",
					Category:    "Management",
					Status:      "Info",
					Reading:     "No allow-client ACL",
					Detail:      "service https accepts connections from any reachable IP (rely on firewall input rules or add allow-client).",
					Remediation: "Optional: `set service https allow-client address <mgmt-subnet>`.",
					Related:     "/config",
				})
			}
		}

		// 6. Plaintext legacy services (telnet).
		if findChild(svc, "telnet") != nil {
			checks = append(checks, SecurityCheck{
				ID:          "sec-telnet",
				Name:        "Plaintext telnet disabled",
				Category:    "Management",
				Status:      "Warning",
				Reading:     "Telnet enabled",
				Detail:      "Unencrypted service telnet is configured.",
				Remediation: "Remove via `delete service telnet` and use SSH.",
				Related:     "/config",
			})
		} else {
			checks = append(checks, SecurityCheck{
				ID:       "sec-telnet",
				Name:     "Plaintext telnet disabled",
				Category: "Management",
				Status:   "Pass",
				Reading:  "Disabled",
				Detail:   "No unencrypted telnet management service is configured.",
				Related:  "/services",
			})
		}
	}

	// 7. Flowtable offload status.
	if len(flowtables) > 0 {
		names := make([]string, 0, len(flowtables))
		for _, ft := range flowtables {
			names = append(names, ft.Name+" ("+ft.Offload+")")
		}
		checks = append(checks, SecurityCheck{
			ID:       "sec-flowtable",
			Name:     "Fast-path flowtable offload",
			Category: "Dataplane",
			Status:   "Pass",
			Reading:  fmt.Sprintf("%d flowtable(s)", len(flowtables)),
			Detail:   "Configured flowtables: " + strings.Join(names, ", ") + ".",
			Related:  "/dataplane",
		})
	} else {
		checks = append(checks, SecurityCheck{
			ID:          "sec-flowtable",
			Name:        "Fast-path flowtable offload",
			Category:    "Dataplane",
			Status:      "Info",
			Reading:     "Software only",
			Detail:      "No firewall flowtable configured; all forwarded packets traverse full netfilter software path.",
			Remediation: "For 10G line-rate forwarding on Mono Gateway, configure `set firewall flowtable FT interface <if>`.",
			Related:     "/dataplane",
		})
	}

	return checks
}

func findChild(n *Node, name string) *Node {
	if n == nil {
		return nil
	}
	for _, ch := range n.Children {
		if ch.Name == name {
			return ch
		}
	}
	return nil
}

func findChildValues(n *Node, name string) []string {
	if n == nil {
		return nil
	}
	var out []string
	for _, ch := range n.Children {
		if ch.Name == name && ch.Value != "" {
			out = append(out, ch.Value)
		}
	}
	slices.Sort(out)
	return out
}
