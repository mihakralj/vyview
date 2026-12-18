package aidiag

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/mihakralj/vyview/internal/auth"
)

// Account sign-in. Neither ChatGPT's open-source flow nor a Google desktop
// OAuth client can call back into the router: both redirect to 127.0.0.1 on
// the browser's computer. The router keeps the PKCE verifier, state and nonce;
// the operator pastes the unreachable loopback address back, and the router
// redeems the one-time code. Tokens stay in memory for one dashboard session.

const (
	ProviderChatGPT = "chatgpt"
	ProviderGemini  = "gemini"
	ProviderClaude  = "claude"

	attemptTTL      = 10 * time.Minute
	accountIdle     = 12 * time.Hour
	maxAttempts     = 32
	chatGPTScopes   = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	chatGPTPlanUse  = "chatgpt.tokens.use.direct"
	dynamicClientID = "dynamic_agent_client"
	agentName       = "vyview"
)

var googleScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/generative-language.retriever",
}

// GoogleClient is a Google Cloud "Desktop app" OAuth client and the project
// whose Gemini API quota and billing account requests use.
type GoogleClient struct {
	ClientID     string
	ClientSecret string
	Project      string
}

type OpenAIEndpoints struct{ Issuer, Authorize, Token, JWKS, Revoke, API string }
type GoogleEndpoints struct{ Authorize, Token, Revoke, API string }

type AccountsConfig struct {
	// Session returns the opaque dashboard session key and username. An empty
	// key (authentication off) disables account sign-in.
	Session func(*http.Request) (key, user string)
	// ChatGPTHostID is this router's stable ext_agent_host_id; empty disables ChatGPT.
	ChatGPTHostID string
	Gemini        *GoogleClient
	OpenAI        OpenAIEndpoints
	Google        GoogleEndpoints
	HTTPClient    *http.Client
	Now           func() time.Time
}

type attempt struct {
	id, session, user, provider string
	state, nonce, verifier      string
	redirect                    *url.URL
	clientID                    string
	expires                     time.Time
}

type account struct {
	mu       sync.Mutex
	provider string
	label    string
	config   *oauth2.Config
	token    *oauth2.Token
	lastUsed time.Time
}

type registration struct{ clientID, subject string }

// Accounts holds OAuth sign-in attempts and the active account connection for
// each dashboard session. Nothing is written to disk.
type Accounts struct {
	cfg           AccountsConfig
	mu            sync.Mutex
	attempts      map[string]*attempt
	accounts      map[string]*account
	expired       map[string]string
	registrations map[string]registration
}

func NewAccounts(cfg AccountsConfig) *Accounts {
	if cfg.Session == nil {
		cfg.Session = func(r *http.Request) (string, string) {
			return auth.SessionKeyFromContext(r.Context()), auth.UserFromContext(r.Context())
		}
	}
	if cfg.OpenAI == (OpenAIEndpoints{}) {
		cfg.OpenAI = OpenAIEndpoints{ //nolint:gosec // G101: public OAuth2 endpoint URLs, not credentials
			Issuer:    "https://auth.openai.com",
			Authorize: "https://auth.openai.com/api/accounts/authorize",
			Token:     "https://auth.openai.com/api/accounts/oauth/token",
			JWKS:      "https://auth.openai.com/.well-known/jwks.json",
			Revoke:    "https://auth.openai.com/api/accounts/oauth/revoke",
			API:       "https://api.openai.com/v1",
		}
	}
	if cfg.Google == (GoogleEndpoints{}) {
		cfg.Google = GoogleEndpoints{ //nolint:gosec // G101: public OAuth2 endpoint URLs, not credentials
			Authorize: "https://accounts.google.com/o/oauth2/v2/auth",
			Token:     "https://oauth2.googleapis.com/token",
			Revoke:    "https://oauth2.googleapis.com/revoke",
			API:       "https://generativelanguage.googleapis.com/v1beta",
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			Transport: boundedTransport{outboundTransport}, Timeout: 120 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("AI account redirects are not allowed")
			},
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Accounts{
		cfg: cfg, attempts: map[string]*attempt{}, accounts: map[string]*account{},
		expired: map[string]string{}, registrations: map[string]registration{},
	}
}

type boundedTransport struct{ next http.RoundTripper }

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		limit := int64(2 << 20)
		// Streaming SSE responses carry substantial JSON framing overhead even
		// when decoded assistant text stays under 64 KiB.
		if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			limit = 16 << 20
		}
		resp.Body = boundedBody{io.LimitReader(resp.Body, limit), resp.Body}
	}
	return resp, err
}

