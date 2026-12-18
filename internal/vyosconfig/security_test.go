package vyosconfig

import "testing"

func TestExtractZonesAndAnalyzeSecurity(t *testing.T) {
	cfg := Parse(`firewall {
  global-options {
    state-policy {
      invalid {
        action "drop"
      }
    }
  }
  flowtable FT {
    interface "eth3"
    interface "eth4"
    offload "hardware"
  }
  ipv4 {
    name LAN-TO-WAN {
      default-action "accept"
      rule 10 {
        action "drop"
        description "Block telemetry"
      }
    }
    name WAN-TO-LOCAL {
      default-action "drop"
      rule 10 {
        action "accept"
        description "Allow WireGuard"
      }
    }
  }
  zone WAN {
    default-action "drop"
    member {
      interface "eth3"
    }
    from LAN {
      firewall {
        name "LAN-TO-WAN"
      }
    }
  }
  zone LAN {
    default-action "drop"
    member {
      interface "eth4"
    }
  }
  zone LOCAL {
    local-zone
    default-action "drop"
    from WAN {
      firewall {
        name "WAN-TO-LOCAL"
      }
    }
  }
}
service {
  ssh {
    disable-password-authentication
    listen-address "192.168.1.185"
  }
  https {
    allow-client {
      address "192.168.1.0/24"
    }
  }
}
`)

	zones, _ := ExtractZones(cfg)
	if len(zones) != 3 {
		t.Fatalf("expected 3 zones, got %d", len(zones))
	}
	var wanFound, localFound bool
	for _, z := range zones {
		if z.Name == "WAN" {
			wanFound = true
			if len(z.From) != 1 || z.From[0].FromZone != "LAN" || z.From[0].Action != "mixed" || z.From[0].RuleCount != 1 {
				t.Fatalf("unexpected WAN zone policy: %+v", z)
			}
		}
		if z.Name == "LOCAL" {
			localFound = true
			if !z.LocalZone || len(z.From) != 1 || z.From[0].Action != "mixed" {
				t.Fatalf("unexpected LOCAL zone policy: %+v", z)
			}
		}
	}
	if !wanFound || !localFound {
		t.Fatalf("missing expected zones: %+v", zones)
	}

	checks := AnalyzeSecurity(cfg, true)
	byID := map[string]SecurityCheck{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	for _, id := range []string{"sec-input-fw", "sec-fwd-fw", "sec-state-invalid", "sec-ssh", "sec-https", "sec-telnet", "sec-flowtable"} {
		if c, ok := byID[id]; !ok || c.Status != "Pass" {
			t.Fatalf("expected check %s to Pass, got %+v", id, c)
		}
	}
}

func TestAnalyzeSecurityOpenConfig(t *testing.T) {
	cfg := Parse(`service {
  ssh {
  }
  telnet {
  }
}
`)
	checks := AnalyzeSecurity(cfg, false)
	byID := map[string]SecurityCheck{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	for _, id := range []string{"sec-input-fw", "sec-fwd-fw", "sec-ssh", "sec-telnet"} {
		if c, ok := byID[id]; !ok || c.Status != "Warning" {
			t.Fatalf("expected check %s to Warning, got %+v", id, c)
		}
	}
}

func TestAnalyzeSecurityFlagsIPv6DefaultAcceptBehindIPv4DefaultDrop(t *testing.T) {
	raw := `firewall {
    ipv4 {
        name WAN-LOCAL-V4 {
            default-action drop
        }
    }
    ipv6 {
        name WAN-LOCAL-V6 {
            default-action accept
        }
    }
    zone LOCAL {
        local-zone
        from WAN {
            firewall {
                name WAN-LOCAL-V4
                ipv6-name WAN-LOCAL-V6
            }
        }
    }
    zone WAN {
        interface eth0
    }
}
`
	zones, _ := ExtractZones(Parse(raw))
	var found bool
	for _, z := range zones {
		if z.Name == "LOCAL" {
			for _, fp := range z.From {
				if fp.FromZone == "WAN" {
					found = true
					if fp.Action == "drop" {
						t.Fatalf("zone policy masked IPv6 default-action accept behind IPv4 drop: %+v", fp)
					}
					if fp.IPv4Action != "drop" || fp.IPv6Action != "accept" {
						t.Fatalf("per-family actions = ipv4:%q ipv6:%q, want drop / accept", fp.IPv4Action, fp.IPv6Action)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("missing LOCAL <- WAN zone policy")
	}
}
