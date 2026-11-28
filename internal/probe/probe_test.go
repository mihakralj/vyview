package probe

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParsersAndSecretDropping(t *testing.T) {
	nftRaw := []byte(`{"nftables":[
		{"flowtable":{"family":"ip","table":"vyos_filter","name":"VYOS_FLOWTABLE_FT","dev":["eth3","eth4"],"flags":["offload"]}},
		{"rule":{"family":"ip","table":"vyos_filter","chain":"VYOS_FORWARD_filter","handle":10,"comment":"ipv4-FWD-filter-10","expr":[
			{"counter":{"packets":9479,"bytes":37970880}},
			{"flow":{"op":"add","flowtable":"@VYOS_FLOWTABLE_FT"}}
		]}}
	]}`)
	nft := ParseNftJSON(nftRaw)
	if len(nft.Flowtables) != 1 || !nft.Flowtables[0].Offload || len(nft.Flowtables[0].Devices) != 2 {
		t.Fatalf("unexpected flowtables: %+v", nft.Flowtables)
	}
	if len(nft.Rules) != 1 || nft.Rules[0].Packets != 9479 || nft.Rules[0].Verdict != "offload" {
		t.Fatalf("unexpected nft rules: %+v", nft.Rules)
	}

	ctRaw := `ipv4 2 tcp 6 431995 ESTABLISHED src=10.99.20.113 dst=1.1.1.1 sport=52646 dport=443 src=1.1.1.1 dst=10.99.50.16 sport=443 dport=52646 [ASSURED] [HW_OFFLOAD] mark=0 use=2
ipv4 2 udp 17 29 src=192.168.1.165 dst=192.168.1.185 sport=50000 dport=53 [UNREPLIED] src=192.168.1.185 dst=192.168.1.165 sport=53 dport=50000 mark=0 use=2
`
	ct := ParseConntrack(strings.NewReader(ctRaw), 10)
	if ct.Total != 2 || ct.HardwareOffload != 1 || ct.Software != 1 || ct.NATCount != 1 {
		t.Fatalf("unexpected conntrack summary: %+v", ct)
	}
	if ct.Flows[0].Path != "Hardware" || !strings.Contains(ct.Flows[0].NAT, "SNAT") {
		t.Fatalf("unexpected flow 0: %+v", ct.Flows[0])
	}

	tcRaw := []byte(`[{"kind":"noqueue","dev":"lo"},{"kind":"fq_codel","handle":"0:","dev":"eth3","parent":":4","bytes":1024,"packets":10,"drops":2,"overlimits":0,"backlog":0,"qlen":0,"options":{"ecn":true}}]`)
	qdiscs := ParseTCQdiscJSON(tcRaw)
	if len(qdiscs) != 1 || qdiscs[0].Dev != "eth3" || !qdiscs[0].ECN || qdiscs[0].Drops != 2 {
		t.Fatalf("unexpected qdiscs: %+v", qdiscs)
	}

	// Verify WireGuard private key & PSK are NEVER retained or serialized!
	wgDump := "wg0\tSUPER-SECRET-WG-PRIVKEY\tPUBKEY-IFACE\t51820\toff\n" +
		"wg0\tPUBKEY-PEER1\tSUPER-SECRET-PSK\t198.51.100.20:51820\t10.200.0.2/32\t1795840000\t12000\t3400\t25\n"
	wg := ParseWGDump(wgDump, time.Unix(1795840030, 0).UTC())
	wireJSON, _ := json.Marshal(wg)
	if strings.Contains(string(wireJSON), "SUPER-SECRET") {
		t.Fatalf("WireGuard secret leaked into JSON: %s", wireJSON)
	}
	if len(wg.Interfaces) != 1 || wg.Interfaces[0].Peers != 1 || len(wg.Peers) != 1 || wg.Peers[0].HandshakeAgeSec != 30 {
		t.Fatalf("unexpected WG snapshot: %+v", wg)
	}

	modRaw := `	Identifier                                : 0x03 (SFP)
	Connector                                 : 0x21 (Copper pigtail)
	Transceiver type                          : Passive Cable
	Length (Copper)                           : 3m
	Vendor name                               : OEM
	Vendor PN                                 : SFP-H10GB-CU3M
`
	mod := ParseEthtoolModule("eth3", modRaw)
	if mod.Vendor != "OEM" || mod.PartNumber != "SFP-H10GB-CU3M" || mod.Length != "3m" || mod.HasDOM {
		t.Fatalf("unexpected module info: %+v", mod)
	}
}

func TestUnixSocketRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ctFile := filepath.Join(dir, "nf_conntrack")
	if err := os.WriteFile(ctFile, []byte("ipv4 2 tcp 6 100 ESTABLISHED src=10.0.0.2 dst=1.1.1.1 sport=1234 dport=443 src=1.1.1.1 dst=10.0.0.2 sport=443 dport=1234 [ASSURED] [OFFLOAD]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "probe.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := &Server{ConntrackPath: ctFile}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe(ctx, sock) }()

	// Wait briefly for socket creation.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	client := NewClient(sock)
	ct, err := client.Conntrack(ctx, 50)
	if err != nil {
		t.Fatalf("client.Conntrack failed: %v", err)
	}
	if ct.Total != 1 || ct.Offloaded != 1 || ct.Flows[0].Path != "Flowtable" {
		t.Fatalf("unexpected round-trip conntrack: %+v", ct)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("server exited with error: %v", err)
	}
}