// HostIDFromMachineID derives a stable, opaque ChatGPT ext_agent_host_id from
// the router's machine ID without revealing it.
func HostIDFromMachineID(machineID string) string {
	machineID = strings.TrimSpace(machineID)
	if machineID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("vyview chatgpt agent host\x00" + machineID))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// HostIDFromFile reads a machine-id file such as /etc/machine-id.
func HostIDFromFile(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // G304: operator-configured machine-id file path
	if err != nil {
		return ""
	}
	return HostIDFromMachineID(string(data))
}

// EndSession discards attempts and tokens of a dashboard session that ended.
func (a *Accounts) EndSession(key string) {
	a.mu.Lock()
	acct := a.accounts[key]
	delete(a.accounts, key)
	delete(a.expired, key)
	for id, at := range a.attempts {
		if at.session == key {
			delete(a.attempts, id)
		}
	}
	a.mu.Unlock()
	if acct != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		a.revoke(ctx, acct)
	}
}

type providerInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Action    string `json:"action"`
	Available bool   `json:"available"`
	// Configured reports whether this router enables the sign-in at all,
	// independent of the viewer's dashboard session.
	Configured bool   `json:"configured"`
	Note       string `json:"note"`
}

type connectionInfo struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Method   string `json:"method"`
	Label    string `json:"label,omitempty"`
}

type accountStatus struct {
	Providers  []providerInfo  `json:"providers"`
	Connection *connectionInfo `json:"connection"`
	Reconnect  string          `json:"reconnect,omitempty"`
}

const noSessionNote = "Account sign-in needs a signed-in dashboard session (-auth vyos or mtls). Use an API key below."

var providerNames = map[string]string{ProviderChatGPT: "ChatGPT", ProviderGemini: "Gemini", ProviderClaude: "Claude"}

func (a *Accounts) providers(signedIn bool) []providerInfo {
	gemini := providerInfo{ID: ProviderGemini, Name: "Gemini", Action: "Sign in with Google"}
	switch {
	case a == nil || a.cfg.Gemini == nil:
		gemini.Note = "Google sign-in isn't set up on this router. A free Google AI Studio key is the quickest way to start."
	case !signedIn:
		gemini.Configured = true
		gemini.Note = noSessionNote
	default:
		gemini.Configured, gemini.Available = true, true
		gemini.Note = "Requests use Google Cloud project " + a.cfg.Gemini.Project + " quota and billing, not a personal Gemini plan."
	}
	chatgpt := providerInfo{ID: ProviderChatGPT, Name: "ChatGPT", Action: "Continue with ChatGPT", Note: "Uses an eligible ChatGPT plan. No API billing."}
	switch {
	case a == nil || a.cfg.ChatGPTHostID == "":
		chatgpt.Note = "ChatGPT sign-in isn't enabled on this router. Use an OpenAI API key instead."
	case !signedIn:
		chatgpt.Configured = true
		chatgpt.Note = noSessionNote
	default:
		chatgpt.Configured, chatgpt.Available = true, true
	}
	return []providerInfo{
		gemini,
		{ID: ProviderClaude, Name: "Claude",
			Note: "Anthropic doesn't let third-party apps sign in with Claude Free, Pro or Max plans. Use an Anthropic Console API key; usage is billed to that Console account."},
		chatgpt,
	}
}

