package demo

import (
	"strings"

	"github.com/mihakralj/vyview/internal/vyosconfig"
)

// ConfigNodes projects the redacted saved snapshot into native disclosure rows.
func ConfigNodes(nodes []*vyosconfig.Node, parent string) []ConfigNode {
	out := make([]ConfigNode, 0, len(nodes))
	parentHref := ConfigEvidencePath(parent)
	for _, n := range nodes {
		node := ConfigNode{Name: n.Name, Value: n.Value, Block: n.Block, Redacted: n.Redacted}
		if n.Block && !n.Redacted {
			node.Path = strings.TrimSpace(parent + " " + n.Name)
			if href := ConfigEvidencePath(node.Path); href != parentHref {
				node.Href = href
			}
			node.Children = ConfigNodes(n.Children, node.Path)
		}
		out = append(out, node)
	}
	return out
}

func ConfigEvidencePath(cfgPath string) string {
	fields := strings.Fields(cfgPath)
	if len(fields) == 0 {
		return ""
	}
	switch fields[0] {
	case "interfaces":
		if len(fields) >= 5 && (fields[3] == "vif" || fields[3] == "vif-s") {
			return "/interfaces/" + fields[2] + "." + fields[4]
		}
		if len(fields) >= 3 {
			return "/interfaces/" + fields[2]
		}
	case "firewall":
		return "/firewall"
	case "protocols":
		return "/routing"
	case "service":
		return "/services"
	case "system":
		return "/system"
	}
	return ""
}
