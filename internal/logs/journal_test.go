package logs

import (
	"testing"
	"time"
)

func TestParseJSONLines(t *testing.T) {
	raw := []byte(`{"PRIORITY":"6","__REALTIME_TIMESTAMP":"1795840000000000","SYSLOG_IDENTIFIER":"kernel","MESSAGE":"eth3: Link is Up - 10Gbps/Full"}
{"PRIORITY":"4","__REALTIME_TIMESTAMP":"1795840300000000","_SYSTEMD_UNIT":"kea-dhcp4.service","MESSAGE":"Lease pool 91% allocated"}
{"PRIORITY":"3","__REALTIME_TIMESTAMP":"1795840600000000","SYSLOG_IDENTIFIER":"bgpd","MESSAGE":"Neighbor 198.51.100.9 down"}
`)
	snap := ParseJSONLines(raw, time.Unix(1795840600, 0).UTC())
	if len(snap.Entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(snap.Entries))
	}
	// Newest first
	if snap.Entries[0].Severity != "Error" || snap.Entries[0].Unit != "bgpd" || snap.Entries[0].Related != "/routing" {
		t.Fatalf("unexpected newest entry: %+v", snap.Entries[0])
	}
	if snap.Entries[1].Severity != "Warning" || snap.Entries[1].Unit != "kea-dhcp4" || snap.Entries[1].Related != "/services" {
		t.Fatalf("unexpected second entry: %+v", snap.Entries[1])
	}
	if snap.Entries[2].Severity != "Info" || snap.Entries[2].Related != "/interfaces" {
		t.Fatalf("unexpected oldest entry: %+v", snap.Entries[2])
	}
	if snap.ErrWarn != 2 {
		t.Fatalf("expected 2 warn/err entries, got %d", snap.ErrWarn)
	}
	sum := 0
	for _, b := range snap.Buckets {
		sum += b
	}
	if len(snap.Buckets) != 7 || sum != 3 {
		t.Fatalf("unexpected buckets: %v", snap.Buckets)
	}
}
