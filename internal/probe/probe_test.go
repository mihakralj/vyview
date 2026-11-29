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

func TestConntrackTalkerAggregation(t *testing.T) {
	// With nf_conntrack_acct=1: first packets/bytes = orig (TX from src), second = reply (RX to src).
	raw := strings.Join([]string{
		"ipv4 2 tcp 6 300 ESTABLISHED src=192.168.1.10 dst=1.1.1.1 sport=51000 dport=443 packets=10 bytes=1200 src=1.1.1.1 dst=203.0.113.5 sport=443 dport=51000 packets=25 bytes=32000 [ASSURED] [HW_OFFLOAD] mark=0 use=2",
		"ipv4 2 udp 17 30 src=192.168.1.10 dst=192.168.1.1 sport=53000 dport=53 packets=2 bytes=140 src=192.168.1.1 dst=192.168.1.10 sport=53 dport=53000 packets=2 bytes=260 [ASSURED] mark=0 use=2",
		"ipv4 2 tcp 6 300 ESTABLISHED src=192.168.1.20 dst=9.9.9.9 sport=42000 dport=443 packets=5 bytes=500 src=9.9.9.9 dst=203.0.113.5 sport=443 dport=42000 packets=6 bytes=1500 [ASSURED] mark=0 use=2",
		"ipv4 2 udp 17 20 src=127.0.0.1 dst=127.0.0.1 sport=1234 dport=53 packets=1 bytes=60 [UNREPLIED] src=127.0.0.1 dst=127.0.0.1 sport=53 dport=1234 packets=0 bytes=0 mark=0 use=2",
	}, "\n")

	ct := ParseConntrack(strings.NewReader(raw), 10)
	if !ct.AcctEnabled {
		t.Fatal("expected AcctEnabled=true")
	}
	if len(ct.Talkers) != 2 {
		t.Fatalf("expected 2 unicast talkers (loopback excluded), got %+v", ct.Talkers)
	}
	top := ct.Talkers[0]
	if top.IP != "192.168.1.10" || top.Flows != 2 || top.OffloadedFlows != 1 || top.TxBytes != 1340 || top.RxBytes != 32260 {
		t.Fatalf("unexpected top talker: %+v", top)
	}
	if top.Protocols != "TCP, UDP" {
		t.Fatalf("expected sorted protocols 'TCP, UDP', got %q", top.Protocols)
	}
	if ct.Talkers[1].IP != "192.168.1.20" || ct.Talkers[1].RxBytes != 1500 || ct.Talkers[1].TxBytes != 500 {
		t.Fatalf("unexpected second talker: %+v", ct.Talkers[1])
	}
}

func TestDataplaneParsers(t *testing.T) {
	infoJSON := []byte(`{"info":{"driver-version":"ask 2.1.0","ucode-family":210,"ucode-major":10,"ucode-minor":1,"ucode-patch":0,"capabilities":95,"num-fman":1,"num-flows":124,"max-flows":262144,"policy-epoch":46,"unresolved-flows":2,"fallback":{"admission-gate":5,"policy-fenced":1,"unsupported-proto":3,"unsupported-action":0,"neigh-unresolved":2,"port-unengaged":0,"max-flows":0,"hw-error":0}}}`)
	info := ParseASK2InfoJSON(infoJSON)
	if info == nil || info.DriverVersion != "ask 2.1.0" || info.UcodeVersion != "210.10.1.0" || info.NumFlows != 124 || info.Fallbacks.AdmissionGate != 5 || info.Fallbacks.UnsupportedProto != 3 {
		t.Fatalf("unexpected ASK2 info: %+v", info)
	}

	muramJSON := []byte(`{"muram":{"total-bytes":86016,"free-bytes":26996,"flow-table-bytes":59020}}`)
	tot, free, flowB, ok := ParseASK2MURAMJSON(muramJSON)
	if !ok || tot != 86016 || free != 26996 || flowB != 59020 {
		t.Fatalf("unexpected MURAM parse: ok=%v tot=%d free=%d flow=%d", ok, tot, free, flowB)
	}

	ethS := "NIC statistics:\n bpool [CPU 0]: 1121\n bpool [CPU 1]: 1280\n bpool [TOTAL]: 4961\n rx dma error: 0\n rx frame physical error: 1\n congestion time (ms): 12\n entered congestion: 2\n congested (0/1): 0\n"
	ps, ok := ParseEthtoolDPAAStats("eth3", ethS)
	if !ok || ps.BPoolTotal != 4961 || len(ps.BPoolPerCPU) != 2 || ps.EnteredCongestion != 2 || ps.RxPhysErr != 1 {
		t.Fatalf("unexpected DPAA port stats: ok=%v %+v", ok, ps)
	}

	wgfp := ParseWGFPStats("touch=2 pool_failed=0 xmit_ok=420 xmit_fail=1 rx_ern=0 threaded=1 tx_batch=32")
	if wgfp == nil || wgfp.XmitOK != 420 || wgfp.XmitFail != 1 || !wgfp.Threaded || wgfp.TxBatch != 32 {
		t.Fatalf("unexpected WGFP stats: %+v", wgfp)
	}

	caam := ParseProcCryptoCAAM("driver : pkcs1(rsa-caam,sha256)\ndriver : authenc-hmac-sha256-cbc-aes-caam-qi\n")
	if caam == nil || !caam.Available || caam.DriverCount != 2 || caam.QICount != 1 {
		t.Fatalf("unexpected CAAM info: %+v", caam)
	}
}
