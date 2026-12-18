package sse

import "sync"

// Hub broadcasts lightweight tick notifications to active SSE clients.
// Each subscriber has a bounded buffered channel; slow clients miss ticks
// rather than blocking the telemetry sampler.
type Hub struct {
	mu     sync.RWMutex
	subs   map[chan struct{}]struct{}
	closed bool
}

func NewHub() *Hub {
	return &Hub{subs: make(map[chan struct{}]struct{})}
}

// Subscribe registers a new SSE listener and returns its notification channel
// along with an unsubscribe function. If the hub has already been closed,
// Subscribe returns a closed channel immediately.
func (h *Hub) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 2)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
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

// Close closes every active subscriber channel so SSE handlers exit immediately
// on shutdown. Safe to call more than once.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	for ch := range h.subs {
		close(ch)
		delete(h.subs, ch)
	}
	h.mu.Unlock()
}

// Count returns the number of active subscribers.
func (h *Hub) Count() int {
	h.mu.RLock()
	n := len(h.subs)
	h.mu.RUnlock()
	return n
}
