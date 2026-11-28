package routing

import "testing"

func TestParseFRRRoutesAndBGP(t *testing.T) {
	routeJSON := []byte(`{
		"0.0.0.0/0": [{
			"protocol": "static", "selected": true, "installed": true, "distance": 210, "metric": 0,
			"vrfName": "default", "uptime": "1d00h50m", "prefix": "0.0.0.0/0",
			"nexthops": [{"ip": "192.168.1.1", "interfaceName": "eth0", "active": true}]
		}],
		"10.99.20.0/24": [{
			"protocol": "connected", "selected": true, "installed": true,
			"vrfName": "default", "prefix": "10.99.20.0/24",
			"nexthops": [{"interfaceName": "eth4.20", "directlyConnected": true, "active": true}]
		}]
	}`)
	routes := ParseRoutesJSON(routeJSON, 4)
	if len(routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(routes))
	}
	if routes[0].Prefix != "0.0.0.0/0" || routes[0].NextHop != "192.168.1.1" || routes[0].Interface != "eth0" || routes[0].Protocol != "STATIC" {
		t.Fatalf("unexpected default route: %+v", routes[0])
	}
	if routes[1].NextHop != "On-link" || routes[1].Interface != "eth4.20" {
		t.Fatalf("unexpected connected route: %+v", routes[1])
	}

	bgpJSON := []byte(`{"ipv4Unicast": {"peers": {"198.51.100.9": {"remoteAs": 64512, "state": "Established", "pfxRcd": 42, "peerUptime": "2d03h"}}}}`)
	peers := ParseBGPSummaryJSON(bgpJSON)
	if len(peers) != 1 || peers[0].ASN != "AS64512" || peers[0].State != "Established" || peers[0].Prefixes != 42 {
		t.Fatalf("unexpected BGP peers: %+v", peers)
	}
}