func (a *Accounts) status(r *http.Request) accountStatus {
	if a == nil {
		return accountStatus{Providers: a.providers(false)}
	}
	key, _ := a.cfg.Session(r)
	status := accountStatus{Providers: a.providers(key != "")}
	if key == "" {
		return status
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked()
	if acct := a.accounts[key]; acct != nil {
		status.Connection = &connectionInfo{Provider: acct.provider, Name: providerNames[acct.provider], Method: "OAuth 2.0", Label: acct.label}
	} else if name := a.expired[key]; name != "" {
		status.Reconnect = name
	}
	return status
}

func (a *Accounts) pruneLocked() {
	now := a.cfg.Now()
	for id, at := range a.attempts {
		if now.After(at.expires) {
			delete(a.attempts, id)
		}
	}
	for key, acct := range a.accounts {
		if now.Sub(acct.lastUsed) > accountIdle {
			delete(a.accounts, key)
		}
	}
}

type startResult struct {
	Attempt      string `json:"attempt"`
	AuthorizeURL string `json:"authorize_url"`
	Callback     string `json:"callback"`
	Provider     string `json:"provider"`
	ExpiresIn    int    `json:"expires_in"`
}

var errNoSession = errors.New("Sign in to the dashboard before connecting an account.")

func randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (a *Accounts) start(r *http.Request, provider string) (startResult, error) {
	if a == nil {
		return startResult{}, errors.New("Account sign-in isn't available on this dashboard.")
	}
	key, user := a.cfg.Session(r)
	if key == "" {
		return startResult{}, errNoSession
	}
	var info *providerInfo
	for _, p := range a.providers(true) {
		if p.ID == provider {
			info = &p
		}
	}
	if info == nil || !info.Available {
		return startResult{}, errors.New("This account connection isn't available. Use an API key instead.")
	}
	port, err := rand.Int(rand.Reader, big.NewInt(16383))
	if err != nil {
		return startResult{}, err
	}
	at := &attempt{session: key, user: user, provider: provider, verifier: oauth2.GenerateVerifier(), expires: a.cfg.Now().Add(attemptTTL)}
	for _, field := range []*string{&at.id, &at.state, &at.nonce} {
		if *field, err = randomString(); err != nil {
			return startResult{}, err
		}
	}
	path := "/"
	if provider == ProviderChatGPT {
		path = "/auth/callback"
	}
	at.redirect = &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", 49152+port.Int64()), Path: path}

	a.mu.Lock()
	a.pruneLocked()
	for id, old := range a.attempts {
		if old.session == key {
			delete(a.attempts, id)
		}
	}
	if len(a.attempts) >= maxAttempts {
		a.mu.Unlock()
		return startResult{}, errors.New("Too many sign-ins are pending. Wait a few minutes and try again.")
	}
	if provider == ProviderChatGPT {
		at.clientID = a.registrations[user].clientID
	}
	a.attempts[at.id] = at
	a.mu.Unlock()

	conf := a.oauthConfig(at)
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(at.verifier)}
	if provider == ProviderChatGPT {
		opts = append(opts, oauth2.SetAuthURLParam("nonce", at.nonce),
			oauth2.SetAuthURLParam("resource", a.cfg.OpenAI.API),
			oauth2.SetAuthURLParam("ext_agent_host_id", a.cfg.ChatGPTHostID))
		if at.clientID == "" {
			opts = append(opts, oauth2.SetAuthURLParam("agent_name_hint", agentName))
		}
	} else {
		opts = append(opts, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"))
	}
	return startResult{
		Attempt: at.id, AuthorizeURL: conf.AuthCodeURL(at.state, opts...),
		Callback: at.redirect.String(), Provider: provider, ExpiresIn: int(attemptTTL / time.Second),
	}, nil
}

func (a *Accounts) oauthConfig(at *attempt) *oauth2.Config {
	if at.provider == ProviderChatGPT {
		clientID := at.clientID
		if clientID == "" {
			clientID = dynamicClientID
		}
		return &oauth2.Config{
			ClientID: clientID, RedirectURL: at.redirect.String(), Scopes: strings.Fields(chatGPTScopes),
			Endpoint: oauth2.Endpoint{AuthURL: a.cfg.OpenAI.Authorize, TokenURL: a.cfg.OpenAI.Token, AuthStyle: oauth2.AuthStyleInParams},
		}
	}
	return &oauth2.Config{
		ClientID: a.cfg.Gemini.ClientID, ClientSecret: a.cfg.Gemini.ClientSecret,
		RedirectURL: at.redirect.String(), Scopes: googleScopes,
		Endpoint: oauth2.Endpoint{AuthURL: a.cfg.Google.Authorize, TokenURL: a.cfg.Google.Token, AuthStyle: oauth2.AuthStyleInParams},
	}
}

func (a *Accounts) cancel(r *http.Request, id string) {
	if a == nil {
		return
	}
	key, _ := a.cfg.Session(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	if at := a.attempts[id]; at != nil && at.session == key {
		delete(a.attempts, id)
	}
}

var oauthErrorCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// exchangeError logs why a code exchange failed, without the code or any
// token, and tells the operator what to do next.
func exchangeError(provider, name string, err error) error {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) || retrieve.Response == nil {
		log.Printf("AI account sign-in: %s token exchange failed: %v", provider, err)
		return fmt.Errorf("vyview couldn't reach %s to finish sign-in. Check the router's internet connection, then start again.", name)
	}
	code := retrieve.ErrorCode
	if !oauthErrorCode.MatchString(code) {
		code = ""
	}
	description := strings.Join(strings.FieldsFunc(retrieve.ErrorDescription, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if len(description) > 200 {
		description = description[:200]
	}
	log.Printf("AI account sign-in: %s token exchange rejected: status=%d error=%s description=%q content-type=%q",
		provider, retrieve.Response.StatusCode, code, description, retrieve.Response.Header.Get("Content-Type"))
	switch code {
	case "subscription_sharing_user_not_eligible":
		return fmt.Errorf("This %s account or workspace isn't eligible for plan use in other apps. Use an OpenAI API key instead.", name)
	case "subscription_sharing_usage_limit_exceeded":
		return fmt.Errorf("%s plan usage limit reached. Wait for it to reset, or use an OpenAI API key instead.", name)
	case "invalid_grant":
		return fmt.Errorf("%s didn't accept the sign-in code. Codes are short-lived and single-use: paste the address right after approving. Start again.", name)
	case "":
		return fmt.Errorf("%s gave an unexpected answer (HTTP %d) while finishing sign-in. Start again.", name, retrieve.Response.StatusCode)
	}
	return fmt.Errorf("%s rejected the sign-in (%s). Start again.", name, code)
}

var issuedClientID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,200}$`)

func (a *Accounts) finish(ctx context.Context, r *http.Request, id, callback string) (accountStatus, error) {
	if a == nil {
		return accountStatus{}, errors.New("Account sign-in isn't available on this dashboard.")
	}
	key, _ := a.cfg.Session(r)
	if key == "" {
		return accountStatus{}, errNoSession
	}
	a.mu.Lock()
	a.pruneLocked()
	at := a.attempts[id]
	if at == nil || at.session != key {
		a.mu.Unlock()
		return accountStatus{}, errors.New("This sign-in expired or was replaced. Start again.")
	}
	// Single use: a replayed or failed callback can't be redeemed twice.
	delete(a.attempts, id)
	a.mu.Unlock()

	name := providerNames[at.provider]
	callback = strings.TrimSpace(callback)
	u, err := url.Parse(callback)
	if err != nil || len(callback) > 8192 || u.Scheme != at.redirect.Scheme || u.Host != at.redirect.Host ||
		u.Path != at.redirect.Path || u.User != nil {
		return accountStatus{}, fmt.Errorf("Paste the full address that starts with %s. Start again to get a new sign-in link.", at.redirect)
	}
	q := u.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(at.state)) != 1 {
		return accountStatus{}, errors.New("That address belongs to a different sign-in. Start again.")
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			return accountStatus{}, fmt.Errorf("%s sign-in was declined. No connection was made.", name)
		}
		return accountStatus{}, fmt.Errorf("%s returned an authorization error. No connection was made.", name)
	}
	code := q.Get("code")
	if code == "" || len(code) > 4096 {
		return accountStatus{}, errors.New("The pasted address has no authorization code. Start again.")
	}
	if at.provider == ProviderChatGPT {
		issued := q.Get("client_id")
		switch {
		case at.clientID == "" && (!issuedClientID.MatchString(issued) || issued == dynamicClientID):
			return accountStatus{}, errors.New("ChatGPT didn't finish registering vyview. Start again.")
		case at.clientID == "":
			at.clientID = issued
		case issued != "" && issued != at.clientID:
			return accountStatus{}, errors.New("ChatGPT returned a different registration. No connection was made.")
		}
	}

	conf := a.oauthConfig(at)
	exchangeCtx := context.WithValue(ctx, oauth2.HTTPClient, a.cfg.HTTPClient)
	opts := []oauth2.AuthCodeOption{oauth2.VerifierOption(at.verifier)}
	if at.provider == ProviderChatGPT {
		opts = append(opts, oauth2.SetAuthURLParam("resource", a.cfg.OpenAI.API))
	}
	token, err := conf.Exchange(exchangeCtx, code, opts...)
	if err != nil {
		return accountStatus{}, exchangeError(at.provider, name, err)
	}
	acct := &account{provider: at.provider, config: conf, token: token, lastUsed: a.cfg.Now()}
	if at.provider == ProviderChatGPT {
		scope, _ := token.Extra("scope").(string)
		if !slices.Contains(strings.Fields(scope), chatGPTPlanUse) {
			return accountStatus{}, errors.New("ChatGPT plan use wasn't granted. Connect again and allow plan usage, or use an OpenAI API key below.")
		}
		rawID, _ := token.Extra("id_token").(string)
		subject, err := a.verifyIDToken(ctx, rawID, at.clientID, at.nonce)
		if err != nil {
			return accountStatus{}, errors.New("ChatGPT's identity token couldn't be verified. No connection was made.")
		}
		a.mu.Lock()
		if prior, ok := a.registrations[at.user]; ok && prior.subject != subject {
			delete(a.registrations, at.user)
			a.mu.Unlock()
			return accountStatus{}, errors.New("You signed in with a different ChatGPT account than this registration. Connect again to register that account.")
		}
		a.registrations[at.user] = registration{clientID: at.clientID, subject: subject}
		a.mu.Unlock()
	} else {
		acct.label = "project " + a.cfg.Gemini.Project
	}

	a.mu.Lock()
	previous := a.accounts[key]
	a.accounts[key] = acct
	delete(a.expired, key)
	a.mu.Unlock()
	if previous != nil {
		a.revoke(ctx, previous)
	}
	return a.status(r), nil
}

func (a *Accounts) verifyIDToken(ctx context.Context, raw, clientID, nonce string) (string, error) {
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(token.Headers) != 1 {
		return "", errors.New("malformed ID token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.OpenAI.JWKS, nil)
	if err != nil {
		return "", err
	}
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var keys jose.JSONWebKeySet
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&keys) != nil {
		return "", errors.New("JWKS unavailable")
	}
	matches := keys.Key(token.Headers[0].KeyID)
	if len(matches) != 1 {
		return "", errors.New("unknown signing key")
	}
	var claims jwt.Claims
	var extra struct {
		Nonce string `json:"nonce"`
	}
	if err := token.Claims(matches[0].Public().Key, &claims, &extra); err != nil {
		return "", err
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{
		Issuer: a.cfg.OpenAI.Issuer, AnyAudience: jwt.Audience{clientID}, Time: a.cfg.Now(),
	}, time.Minute); err != nil {
		return "", err
	}
	if claims.Expiry == nil || claims.Subject == "" || subtle.ConstantTimeCompare([]byte(extra.Nonce), []byte(nonce)) != 1 {
		return "", errors.New("ID token claims rejected")
	}
	return claims.Subject, nil
}

func (a *Accounts) disconnect(ctx context.Context, r *http.Request) (accountStatus, bool) {
	if a == nil {
		return accountStatus{Providers: a.providers(false)}, false
	}
	key, _ := a.cfg.Session(r)
	a.mu.Lock()
	acct := a.accounts[key]
	delete(a.accounts, key)
	delete(a.expired, key)
	for id, at := range a.attempts {
		if at.session == key {
			delete(a.attempts, id)
		}
	}
	a.mu.Unlock()
	revoked := acct != nil && a.revoke(ctx, acct)
	return a.status(r), revoked
}

// revoke asks the provider to invalidate the grant; local state is already gone.
func (a *Accounts) revoke(ctx context.Context, acct *account) bool {
	acct.mu.Lock()
	token := acct.token.RefreshToken
	hint := "refresh_token"
	if token == "" {
		token, hint = acct.token.AccessToken, "access_token"
	}
	acct.mu.Unlock()
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	endpoint := a.cfg.Google.Revoke
	if acct.provider == ProviderChatGPT {
		endpoint = a.cfg.OpenAI.Revoke
		form.Set("client_id", acct.config.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.cfg.HTTPClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

var errReconnect = errors.New("reconnect required")

type accountUse struct {
	provider string
	token    string
}

// use returns a current access token for the session's account. A refresh
// happens only as part of an explicit model or review request.
func (a *Accounts) use(ctx context.Context, r *http.Request) (accountUse, error) {
	if a == nil {
		return accountUse{}, errors.New("Account sign-in isn't available on this dashboard.")
	}
	key, _ := a.cfg.Session(r)
	a.mu.Lock()
	a.pruneLocked()
	acct := a.accounts[key]
	if acct != nil {
		acct.lastUsed = a.cfg.Now()
	}
	a.mu.Unlock()
	if key == "" || acct == nil {
		return accountUse{}, errors.New("No account is connected. Connect an account or verify an API key.")
	}
	acct.mu.Lock()
	defer acct.mu.Unlock()
	refreshCtx := context.WithValue(ctx, oauth2.HTTPClient, a.cfg.HTTPClient)
	token, err := acct.config.TokenSource(refreshCtx, acct.token).Token()
	if err != nil {
		var retrieve *oauth2.RetrieveError
		if errors.As(err, &retrieve) && retrieve.ErrorCode == "invalid_grant" {
			a.mu.Lock()
			if a.accounts[key] == acct {
				delete(a.accounts, key)
				a.expired[key] = providerNames[acct.provider]
			}
			a.mu.Unlock()
			return accountUse{}, errReconnect
		}
		return accountUse{}, fmt.Errorf("%s session couldn't be refreshed. Check connectivity and try again.", providerNames[acct.provider])
	}
	acct.token = token
	return accountUse{provider: acct.provider, token: token.AccessToken}, nil
}

var googleProject = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// LoadGoogleClient reads a Google Cloud "Desktop app" OAuth client JSON as
// downloaded from the console ({"installed": {...}}).
func LoadGoogleClient(path, project string) (*GoogleClient, error) {
	if !googleProject.MatchString(project) {
		return nil, errors.New("set -ai-gemini-project to a valid Google Cloud project ID")
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: operator-configured OAuth client JSON path
	if err != nil {
		return nil, err
	}
	var file struct {
		Installed *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse OAuth client JSON: %w", err)
	}
	if file.Installed == nil || file.Installed.ClientID == "" {
		return nil, errors.New(`OAuth client JSON must be a Desktop app client ("installed")`)
	}
	return &GoogleClient{ClientID: file.Installed.ClientID, ClientSecret: file.Installed.ClientSecret, Project: project}, nil
}
