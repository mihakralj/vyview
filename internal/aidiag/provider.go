package aidiag

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	anyllm "github.com/mozilla-ai/any-llm-go"
	"github.com/mozilla-ai/any-llm-go/providers/anthropic"
	"github.com/mozilla-ai/any-llm-go/providers/openai"
	oaisdk "github.com/openai/openai-go"
	"github.com/openai/openai-go/packages/param"
)

type Connection struct {
	Provider string `json:"provider"`
	Endpoint string `json:"endpoint"`
	Key      string `json:"key"`
}

var endpoints = map[string]string{
	"openai":     "https://api.openai.com/v1",
	"anthropic":  "https://api.anthropic.com",
	"gemini":     "https://generativelanguage.googleapis.com/v1beta/openai",
	"openrouter": "https://openrouter.ai/api/v1",
	"groq":       "https://api.groq.com/openai/v1",
	"deepseek":   "https://api.deepseek.com/v1",
	"mistral":    "https://api.mistral.ai/v1",
}

func detectProvider(key string) string {
	for _, prefix := range []struct{ prefix, provider string }{
		{"sk-ant-", "anthropic"}, {"sk-or-v1-", "openrouter"},
		{"sk-proj-", "openai"}, {"sk-svcacct-", "openai"},
		{"AIza", "gemini"}, {"gsk_", "groq"},
	} {
		if strings.HasPrefix(key, prefix.prefix) {
			return prefix.provider
		}
	}
	return ""
}

func (c Connection) resolve() (Connection, error) {
	c.Key = strings.TrimSpace(c.Key)
	if len(c.Key) > 1024 || strings.ContainsFunc(c.Key, unicode.IsControl) {
		return c, errors.New("API key is invalid or too long.")
	}
	detected := detectProvider(c.Key)
	if c.Provider == "" || c.Provider == "auto" {
		if detected == "" {
			return c, errors.New("This key does not identify a provider. Select a provider or a custom endpoint.")
		}
		c.Provider = detected
	}
	if c.Provider != "custom" {
		base, ok := endpoints[c.Provider]
		if !ok {
			return c, errors.New("Select a supported provider or a custom OpenAI-compatible endpoint.")
		}
		if c.Key == "" {
			return c, errors.New("Enter an API key before checking this provider.")
		}
		if detected != "" && detected != c.Provider {
			return c, errors.New("The key prefix belongs to a different provider. Correct the selection before sending it.")
		}
		c.Endpoint = base
	}
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	u, err := url.Parse(c.Endpoint)
	scheme := ""
	if u != nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || len(c.Endpoint) > 2048 || u == nil || u.Hostname() == "" ||
		(scheme != "https" && scheme != "http") || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		strings.Contains(u.Path, "..") || strings.ContainsAny(u.Path, "\\ \t\r\n") {
		return c, errors.New("Use an HTTP(S) API base URL without credentials, query parameters, fragments or encoded paths.")
	}
	u.Scheme = scheme
	c.Endpoint = strings.TrimRight(u.String(), "/")
	return c, nil
}

func (c Connection) modelURL() string {
	if c.Provider == "anthropic" {
		return c.Endpoint + "/v1/models"
	}
	return c.Endpoint + "/models"
}

func (c Connection) completionURL() string {
	if c.Provider == "anthropic" {
		return c.Endpoint + "/v1/messages"
	}
	return c.Endpoint + "/chat/completions"
}

func checkOutboundAddr(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errors.New("AI endpoint address is blocked")
	}
	addr := ap.Addr().Unmap()
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return errors.New("AI endpoint address is blocked")
	}
	return nil
}

var outboundTransport = &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: checkOutboundAddr}).DialContext,
	TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 90 * time.Second,
	IdleConnTimeout: 30 * time.Second, MaxIdleConns: 4, MaxIdleConnsPerHost: 2,
}

type providerTransport struct {
	connection Connection
	sent       atomic.Bool
}

