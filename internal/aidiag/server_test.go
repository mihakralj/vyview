package aidiag

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConnectionResolution(t *testing.T) {
	for _, tc := range []struct {
		connection Connection
		provider   string
	}{
		{Connection{Provider: "auto", Key: "sk-ant-test"}, "anthropic"},
		{Connection{Provider: "auto", Key: "sk-or-v1-test"}, "openrouter"},
		{Connection{Provider: "auto", Key: "sk-proj-test"}, "openai"},
		{Connection{Provider: "auto", Key: "AIza-test"}, "gemini"},
		{Connection{Provider: "auto", Key: "sk-ambiguous"}, ""},
		{Connection{Provider: "openai", Key: "sk-ant-test"}, ""},
		{Connection{Provider: "custom", Endpoint: "http://127.0.0.1:11434/v1/"}, "custom"},
		{Connection{Provider: "custom", Endpoint: "http://private-server.example/v1"}, "custom"},
		{Connection{Provider: "custom", Endpoint: "file:///etc/passwd"}, ""},
		{Connection{Provider: "custom", Endpoint: "https://user:pass@example.com/v1"}, ""},
		{Connection{Provider: "custom", Endpoint: "https://example.com/v1?key=test"}, ""},
		{Connection{Provider: "custom", Endpoint: "https://example.com/%2e%2e/v1"}, ""},
	} {
		c, err := tc.connection.resolve()
		if tc.provider == "" {
			if err == nil {
				t.Errorf("expected invalid connection %q to fail", tc.connection.Provider)
			}
		} else if err != nil || c.Provider != tc.provider {
			t.Errorf("resolve %q: provider=%q err=%v", tc.connection.Provider, c.Provider, err)
		}
	}
}

func aiRequest(t *testing.T, handler http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://dashboard"+path, strings.NewReader(string(raw)))
	req.Header.Set("Origin", "http://dashboard")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vyview-AI", "1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func contextToken(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "http://dashboard/api/ai/context", nil))
	var data struct {
		Token   string          `json:"token"`
		Context json.RawMessage `json:"context"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &data) != nil || data.Token == "" {
		t.Fatalf("context response: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("context must not be cached")
	}
	return data.Token, string(data.Context)
}

func TestModelDiscoveryAndExactPreviewReview(t *testing.T) {
	var calls atomic.Int32
	var captured string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing explicit request key")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"model-b"},{"id":"model-a"},{"id":"model-a"}]}`)
		case "/v1/chat/completions":
			var body struct {
				Messages  []struct{ Role, Content string }
				MaxTokens int `json:"max_tokens"`
				Tools     json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.Messages) != 3 || body.MaxTokens != 4096 || body.Tools != nil {
				t.Errorf("unexpected completion shape: %+v", body)
			} else {
				captured = body.Messages[1].Content
				if body.Messages[2].Content != "Review health." || strings.Contains(captured, "test-key") {
					t.Error("prompt changed or key leaked into model input")
				}
			}
			fmt.Fprint(w, `{"id":"review","choices":[{"index":0,"message":{"role":"assistant","content":"Evidence-based advice."},"finish_reason":"stop"}]}`)
		default:
			t.Errorf("unexpected provider route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer mock.Close()
	cpu := 12.0
	handler, err := NewHandler(func(context.Context) (Snapshot, error) {
		return Snapshot{Source: "demo", CapturedAt: time.Unix(100, 0), CPUPercent: &cpu}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := Connection{Provider: "custom", Endpoint: mock.URL + "/v1", Key: "test-key"}
	rec := aiRequest(t, handler, "/api/ai/models", request{Connection: c})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"models":["model-a","model-b"]`) {
		t.Fatalf("models: %d %s", rec.Code, rec.Body.String())
	}
	token, preview := contextToken(t, handler)
	cpu = 99
	input := request{Connection: c, Model: "model-a", Prompt: "Review health.", ContextToken: token + "invalid"}
	rec = aiRequest(t, handler, "/api/ai/review", input)
	if rec.Code != 400 || calls.Load() != 1 {
		t.Fatal("modified context must not reach the provider")
	}
	input.ContextToken = token
	rec = aiRequest(t, handler, "/api/ai/review", input)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Evidence-based advice.") {
		t.Fatalf("review: %d %s", rec.Code, rec.Body.String())
	}
	if captured != "Diagnostic snapshot (JSON):\n"+preview || calls.Load() != 2 {
		t.Fatalf("review did not send the exact preview once: %q", captured)
	}
}

func TestOriginRedirectAndSecretBoundaries(t *testing.T) {
	var leaked atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	handler, err := NewHandler(func(context.Context) (Snapshot, error) { return Snapshot{Source: "demo"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"", "http://other-site", "null"} {
		req := httptest.NewRequest("POST", "http://dashboard/api/ai/models", strings.NewReader(`{}`))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Vyview-AI", "1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("origin %q: got %d", origin, rec.Code)
		}
	}
	rec := aiRequest(t, handler, "/api/ai/models", request{Connection: Connection{Provider: "custom", Endpoint: redirect.URL, Key: "secret-sentinel"}})
	if rec.Code != 502 || leaked.Load() != 0 || strings.Contains(rec.Body.String(), "secret-sentinel") {
		t.Fatal("redirect forwarded credentials or error exposed them")
	}
}

func TestAnthropicDiscoveryAndCompletion(t *testing.T) {
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "environment-secret")
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Api-Key") != "test-key" || r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") == "" {
			t.Error("Anthropic credentials were not isolated from the environment")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			if r.URL.Query().Get("after_id") == "" {
				fmt.Fprint(w, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"claude-a"}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"claude-b"}],"has_more":false}`)
			}
		case "/v1/messages":
			fmt.Fprint(w, `{"id":"review","type":"message","role":"assistant","model":"claude-a","content":[{"type":"text","text":"Advisory only."}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
		default:
			t.Errorf("unexpected Anthropic path %s", r.URL.Path)
		}
	}))
	defer mock.Close()
	c := Connection{Provider: "anthropic", Endpoint: mock.URL, Key: "test-key"}
	models, err := c.models(t.Context())
	if err != nil || len(models) != 2 {
		t.Fatalf("Anthropic discovery: %v %v", models, err)
	}
	p, err := c.provider()
	if err != nil {
		t.Fatal(err)
	}
	answer, err := p.Completion(t.Context(), completionParams())
	if err != nil || len(answer.Choices) == 0 || answer.Choices[0].Message.ContentString() != "Advisory only." || calls.Load() != 3 {
		t.Fatalf("Anthropic completion: %v %v", answer, err)
	}
}
