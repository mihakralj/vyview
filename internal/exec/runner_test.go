package exec

import (
	"context"
	"strings"
	"testing"
)

func TestRunJournalJSONRejectsInvalidWindow(t *testing.T) {
	if _, err := RunJournalJSON(context.Background(), 10, "; rm -rf /"); err == nil || !strings.Contains(err.Error(), "invalid journal window") {
		t.Fatalf("expected invalid window error, got %v", err)
	}
}

func TestRunVtyshRejectsDisallowedQuery(t *testing.T) {
	if _, err := RunVtyshJSON(context.Background(), "configure terminal"); err == nil || !strings.Contains(err.Error(), "disallowed vtysh query") {
		t.Fatalf("expected disallowed query error, got %v", err)
	}
}

func TestRunEthtoolRejectsUnsafeInterface(t *testing.T) {
	for _, bad := range []string{"", "-v", "eth0;id", "../eth0", "eth0 eth1", "waytoolonginterfacename"} {
		if _, err := RunEthtoolModule(context.Background(), bad); err == nil {
			t.Errorf("expected error for unsafe interface %q", bad)
		}
	}
}

func TestVerifyUnixPasswordRejectsBadInput(t *testing.T) {
	for _, u := range []string{"", "Root", "../etc", "vyos;id", "-flag"} {
		if err := VerifyUnixPassword(context.Background(), u, "secret"); err == nil {
			t.Errorf("expected error for unsafe username %q", u)
		}
	}
	if err := VerifyUnixPassword(context.Background(), "vyos", ""); err == nil {
		t.Error("expected error for empty password")
	}
	if err := VerifyUnixPassword(context.Background(), "vyos", "bad\x00pw"); err == nil {
		t.Error("expected error for null byte in password")
	}
}

func TestRunAllowlistedMissingBinary(t *testing.T) {
	if _, err := runAllowlisted(context.Background(), "/nonexistent/vyview-missing-bin", nil); err == nil {
		t.Fatal("expected error for missing binary")
	}
}
