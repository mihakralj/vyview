package sse

import "sync"

// Hub broadcasts lightweight tick notifications to active SSE clients.
// Each subscriber has a bounded buffered channel; slow clients miss ticks
// rather than blocking the telemetry sampler.
type Hub struct {
	mu   sync.RWMutex
	subs map[chan struct{}]struct{}
}

func NewHub() *Hub {
	return &Hub{subs: make(map[chan struct{}]struct{})}
}

// Subscribe registers a new SSE listener and returns its notification channel
// along with an unsubscribe function.
func (h *Hub) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 2)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	unsub := func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
	return ch, unsub
}

// Notify signals all current subscribers without blocking.
func (h *Hub) Notify() {
	h.mu.RLock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	h.mu.RUnlock()
}

// Count returns the number of active subscribers.
func (h *Hub) Count() int {
	h.mu.RLock()
	n := len(h.subs)
	h.mu.RUnlock()
	return n
}
