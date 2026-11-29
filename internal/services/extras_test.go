package services

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

func TestCollectDHCPPoolsVRRPIPsecAndContainers(t *testing.T) {
	cfg := vyosconfig.Parse(`service {
  dhcp-server {
    shared-network-name LAN {
      subnet 192.168.10.0/24 {
        range 0 {
          start "192.168.10.100"
          stop "192.168.10.199"
        }
      }
    }
  }
}
container {
  name pihole {
    image "pihole/pihole:latest"
    network "lan-net"
  }
}
high-availability {
  vrrp {
    group LAN-GW {
      interface "eth4"
      vrid "10"
      priority "200"
      address "192.168.10.1/24"
    }
  }
}
vpn {
  ipsec {
    site-to-site {
      peer 198.51.100.10 {
        authentication {
          mode "pre-shared-secret"
          pre-shared-secret "TOP-SECRET"
        }
        local-address "203.0.113.5"
        vti {
          bind "vti0"
        }
      }
    }
  }
}
`)

	fsys := fstest.MapFS{
		"run/kea/dhcp4-leases.csv": {Data: []byte(
			"address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state\n" +
				"192.168.10.101,aa:bb:cc:dd:ee:01,,3600,4102444800,1,0,0,laptop,0\n" +
				"192.168.10.102,aa:bb:cc:dd:ee:02,,3600,4102444800,1,0,0,phone,0\n" +
				"192.168.10.103,aa:bb:cc:dd:ee:03,,3600,1000,1,0,0,expired,0\n",
		)},
	}

	pools := CollectDHCPPools(fsys, cfg, 2000000000)
	if len(pools) != 1 || pools[0].Network != "LAN" || pools[0].Capacity != 100 || pools[0].ActiveLeases != 2 {
		t.Fatalf("unexpected DHCP pools: %+v", pools)
	}

	ifaces := []collect.Interface{
		{Name: "eth4", Kind: "Ethernet", LinkUp: true, Addresses: []collect.Address{{CIDR: "192.168.10.1/24", Scope: "IPv4"}}},
		{Name: "vti0", Kind: "IPsec", LinkUp: true},
	}

	vrrp := CollectVRRP(cfg, ifaces)
	if len(vrrp) != 1 || vrrp[0].Name != "LAN-GW" || vrrp[0].State != "MASTER" || vrrp[0].VRID != "10" {
		t.Fatalf("unexpected VRRP groups: %+v", vrrp)
	}

	peers := CollectIPsec(cfg, ifaces)
	if len(peers) != 1 || peers[0].Name != "198.51.100.10" || peers[0].State != "Up" || peers[0].BindIface != "vti0" {
		t.Fatalf("unexpected IPsec peers: %+v", peers)
	}

	// Config fallback when podman.sock does not exist.
	cfgConts := CollectContainers(context.Background(), "/nonexistent/podman.sock", cfg)
	if len(cfgConts) != 1 || cfgConts[0].Name != "pihole" || cfgConts[0].Source != "config.boot" {
		t.Fatalf("unexpected fallback containers: %+v", cfgConts)
	}

	// Live podman.sock mock round-trip.
	dir, err := os.MkdirTemp("", "vypod-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "pod.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"Names":["/adguard"],"Image":"adguard/adguardhome:latest","State":"running","Status":"Up 4 days","Networks":["lan"]}]`))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	liveConts := CollectContainers(context.Background(), sock, cfg)
	if len(liveConts) != 1 || liveConts[0].Name != "adguard" || liveConts[0].State != "running" || liveConts[0].Source != "podman.sock" {
		t.Fatalf("unexpected live podman containers: %+v", liveConts)
	}
}
