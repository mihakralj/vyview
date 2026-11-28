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

func TestRunAllowlistedMissingBinary(t *testing.T) {
	if _, err := runAllowlisted(context.Background(), "/nonexistent/vyview-missing-bin", nil); err == nil {
		t.Fatal("expected error for missing binary")
	}
}
