package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "vyview_session"
	csrfCookieName    = "vyview_csrf"
	idleTimeout       = 12 * time.Hour
	absoluteTimeout   = 7 * 24 * time.Hour
	rateLimitMax      = 5
	rateLimitWindow   = time.Minute
	maxRateEntries    = 4096
	maxFormBodyBytes  = 4096
)

var actionPaths = map[string]bool{
	"/api/ai/models": true, "/api/ai/review": true,
	"/api/ai/oauth/start": true, "/api/ai/oauth/finish": true, "/api/ai/oauth/cancel": true, "/api/ai/disconnect": true,
	"/api/speedtest/run": true, "/api/speedtest/providers": true,
}

type ctxKey int

const (
	ctxUserKey ctxKey = iota
	ctxCSRFKey
	ctxSessionKey
)

// UserFromContext returns the authenticated username for the current request, or "".
func UserFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxUserKey).(string)
	return v
}

// CSRFFromContext returns the per-session CSRF token for POST /logout forms, or "".
func CSRFFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxCSRFKey).(string)
	return v
}

// SessionKeyFromContext returns an opaque identifier for the authenticated
// dashboard session, or "" when authentication is off. It is never a cookie
// value and grants nothing by itself.
func SessionKeyFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxSessionKey).(string)
	return v
}

// Verifier checks user credentials (e.g. via vyview-probe's PAM/unix_chkpwd endpoint).
type Verifier func(ctx context.Context, username, password string) error

// Config configures session & proxy-mTLS authentication middleware.
type Config struct {
	Mode       string // "vyos" (password + optional trusted-proxy mTLS) or "mtls" (mTLS only)
	TrustProxy bool   // trust X-Forwarded-For / X-Forwarded-Proto / X-Client-Verify (only behind local reverse proxy)
	Hostname   string
	Verify     Verifier
	// OnSessionEnd, if set, receives the SessionKeyFromContext value of a
	// password session after logout, rotation or expiry.
	OnSessionEnd func(key string)
}

type session struct {
	key      string
	user     string
	csrf     string
	created  time.Time
	lastSeen time.Time
	done     chan struct{}
	once     sync.Once
}

func (s *session) revoke() {
	s.once.Do(func() {
		if s.done != nil {
			close(s.done)
		}
	})
}

type rateEntry struct {
	attempts []time.Time
	inFlight int
	lastSeen time.Time
}

// Manager enforces authentication, CSRF tokens, session timeouts, login rate
// limiting, and structural read-only method checks across all routes.
type Manager struct {
	cfg      Config
	mu       sync.Mutex
	sessions map[string]*session
	rates    map[string]*rateEntry
	tmpl     *template.Template
}

func NewManager(cfg Config) *Manager {
	if cfg.Hostname == "" {
		cfg.Hostname = "vyos"
	}
	return &Manager{
		cfg:      cfg,
		sessions: make(map[string]*session),
		rates:    make(map[string]*rateEntry),
		tmpl:     template.Must(template.New("login").Parse(loginHTML)),
	}
}

// StartReaper periodically evicts expired sessions (triggering OnSessionEnd and
// cancelling active streams) and stale login rate-limit entries until ctx ends.
func (m *Manager) StartReaper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.ReapExpired(now)
			}
		}
	}()
}

// ReapExpired removes idle/absolute expired sessions and stale rate entries.
func (m *Manager) ReapExpired(now time.Time) {
	cutoff := now.Add(-rateLimitWindow)
	var expired []*session
	m.mu.Lock()
	for sid, sess := range m.sessions {
		if now.Sub(sess.lastSeen) > idleTimeout || now.Sub(sess.created) > absoluteTimeout {
			delete(m.sessions, sid)
			expired = append(expired, sess)
		}
	}
	for ip, ent := range m.rates {
		if ent.inFlight == 0 && ent.lastSeen.Before(cutoff) {
			delete(m.rates, ip)
		}
	}
	m.mu.Unlock()
	for _, sess := range expired {
		sess.revoke()
		m.endSession(sess.key)
	}
}

