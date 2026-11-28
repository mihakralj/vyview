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

func TestRunAllowlistedMissingBinary(t *testing.T) {
	if _, err := runAllowlisted(context.Background(), "/nonexistent/vyview-missing-bin", nil); err == nil {
		t.Fatal("expected error for missing binary")
	}
}
