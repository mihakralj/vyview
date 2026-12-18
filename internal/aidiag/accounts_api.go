package aidiag

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	anyllm "github.com/mozilla-ai/any-llm-go"
)

type accountModel struct {
	ID   string
	Name string
}

var geminiModel = regexp.MustCompile(`^models/[A-Za-z0-9._-]{1,180}$`)

func (a *Accounts) apiRequest(ctx context.Context, use accountUse, method, target string, body any) (*http.Response, error) {
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	var req *http.Request
	var err error
	if reader != nil {
		req, err = http.NewRequestWithContext(ctx, method, target, reader)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, target, nil)
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+use.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if use.provider == ProviderGemini {
		req.Header.Set("X-Goog-User-Project", a.cfg.Gemini.Project)
	}
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case 401:
			return nil, anyllm.ErrAuthentication
		case 403:
			return nil, errAccountForbidden
		case 429:
			return nil, anyllm.ErrRateLimit
		case 400, 404:
			return nil, anyllm.ErrInvalidRequest
		}
		return nil, errors.New("provider request failed")
	}
	return resp, nil
}

var errAccountForbidden = errors.New("account not permitted")

func (a *Accounts) models(ctx context.Context, use accountUse) ([]accountModel, error) {
	var models []accountModel
	if use.provider == ProviderChatGPT {
		resp, err := a.apiRequest(ctx, use, http.MethodGet, a.cfg.OpenAI.API+"/models", nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		var catalog struct {
			Models []struct {
				Slug        string `json:"slug"`
				DisplayName string `json:"display_name"`
				Visibility  string `json:"visibility"`
			} `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
			return nil, err
		}
		for _, m := range catalog.Models {
			if m.Visibility != "list" {
				continue
			}
			if !validModel(m.Slug) {
				return nil, errors.New("model catalogue contains an invalid identifier")
			}
			models = append(models, accountModel{ID: m.Slug, Name: displayName(m.DisplayName, m.Slug)})
		}
		if len(models) > 2000 {
			return nil, errors.New("model catalogue exceeds the supported limit")
		}
		return models, nil
	}
	pageToken := ""
	for page := 0; page < 20; page++ {
		target := a.cfg.Google.API + "/models?pageSize=1000"
		if pageToken != "" {
			target += "&pageToken=" + url.QueryEscape(pageToken)
		}
		resp, err := a.apiRequest(ctx, use, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		var catalog struct {
			Models []struct {
				Name        string   `json:"name"`
				DisplayName string   `json:"displayName"`
				Methods     []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		err = json.NewDecoder(resp.Body).Decode(&catalog)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, m := range catalog.Models {
			if !slices.Contains(m.Methods, "generateContent") {
				continue
			}
			if !geminiModel.MatchString(m.Name) {
				return nil, errors.New("model catalogue contains an invalid identifier")
			}
			models = append(models, accountModel{ID: m.Name, Name: displayName(m.DisplayName, strings.TrimPrefix(m.Name, "models/"))})
		}
		if len(models) > 2000 {
			return nil, errors.New("model catalogue exceeds the supported limit")
		}
		if catalog.NextPageToken == "" {
			return models, nil
		}
		if len(catalog.NextPageToken) > 1024 {
			return nil, errors.New("model catalogue has an invalid page token")
		}
		pageToken = catalog.NextPageToken
	}
	return nil, errors.New("model catalogue has too many pages")
}

func displayName(name, id string) string {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 }) {
		return id
	}
	return name
}

type accountAnswer struct {
	text      string
	truncated bool
}

var (
	errPlanLimit       = errors.New("ChatGPT plan usage limit reached")
	errPlanUnavailable = errors.New("ChatGPT plan usage unavailable")
)

func (a *Accounts) review(ctx context.Context, use accountUse, model string, snapshot []byte, prompt string) (accountAnswer, error) {
	evidence := "Diagnostic snapshot (JSON):\n" + string(snapshot)
	if use.provider == ProviderGemini {
		if !geminiModel.MatchString(model) {
			return accountAnswer{}, anyllm.ErrModelNotFound
		}
		resp, err := a.apiRequest(ctx, use, http.MethodPost, a.cfg.Google.API+"/"+model+":generateContent", map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": systemPrompt}}},
			"contents": []map[string]any{{"role": "user", "parts": []map[string]string{
				{"text": evidence}, {"text": prompt},
			}}},
			"generationConfig": map[string]any{"maxOutputTokens": 4096},
		})
		if err != nil {
			return accountAnswer{}, err
		}
		defer func() { _ = resp.Body.Close() }()
		var out struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Candidates) == 0 {
			return accountAnswer{}, errors.New("no candidates")
		}
		var text strings.Builder
		for _, part := range out.Candidates[0].Content.Parts {
			text.WriteString(part.Text)
		}
		if text.Len() > 64<<10 {
			return accountAnswer{}, errors.New("response limit exceeded")
		}
		return accountAnswer{text: text.String(), truncated: out.Candidates[0].FinishReason == "MAX_TOKENS"}, nil
	}

	// ChatGPT plan usage requires a streamed, unstored Responses request and
	// rejects max_output_tokens, so the 64 KiB text limit is enforced here.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := a.apiRequest(ctx, use, http.MethodPost, a.cfg.OpenAI.API+"/responses", map[string]any{
		"model": model, "instructions": systemPrompt, "store": false, "stream": true,
		"input": []map[string]string{{"role": "user", "content": evidence}, {"role": "user", "content": prompt}},
	})
	if err != nil {
		return accountAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var text strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Code     string `json:"code"`
			Response struct {
				Error *struct {
					Code string `json:"code"`
				} `json:"error"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &event) != nil {
			continue
		}
		switch event.Type {
		case "response.output_text.delta":
			if text.Len()+len(event.Delta) > 64<<10 {
				return accountAnswer{text: text.String(), truncated: true}, nil
			}
			text.WriteString(event.Delta)
		case "response.completed":
			return accountAnswer{text: text.String()}, nil
		case "response.incomplete":
			return accountAnswer{text: text.String(), truncated: true}, nil
		case "response.failed", "error":
			code := event.Code
			if event.Response.Error != nil {
				code = event.Response.Error.Code
			}
			switch code {
			case "subscription_sharing_usage_limit_exceeded":
				return accountAnswer{}, errPlanLimit
			case "subscription_sharing_usage_unavailable":
				return accountAnswer{}, errPlanUnavailable
			}
			return accountAnswer{}, errors.New("response failed")
		}
	}
	if err := scanner.Err(); err != nil {
		return accountAnswer{}, fmt.Errorf("stream read failed: %w", err)
	}
	return accountAnswer{}, errors.New("stream ended without response.completed")
}
