package aidiag

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	anyllm "github.com/mozilla-ai/any-llm-go"
)

func completionParams() anyllm.CompletionParams {
	maxTokens := 4096
	return anyllm.CompletionParams{
		Model: "text-model", MaxTokens: &maxTokens,
		Messages: []anyllm.Message{{Role: anyllm.RoleUser, Content: "Review synthetic evidence."}},
	}
}

func TestKeylessCustomAndNoPaidRetries(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "environment-secret")
	t.Setenv("OPENAI_ORG_ID", "private-organization")
	t.Setenv("OPENAI_PROJECT_ID", "private-project")
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		for _, header := range []string{"Authorization", "OpenAI-Organization", "OpenAI-Project"} {
			if r.Header.Get(header) != "" {
				t.Errorf("keyless custom endpoint received environment header %s", header)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":{"message":"secret-sentinel","type":"rate_limit_error"}}`)
	}))
	defer mock.Close()
	c := Connection{Provider: "custom", Endpoint: mock.URL}
	provider, err := c.provider()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = provider.Completion(ctx, completionParams())
	if err == nil || calls.Load() != 1 {
		t.Fatalf("billable request retried: calls=%d err=%v", calls.Load(), err)
	}
}

func TestCompletionCancellation(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(5 * time.Second):
			t.Error("provider request did not cancel")
		}
	}))
	defer mock.Close()
	c := Connection{Provider: "custom", Endpoint: mock.URL}
	provider, err := c.provider()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := provider.Completion(ctx, completionParams())
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("completion did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled completion succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("completion did not return after cancellation")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("upstream request context was not cancelled")
	}
}

func TestResolveNormalizesUppercaseScheme(t *testing.T) {
	c, err := (Connection{Provider: "custom", Endpoint: "HTTPS://Example.Invalid/v1/"}).resolve()
	if err != nil {
		t.Fatalf("uppercase HTTPS scheme rejected: %v", err)
	}
	if !strings.HasPrefix(c.Endpoint, "https://") {
		t.Fatalf("endpoint scheme not normalized: %q", c.Endpoint)
	}
}

func TestOutboundDialBlocksLinkLocalMetadata(t *testing.T) {
	for _, addr := range []string{"169.254.169.254:80", "[fe80::1]:443", "0.0.0.0:80"} {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		conn, err := outboundTransport.DialContext(ctx, "tcp", addr)
		cancel()
		if conn != nil {
			_ = conn.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Fatalf("DialContext(%q) = err %v, want blocked error", addr, err)
		}
	}
}
