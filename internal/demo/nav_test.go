package demo

import (
	"reflect"
	"testing"
)

func sectionTitles(sections []NavSection) []string {
	var titles []string
	for _, section := range sections {
		titles = append(titles, section.Title)
	}
	return titles
}

func TestRailGroupsViewsByOperatorQuestion(t *testing.T) {
	s := shell("/", "Overview", "normal", "1h", "")
	want := []string{"Overview", "Internet", "Clients", "Traffic", "Security", "Services", "Network", "System", "Settings"}
	if got := sectionTitles(s.Rail); !reflect.DeepEqual(got, want) {
		t.Fatalf("rail sections = %v, want %v", got, want)
	}
	if s.Rail[0].Items[0].Title != "Health & Alerts" || !s.Rail[0].Current || !s.Rail[0].Primary {
		t.Fatalf("Overview section should be primary on / and list Health & Alerts: %+v", s.Rail[0])
	}
}

func TestMobileBarIsFixedFiveItems(t *testing.T) {
	s := shell("/vpn/wireguard", "WireGuard", "normal", "1h", "")
	var got []string
	for _, item := range s.Mobile {
		got = append(got, item.Title)
	}
	if want := []string{"Overview", "Internet", "Clients", "Events", "More"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("mobile bar = %v, want %v", got, want)
	}
}

func TestRailOpensOnlyTheActiveSection(t *testing.T) {
	s := shell("/vpn/wireguard", "WireGuard", "normal", "1h", "")
	for _, section := range s.Rail {
		if section.Open != (section.Title == "Services") {
			t.Fatalf("section %q open = %v on /vpn/wireguard", section.Title, section.Open)
		}
	}
	services := s.Rail[5]
	if services.Primary || !services.Current {
		t.Fatalf("Services should be active but not the current page: %+v", services)
	}
	var current []string
	for _, item := range services.Items {
		if item.Current {
			current = append(current, item.Title)
		}
	}
	if !reflect.DeepEqual(current, []string{"WireGuard"}) {
		t.Fatalf("current sub-views = %v", current)
	}
}

func TestRailPromotesNextViewWhenPrimaryIsUnavailable(t *testing.T) {
	meta := ShellMeta{HiddenPaths: map[string]bool{"/interfaces": true, "/dataplane": true}}
	s := shellWithMeta("/topology", "Topology", "normal", "1h", "", meta)
	var network NavSection
	for _, section := range s.Rail {
		if section.Title == "Network" {
			network = section
		}
	}
	if network.Href == "" || len(network.Items) != 0 || !network.Primary {
		t.Fatalf("Network should fall back to Topology as its only view: %+v", network)
	}
	meta.HiddenPaths["/topology"] = true
	for _, section := range shellWithMeta("/", "Overview", "normal", "1h", "", meta).Rail {
		if section.Title == "Network" {
			t.Fatal("a section without available views must not be listed")
		}
	}
}