// Wrap protects next with authentication, CSRF verification, and read-only method enforcement.
func (m *Manager) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Static assets (CSS, fonts) are required to style the /login page.
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}

		if r.URL.Path == "/login" && m.cfg.Mode != "mtls" {
			if m.cfg.TrustProxy && !m.isHTTPS(r) {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Open the dashboard over HTTPS to sign in.", http.StatusForbidden)
				return
			}
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				m.handleLoginGet(w, r, "", http.StatusOK)
				return
			}
			if r.Method == http.MethodPost {
				m.handleLoginPost(w, r)
				return
			}
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if r.URL.Path == "/logout" && m.cfg.Mode != "mtls" {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			m.handleLogoutPost(w, r)
			return
		}

		// Analysis POSTs carry transient secrets, never router mutations. The
		// AI account POSTs hold provider tokens in memory for this session only.
		// The speed-test POST starts one bandwidth run and changes no configuration.
		action := r.Method == http.MethodPost && actionPaths[r.URL.Path]
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !action {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Check trusted-proxy mTLS client cert first (from VyOS service https Nginx).
		if m.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Client-Verify"), "SUCCESS") {
			user := parseCertUser(r.Header.Get("X-Client-DN"))
			ctx := context.WithValue(r.Context(), ctxUserKey, user)
			if user != "" {
				ctx = context.WithValue(ctx, ctxSessionKey, "mtls:"+user)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Validate session cookie in "vyos" mode.
		if m.cfg.Mode != "mtls" {
			if sess, doneCh, ok := m.validateSession(r); ok {
				if action && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.csrf)) != 1 {
					w.Header().Set("Cache-Control", "no-store")
					http.Error(w, "invalid CSRF token", http.StatusForbidden)
					return
				}
				ctx := context.WithValue(r.Context(), ctxUserKey, sess.user)
				ctx = context.WithValue(ctx, ctxCSRFKey, sess.csrf)
				ctx = context.WithValue(ctx, ctxSessionKey, sess.key)
				if doneCh != nil {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					stop := make(chan struct{})
					go func() {
						select {
						case <-doneCh:
							cancel()
						case <-stop:
						case <-ctx.Done():
						}
					}()
					defer func() {
						close(stop)
						cancel()
					}()
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}

		// Unauthenticated: return 401 for API/SSE/metrics, redirect browser pages to /login.
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/events" || r.URL.Path == "/metrics" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if m.cfg.Mode == "mtls" {
			http.Error(w, "valid client certificate required", http.StatusUnauthorized)
			return
		}
		nextTarget := sanitizeNext(r.URL.RequestURI())
		// nextTarget is sanitized to a local relative path
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
		http.Redirect(w, r, "/login?next="+url.QueryEscape(nextTarget), http.StatusSeeOther)
	})
}

func (m *Manager) handleLoginGet(w http.ResponseWriter, r *http.Request, errMsg string, status int) {
	if _, _, ok := m.validateSession(r); ok && errMsg == "" {
		// sanitizeNext enforces local relative path
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
		http.Redirect(w, r, sanitizeNext(r.URL.Query().Get("next")), http.StatusSeeOther) //nolint:gosec // G710: sanitizeNext enforces local relative path
		return
	}
	csrf := randomToken()
	// Secure is set dynamically via m.isHTTPS(r) for loopback HTTP tests
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically via m.isHTTPS(r) for loopback HTTP tests
		Name:     csrfCookieName,
		Value:    csrf,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   3600,
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	w.WriteHeader(status)
	_ = m.tmpl.Execute(w, struct {
		Hostname string
		CSRF     string
		Next     string
		Error    string
		Remember bool
	}{
		Hostname: m.cfg.Hostname,
		CSRF:     csrf,
		Next:     sanitizeNext(r.URL.Query().Get("next")),
		Error:    errMsg,
		Remember: r.Method != http.MethodPost || r.PostForm.Get("remember") == "yes",
	})
}