type boundedBody struct {
	io.Reader
	io.Closer
}

func (t *providerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target := *req.URL
	target.RawQuery = ""
	if (req.Method != http.MethodGet || target.String() != t.connection.modelURL()) &&
		(req.Method != http.MethodPost || target.String() != t.connection.completionURL()) {
		return nil, errors.New("provider attempted an unexpected API destination")
	}
	// SDK retries must never duplicate a potentially billable completion.
	if req.Method == http.MethodPost && t.sent.Swap(true) {
		return nil, errors.New("automatic completion retries are disabled")
	}
	clone := req.Clone(req.Context())
	for _, h := range []string{"Authorization", "X-Api-Key", "OpenAI-Organization", "OpenAI-Project"} {
		clone.Header.Del(h)
	}
	if t.connection.Key != "" {
		if t.connection.Provider == "anthropic" {
			clone.Header.Set("X-Api-Key", t.connection.Key)
			clone.Header.Set("Anthropic-Version", "2023-06-01")
		} else {
			clone.Header.Set("Authorization", "Bearer "+t.connection.Key)
		}
	}
	resp, err := outboundTransport.RoundTrip(clone)
	if err == nil {
		resp.Body = boundedBody{io.LimitReader(resp.Body, 2<<20), resp.Body}
	}
	return resp, err
}

func (c Connection) client() *http.Client {
	return &http.Client{
		Transport: &providerTransport{connection: c},
		Timeout:   120 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("AI endpoint redirects are not allowed")
		},
	}
}

func validModel(id string) bool {
	return id != "" && len(id) <= 200 && !strings.ContainsFunc(id, unicode.IsSpace) && !strings.ContainsFunc(id, unicode.IsControl)
}

// The common catalogue format also covers Anthropic, whose any-llm adapter
// supports completions but not model discovery.
func (c Connection) models(ctx context.Context) ([]string, error) {
	client := c.client()
	next := c.modelURL()
	var models []string
	for page := 0; page < 20; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		var catalog struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			switch resp.StatusCode {
			case 401, 403:
				return nil, anyllm.ErrAuthentication
			case 429:
				return nil, anyllm.ErrRateLimit
			default:
				return nil, errors.New("model catalogue request failed")
			}
		}
		err = json.NewDecoder(resp.Body).Decode(&catalog)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, model := range catalog.Data {
			if !validModel(model.ID) {
				return nil, errors.New("model catalogue contains an invalid identifier")
			}
			models = append(models, model.ID)
		}
		if len(models) > 2000 {
			return nil, errors.New("model catalogue exceeds the supported limit")
		}
		if !catalog.HasMore {
			if len(models) == 0 {
				return nil, errors.New("endpoint returned no models")
			}
			slices.Sort(models)
			return slices.Compact(models), nil
		}
		if !validModel(catalog.LastID) {
			return nil, errors.New("model catalogue has no pagination cursor")
		}
		next = c.modelURL() + "?after_id=" + url.QueryEscape(catalog.LastID)
	}
	return nil, errors.New("model catalogue has too many pages")
}

func (c Connection) provider() (anyllm.Provider, error) {
	opts := []anyllm.Option{anyllm.WithBaseURL(c.Endpoint), anyllm.WithHTTPClient(c.client())}
	if c.Key != "" {
		opts = append(opts, anyllm.WithAPIKey(c.Key))
	}
	if c.Provider == "anthropic" {
		return anthropic.New(opts...)
	}
	compat := openai.CompatibleConfig{Name: c.Provider, RequireBaseURL: true}
	if c.Provider != "openai" {
		compat.ChatCompletionRequestTransform = func(req *oaisdk.ChatCompletionNewParams) {
			req.MaxTokens = req.MaxCompletionTokens
			req.MaxCompletionTokens = param.Opt[int64]{}
		}
	}
	return openai.NewCompatible(compat, opts...)
}
