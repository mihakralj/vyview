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
)

type ctxKey int

const (
	ctxUserKey ctxKey = iota
	ctxCSRFKey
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

// Verifier checks user credentials (e.g. via vyview-probe's PAM/unix_chkpwd endpoint).
type Verifier func(ctx context.Context, username, password string) error

// Config configures session & proxy-mTLS authentication middleware.
type Config struct {
	Mode       string // "vyos" (password + optional trusted-proxy mTLS) or "mtls" (mTLS only)
	TrustProxy bool   // trust X-Forwarded-For / X-Forwarded-Proto / X-Client-Verify (only behind local reverse proxy)
	Hostname   string
	Verify     Verifier
}

type session struct {
	user     string
	csrf     string
	created  time.Time
	lastSeen time.Time
}

type rateEntry struct {
	attempts []time.Time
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

		analysis := r.Method == http.MethodPost && (r.URL.Path == "/api/ai/models" || r.URL.Path == "/api/ai/review")
		// Analysis POSTs carry transient secrets, never router mutations.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !analysis {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Check trusted-proxy mTLS client cert first (from VyOS service https Nginx).
		if m.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Client-Verify"), "SUCCESS") {
			user := parseCertUser(r.Header.Get("X-Client-DN"))
			ctx := context.WithValue(r.Context(), ctxUserKey, user)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Validate session cookie in "vyos" mode.
		if m.cfg.Mode != "mtls" {
			if sess, ok := m.validateSession(r); ok {
				if analysis && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.csrf)) != 1 {
					http.Error(w, "invalid CSRF token", http.StatusForbidden)
					return
				}
				ctx := context.WithValue(r.Context(), ctxUserKey, sess.user)
				ctx = context.WithValue(ctx, ctxCSRFKey, sess.csrf)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}

		// Unauthenticated: return 401 for API/SSE/metrics, redirect browser pages to /login.
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/events" || r.URL.Path == "/metrics" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if m.cfg.Mode == "mtls" {
			http.Error(w, "valid client certificate required", http.StatusUnauthorized)
			return
		}
		nextTarget := sanitizeNext(r.URL.RequestURI())
		http.Redirect(w, r, "/login?next="+url.QueryEscape(nextTarget), http.StatusSeeOther)
	})
}

func (m *Manager) handleLoginGet(w http.ResponseWriter, r *http.Request, errMsg string, status int) {
	if _, ok := m.validateSession(r); ok && errMsg == "" {
		http.Redirect(w, r, sanitizeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	csrf := randomToken()
	http.SetCookie(w, &http.Cookie{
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
	if !m.allowAttempt(ip) {
		w.Header().Set("Retry-After", "60")
		m.handleLoginGet(w, r, "Too many failed login attempts. Try again in 1 minute.", http.StatusTooManyRequests)
		return
	}
	if err := r.ParseForm(); err != nil {
		m.handleLoginGet(w, r, "Invalid login form.", http.StatusBadRequest)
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
		m.recordFailure(ip)
		m.handleLoginGet(w, r, "Invalid username or password.", http.StatusUnauthorized)
		return
	}
	if err := m.cfg.Verify(r.Context(), user, pass); err != nil {
		m.recordFailure(ip)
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
		user:     user,
		csrf:     randomToken(),
		created:  now,
		lastSeen: now,
	}
	m.mu.Unlock()

	maxAge := 0
	if r.PostFormValue("remember") == "yes" {
		maxAge = int(absoluteTimeout.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   m.isHTTPS(r),
		MaxAge:   -1,
	})
	http.Redirect(w, r, sanitizeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

func (m *Manager) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.validateSession(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(sess.csrf), []byte(r.PostFormValue("csrf"))) != 1 {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		m.deleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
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

func (m *Manager) validateSession(r *http.Request) (*session, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, false
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[c.Value]
	if !ok {
		return nil, false
	}
	if now.Sub(sess.lastSeen) > idleTimeout || now.Sub(sess.created) > absoluteTimeout {
		delete(m.sessions, c.Value)
		return nil, false
	}
	sess.lastSeen = now
	cp := *sess
	return &cp, true
}

func (m *Manager) deleteSession(sid string) {
	m.mu.Lock()
	delete(m.sessions, sid)
	m.mu.Unlock()
}

func (m *Manager) allowAttempt(ip string) bool {
	cutoff := time.Now().Add(-rateLimitWindow)
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.rates[ip]
	if !ok {
		return true
	}
	kept := ent.attempts[:0]
	for _, ts := range ent.attempts {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	ent.attempts = kept
	return len(kept) < rateLimitMax
}

func (m *Manager) recordFailure(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.rates[ip]
	if !ok {
		ent = &rateEntry{}
		m.rates[ip] = ent
	}
	ent.attempts = append(ent.attempts, time.Now())
}

func (m *Manager) clearFailures(ip string) {
	m.mu.Lock()
	delete(m.rates, ip)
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
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first, _, _ := strings.Cut(xff, ","); strings.TrimSpace(first) != "" {
				return strings.TrimSpace(first)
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
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/login") || strings.HasPrefix(raw, "/logout") {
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
