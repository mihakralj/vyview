package demo

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOverviewFixtureEvidence(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scenario, verdict string
		events            int
	}{{"warning", "Degraded", 5}, {"normal", "Healthy", 5}, {"unavailable", "Unknown", 0}} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/?scenario="+tc.scenario, nil))
		body := rec.Body.String()
		if !strings.Contains(body, `<strong class="verdict-state">`+tc.verdict+`</strong>`) ||
			strings.Count(body, `class="overview-event"`) != tc.events {
			t.Errorf("%s: expected %s and %d dated events", tc.scenario, tc.verdict, tc.events)
		}
	}
}
