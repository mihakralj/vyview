package sse

import "testing"

func TestHubBroadcastAndNonBlocking(t *testing.T) {
	hub := NewHub()
	ch1, unsub1 := hub.Subscribe()
	_, unsub2 := hub.Subscribe()
	defer unsub2()

	if hub.Count() != 2 {
		t.Fatalf("expected 2 subscribers, got %d", hub.Count())
	}

	// Notify multiple times without draining ch2 to confirm non-blocking drop.
	for i := 0; i < 10; i++ {
		hub.Notify()
	}
	select {
	case <-ch1:
	default:
		t.Fatal("expected ch1 notification")
	}

	unsub1()
	if hub.Count() != 1 {
		t.Fatalf("expected 1 subscriber after unsub, got %d", hub.Count())
	}
}
