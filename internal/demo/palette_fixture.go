package demo

import (
	"context"
	"strings"

	"github.com/mihakralj/vyview/internal/opmode"
)

func (Fixtures) OpModeCatalog() opmode.Catalog {
	c := opmode.Catalog{Message: "Fixture CLI definitions · not an inventory of this host.", Nodes: map[string]opmode.Node{}}
	for command, help := range map[string]string{
		"show interfaces":                               "Show interface status",
		"show interfaces ethernet node.tag":             "Show a named Ethernet interface",
		"show interfaces ethernet node.tag statistics":  "Show Ethernet counters",
		"show interfaces ethernet node.tag transceiver": "Show transceiver readings",
		"show interfaces wireguard":                     "Show WireGuard interfaces and peers",
		"show configuration":                            "Show router configuration",
		"show configuration commands":                   "Display configuration as set commands",
		"show system commit":                            "Show commit history",
		"show system memory":                            "Display memory usage",
		"show system cpu":                               "Display CPU usage",
		"show conntrack table":                          "Display tracked connections",
		"show firewall":                                 "Display firewall rules",
		"show ip route":                                 "Show the IPv4 routing table",
		"show ipv6 route":                               "Show the IPv6 routing table",
		"show log":                                      "Show log entries",
		"show dhcp server leases":                       "Display DHCP leases",
		"show dhcp server leases pool node.tag":         "Display leases for a named pool",
		"show version":                                  "Show image version information",
	} {
		for i := strings.IndexByte(command, ' '); i >= 0; {
			parent := command[:i]
			if _, exists := c.Nodes[parent]; !exists {
				c.Nodes[parent] = opmode.Node{Help: "Browse " + parent}
			}
			next := strings.IndexByte(command[i+1:], ' ')
			if next < 0 {
				break
			}
			i += next + 1
		}
		c.Nodes[command] = opmode.Node{Help: help, Run: true}
	}
	return c
}

func (f Fixtures) PalettePages(ctx context.Context, rangeID, scenario string) []Page {
	var pages []Page
	for _, d := range destinations {
		if p, err := f.Page(ctx, d.Path, rangeID, scenario); err == nil {
			pages = append(pages, p)
		}
	}
	return pages
}