func (m *Manager) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	ip := m.clientIP(r)
	if !m.beginAttempt(ip) {
		w.Header().Set("Retry-After", "60")
		m.handleLoginGet(w, r, "Too many failed login attempts. Try again in 1 minute.", http.StatusTooManyRequests)
		return
	}
	failed := false
	defer func() { m.finishAttempt(ip, failed) }()

	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		status := http.StatusBadRequest
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		m.handleLoginGet(w, r, "Invalid login form.", status)
		return
	}
	csrfCookie, err := r.Cookie(csrfCookieName)
	formCSRF := r.PostFormValue("csrf")
	if err != nil || csrfCookie.Value == "" || subtle.ConstantTimeCompare([]byte(csrfCookie.Value), []byte(formCSRF)) != 1 {
		m.handleLoginGet(w, r, "Session verification failed. Please try again.", http.StatusForbidden)
		return
	}

	user := strings.TrimSpace(r.PostFormValue("username"))
	pass := r.PostFormValue("password")
	if m.cfg.Verify == nil || user == "" || pass == "" {
		failed = true
		m.handleLoginGet(w, r, "Invalid username or password.", http.StatusUnauthorized)
		return
	}
	if err := m.cfg.Verify(r.Context(), user, pass); err != nil {
		failed = true
		m.handleLoginGet(w, r, "Invalid username or password.", http.StatusUnauthorized)
		return
	}

	m.clearFailures(ip)
	// Rotate session ID on login.
	if old, err := r.Cookie(sessionCookieName); err == nil {
		m.deleteSession(old.Value)
	}
	sid := randomToken()
	now := time.Now()
	m.mu.Lock()
	m.sessions[sid] = &session{
		key:      randomToken(),
		user:     user,
		csrf:     randomToken(),
		created:  now,
		lastSeen: now,
		done:     make(chan struct{}),
	}
	m.mu.Unlock()

	maxAge := 0
	if r.PostFormValue("remember") == "yes" {
		maxAge = int(absoluteTimeout.Seconds())
	}
	// Secure is set dynamically via m.isHTTPS(r)
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically via m.isHTTPS(r)
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   maxAge,
	})
	// Secure is set dynamically via m.isHTTPS(r)
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically via m.isHTTPS(r)
		Name:     csrfCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   -1,
	})
	// sanitizeNext enforces local relative path
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, sanitizeNext(r.PostFormValue("next")), http.StatusSeeOther) //nolint:gosec // G710: sanitizeNext enforces local relative path
}

func (m *Manager) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := m.validateSession(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(sess.csrf), []byte(r.PostFormValue("csrf"))) != 1 {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		m.deleteSession(c.Value)
	}
	// Secure is set dynamically via m.isHTTPS(r)
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set dynamically via m.isHTTPS(r)
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (m *Manager) validateSession(r *http.Request) (*session, <-chan struct{}, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil, false
	}
	now := time.Now()
	m.mu.Lock()
	sess, ok := m.sessions[c.Value]
	if !ok {
		m.mu.Unlock()
		return nil, nil, false
	}
	if now.Sub(sess.lastSeen) > idleTimeout || now.Sub(sess.created) > absoluteTimeout {
		delete(m.sessions, c.Value)
		m.mu.Unlock()
		sess.revoke()
		m.endSession(sess.key)
		return nil, nil, false
	}
	sess.lastSeen = now
	if sess.done == nil {
		sess.done = make(chan struct{})
	}
	doneCh := sess.done
	cp := &session{
		key:      sess.key,
		user:     sess.user,
		csrf:     sess.csrf,
		created:  sess.created,
		lastSeen: sess.lastSeen,
	}
	m.mu.Unlock()
	return cp, doneCh, true
}

func (m *Manager) deleteSession(sid string) {
	m.mu.Lock()
	sess, ok := m.sessions[sid]
	delete(m.sessions, sid)
	m.mu.Unlock()
	if ok {
		sess.revoke()
		m.endSession(sess.key)
	}
}

func (m *Manager) endSession(key string) {
	if m.cfg.OnSessionEnd != nil {
		go m.cfg.OnSessionEnd(key)
	}
}

