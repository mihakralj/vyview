package vyosconfig

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"testing/fstest"
)

func gzipBytes(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseRedactionFlattenAndDiff(t *testing.T) {
	prior := `
interfaces {
    ethernet eth0 {
        address "dhcp"
        description "Old MGMT"
    }
    wireguard wg0 {
        private-key "SUPER-OLD-WG-KEY"
    }
    pppoe pppoe10 {
        authentication {
            password "OLD-PPPOE-PASS"
        }
    }
}
service {
    https {
        api {
            keys {
                id vyview {
                    key "OLD-API-SECRET"
                }
            }
        }
    }
    snmp {
        community "public-secret" {
            authorization "ro"
        }
    }
}
container {
    name app {
        environment API_TOKEN {
            value "tok-12345"
        }
    }
}
system {
    login {
        user vyos {
            authentication {
                encrypted-password "$6$oldhash"
            }
        }
    }
}
`
	active := strings.ReplaceAll(prior, "Old MGMT", "New MGMT")
	active = strings.ReplaceAll(active, "OLD-PPPOE-PASS", "NEW-PPPOE-PASS")

	rootFS := fstest.MapFS{
		"config/config.boot":          {Data: []byte(active)},
		"config/archive/commits":      {Data: []byte("|1795752057|vyos|cli|Update MGMT & PPPoE|\n|1795751707|root|vyos-boot-config-loader|commit|\n")},
		"config/archive/config.boot.1.gz": {Data: gzipBytes(t, prior)},
	}

	snap, err := LoadFromFS(rootFS, -1)
	if err != nil {
		t.Fatal(err)
	}

	// Verify ZERO plaintext secrets leak anywhere in SetBlock or Diff!
	for _, secret := range []string{"SUPER-OLD-WG-KEY", "OLD-PPPOE-PASS", "NEW-PPPOE-PASS", "OLD-API-SECRET", "public-secret", "tok-12345", "$6$oldhash"} {
		if strings.Contains(snap.SetBlock, secret) {
			t.Fatalf("secret %q leaked into SetBlock!", secret)
		}
		for _, d := range snap.Diff {
			if strings.Contains(d.Before, secret) || strings.Contains(d.After, secret) || strings.Contains(d.Path, secret) {
				t.Fatalf("secret %q leaked into Diff entry %+v!", secret, d)
			}
		}
	}

	if !strings.Contains(snap.SetBlock, "set interfaces ethernet eth0 description 'New MGMT'") {
		t.Fatalf("missing expected non-secret set command in:\n%s", snap.SetBlock)
	}
	if !strings.Contains(snap.SetBlock, "set interfaces wireguard wg0 private-key '[REDACTED]'") {
		t.Fatalf("missing redacted wireguard key in:\n%s", snap.SetBlock)
	}

	if len(snap.Commits) != 2 || snap.Commits[0].User != "vyos" || snap.Commits[0].Source != "CLI" || snap.Commits[1].Source != "Boot" {
		t.Fatalf("unexpected commits: %+v", snap.Commits)
	}
	if snap.CompareRev != 1 {
		t.Fatalf("expected default compare rev 1, got %d", snap.CompareRev)
	}

	// Expect exactly 2 diff entries: description changed + PPPoE password changed (HMAC-detected!)
	if len(snap.Diff) != 2 {
		t.Fatalf("expected 2 diff entries, got %d: %+v", len(snap.Diff), snap.Diff)
	}
	var sawDesc, sawSecret bool
	for _, d := range snap.Diff {
		if strings.Contains(d.Path, "description") && d.Before == "Old MGMT" && d.After == "New MGMT" {
			sawDesc = true
		}
		if strings.Contains(d.Path, "password") && d.Redacted && d.Before == RedactedValue && d.After == ChangedSecret {
			sawSecret = true
		}
	}
	if !sawDesc || !sawSecret {
		t.Fatalf("expected both description diff and HMAC secret diff, got %+v", snap.Diff)
	}
}
