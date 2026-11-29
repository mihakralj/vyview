package clients

import (
	"testing"
	"testing/fstest"

	"github.com/mihakralj/vyview/internal/vyosconfig"
)

func TestResolveHostsKeaAndStaticMapping(t *testing.T) {
	fsys := fstest.MapFS{
		"etc/hosts": {Data: []byte("127.0.0.1 localhost\n192.168.1.1 gateway.internal\n192.168.1.50 nas\n")},
		"run/kea/dhcp4-leases.csv": {Data: []byte(
			"address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state\n" +
				"192.168.1.101,aa:bb:cc:dd:ee:01,,3600,4102444800,1,0,0,macbook-pro,0\n" +
				"192.168.1.102,aa:bb:cc:dd:ee:02,,3600,1000,1,0,0,expired-host,0\n",
		)},
	}
	cfgRaw := `service {
  dhcp-server {
    shared-network-name LAN {
      subnet 192.168.1.0/24 {
        static-mapping printer {
          ip-address "192.168.1.60"
          mac-address "11:22:33:44:55:66"
        }
      }
    }
  }
}
`
	cfgRoot := vyosconfig.Parse(cfgRaw)
	nm := Resolve(fsys, cfgRoot)

	if h, src := nm.Lookup("192.168.1.1", ""); h != "gateway.internal" || src != "/etc/hosts" {
		t.Fatalf("expected /etc/hosts gateway.internal, got %q (%q)", h, src)
	}
	if h, src := nm.Lookup("192.168.1.101", ""); h != "macbook-pro" || src != "Kea DHCP" {
		t.Fatalf("expected Kea DHCP macbook-pro, got %q (%q)", h, src)
	}
	if h, _ := nm.Lookup("192.168.1.102", ""); h != "" {
		t.Fatalf("expected expired Kea lease to be ignored, got %q", h)
	}
	if h, src := nm.Lookup("", "11:22:33:44:55:66"); h != "printer" || src != "Static DHCP" {
		t.Fatalf("expected MAC lookup printer, got %q (%q)", h, src)
	}
}