func (m *Manager) beginAttempt(ip string) bool {
	now := time.Now()
	cutoff := now.Add(-rateLimitWindow)
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.rates[ip]
	if ok {
		kept := ent.attempts[:0]
		for _, ts := range ent.attempts {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		ent.attempts = kept
		if len(kept)+ent.inFlight >= rateLimitMax {
			return false
		}
		ent.inFlight++
		ent.lastSeen = now
		return true
	}
	if len(m.rates) >= maxRateEntries {
		m.pruneRatesLocked(cutoff)
	}
	m.rates[ip] = &rateEntry{inFlight: 1, lastSeen: now}
	return true
}

func (m *Manager) finishAttempt(ip string, failed bool) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.rates[ip]
	if !ok {
		if failed {
			if len(m.rates) >= maxRateEntries {
				m.pruneRatesLocked(now.Add(-rateLimitWindow))
			}
			m.rates[ip] = &rateEntry{attempts: []time.Time{now}, lastSeen: now}
		}
		return
	}
	if ent.inFlight > 0 {
		ent.inFlight--
	}
	if failed {
		ent.attempts = append(ent.attempts, now)
		ent.lastSeen = now
	} else if len(ent.attempts) == 0 && ent.inFlight == 0 {
		delete(m.rates, ip)
	}
}

func (m *Manager) pruneRatesLocked(cutoff time.Time) {
	for k, ent := range m.rates {
		if ent.inFlight == 0 && ent.lastSeen.Before(cutoff) {
			delete(m.rates, k)
		}
	}
	for len(m.rates) >= maxRateEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, ent := range m.rates {
			if ent.inFlight > 0 {
				continue
			}
			if oldestKey == "" || ent.lastSeen.Before(oldestTime) {
				oldestKey = k
				oldestTime = ent.lastSeen
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m.rates, oldestKey)
	}
}

func (m *Manager) clearFailures(ip string) {
	m.mu.Lock()
	if ent, ok := m.rates[ip]; ok {
		ent.attempts = nil
		if ent.inFlight == 0 {
			delete(m.rates, ip)
		}
	}
	m.mu.Unlock()
}

func (m *Manager) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if m.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

func (m *Manager) clientIP(r *http.Request) string {
	if m.cfg.TrustProxy {
		// Take the rightmost entry appended by our single trusted local reverse
		// proxy so clients cannot spoof earlier X-Forwarded-For values.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if ip := strings.TrimSpace(parts[i]); ip != "" {
					return ip
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func sanitizeNext(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.HasPrefix(raw, "/login") || strings.HasPrefix(raw, "/logout") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return u.RequestURI()
}

func parseCertUser(dn string) string {
	for _, part := range strings.Split(dn, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "CN=") {
			if cn := strings.TrimSpace(strings.TrimPrefix(part, "CN=")); cn != "" {
				return cn
			}
		}
	}
	return "mtls-client"
}

func randomToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(errors.New("crypto/rand failed"))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

const loginHTML = `<!doctype html>
<html lang="en" data-theme="dark">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Sign in · vyview</title>
  <link rel="stylesheet" href="/assets/app.css">
</head>
<body class="login-body">
  <main class="login-card card">
    <div class="login-brand">
      <strong>vyview</strong>
      <span class="muted">{{.Hostname}} · read-only router dashboard</span>
    </div>
    <h1>Sign in</h1>
    <p class="muted">Use your VyOS operator or administrator account.</p>
    {{if .Error}}<div class="alert" role="alert">{{.Error}}</div>{{end}}
    <form method="post" action="/login" class="login-form">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="next" value="{{.Next}}">
      <label>Username
        <input type="text" name="username" autocomplete="username" required autofocus>
      </label>
      <label>Password
        <input type="password" name="password" autocomplete="current-password" required>
      </label>
      <label class="login-remember"><input type="checkbox" name="remember" value="yes" {{if .Remember}}checked{{end}}> Keep me signed in on this browser</label>
      <button type="submit" class="login-submit">Sign in</button>
    </form>
    <p class="login-note">Sessions expire after 12 hours idle or 7 days total. Sign out on shared devices.</p>
  </main>
</body>
</html>
`
