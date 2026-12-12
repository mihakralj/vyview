package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoginSessionCSRFAndRateLimit(t *testing.T) {
	mgr := NewManager(Config{
		Mode:       "vyos",
		TrustProxy: true,
		Hostname:   "vyos-test",
		Verify: func(_ context.Context, user, pass string) error {
			if user == "vyos" && pass == "good-pass" {
				return nil
			}
			return errors.New("bad credentials")
		},
	})

	protected := mgr.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello " + UserFromContext(r.Context()) + " csrf=" + CSRFFromContext(r.Context())))
	}))

	// 1. Unauthenticated browser request redirects to /login; API returns 401.
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest("GET", "/interfaces", nil))
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/login?next=%2Finterfaces") {
		t.Fatalf("expected redirect to /login, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest("GET", "/api/series", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/series, got %d", rec.Code)
	}
	// POST outside /login and /logout is rejected.
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest("POST", "/interfaces", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST /interfaces, got %d", rec.Code)
	}

	// 2. Fetch /login to obtain CSRF cookie + form token.
	loginGet := httptest.NewRecorder()
	protected.ServeHTTP(loginGet, httptest.NewRequest("GET", "https://router/login?next=/interfaces", nil))
	csrfCookie := responseCookie(t, loginGet, csrfCookieName)
	if csrfCookie.Value == "" {
		t.Fatal("missing CSRF cookie on GET /login")
	}

	// 3. Valid POST /login with matching CSRF succeeds and sets Secure HttpOnly SameSite=Strict cookie.
	form := url.Values{"username": {"vyos"}, "password": {"good-pass"}, "csrf": {csrfCookie.Value}, "next": {"/interfaces"}, "remember": {"yes"}}
	postReq := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("X-Forwarded-Proto", "https")
	postReq.AddCookie(csrfCookie)
	postRec := httptest.NewRecorder()
	protected.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther || postRec.Header().Get("Location") != "/interfaces" {
		t.Fatalf("expected redirect to /interfaces after login, got %d %q", postRec.Code, postRec.Header().Get("Location"))
	}
	sessCookie := responseCookie(t, postRec, sessionCookieName)
	if !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie missing security flags: %+v", sessCookie)
	}

	// 4. Authenticated request succeeds with UserFromContext and CSRFFromContext.
	authedReq := httptest.NewRequest("GET", "/interfaces", nil)
	authedReq.AddCookie(sessCookie)
	authedRec := httptest.NewRecorder()
	protected.ServeHTTP(authedRec, authedReq)
	if authedRec.Code != http.StatusOK || !strings.HasPrefix(authedRec.Body.String(), "hello vyos csrf=") {
		t.Fatalf("unexpected authed response: %d %q", authedRec.Code, authedRec.Body.String())
	}
	_, sessCSRF, _ := strings.Cut(authedRec.Body.String(), "csrf=")

	if sessCookie.MaxAge != int(absoluteTimeout.Seconds()) {
		t.Fatal("session cookie must persist until the absolute session deadline")
	}
	for _, path := range []string{"/api/ai/models", "/api/ai/review"} {
		for _, token := range []string{"", sessCSRF} {
			req := httptest.NewRequest("POST", path, nil)
			req.AddCookie(sessCookie)
			req.Header.Set("X-CSRF-Token", token)
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			want := http.StatusForbidden
			if token != "" {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("authenticated %s with CSRF=%t: got %d, want %d", path, token != "", rec.Code, want)
			}
		}
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s: got %d, want 401", path, rec.Code)
		}
	}

	// 5. Logout invalidates session.
	badLogout := httptest.NewRequest("POST", "/logout", nil)
	badLogout.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, badLogout)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF: got %d, want 403", rec.Code)
	}
	outForm := url.Values{"csrf": {sessCSRF}}
	outReq := httptest.NewRequest("POST", "/logout", strings.NewReader(outForm.Encode()))
	outReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	outReq.AddCookie(sessCookie)
	outRec := httptest.NewRecorder()
	protected.ServeHTTP(outRec, outReq)
	if outRec.Code != http.StatusSeeOther {
		t.Fatalf("expected logout redirect, got %d", outRec.Code)
	}

	afterOut := httptest.NewRecorder()
	protected.ServeHTTP(afterOut, authedReq)
	if afterOut.Code != http.StatusSeeOther {
		t.Fatalf("expected revoked session to redirect, got %d", afterOut.Code)
	}

	// Clearing "Keep me signed in" must not leave a persistent browser cookie.
	form.Del("remember")
	shortReq := httptest.NewRequest("POST", "https://router/login", strings.NewReader(form.Encode()))
	shortReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	shortReq.AddCookie(csrfCookie)
	shortRec := httptest.NewRecorder()
	protected.ServeHTTP(shortRec, shortReq)
	shortCookie := responseCookie(t, shortRec, sessionCookieName)
	if shortCookie.MaxAge != 0 || !shortCookie.Expires.IsZero() {
		t.Fatal("expected a browser-session cookie when remembering is disabled")
	}

	// 6. Rate limiting triggers 429 after 5 failed attempts from same IP.
	for i := 0; i < 6; i++ {
		badForm := url.Values{"username": {"vyos"}, "password": {"wrong"}, "csrf": {csrfCookie.Value}}
		req := httptest.NewRequest("POST", "https://router/login", strings.NewReader(badForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", "192.168.1.99")
		req.AddCookie(csrfCookie)
		r := httptest.NewRecorder()
		protected.ServeHTTP(r, req)
		if i < 5 && r.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, r.Code)
		}
		if i == 5 && r.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt 6: expected 429 lockout, got %d", r.Code)
		}
	}

	// 7. Trusted-proxy mTLS client cert passes directly.
	mtlsReq := httptest.NewRequest("GET", "/interfaces", nil)
	mtlsReq.Header.Set("X-Client-Verify", "SUCCESS")
	mtlsReq.Header.Set("X-Client-DN", "CN=admin-laptop,O=VyOS")
	mtlsRec := httptest.NewRecorder()
	protected.ServeHTTP(mtlsRec, mtlsReq)
	if mtlsRec.Code != http.StatusOK || !strings.Contains(mtlsRec.Body.String(), "hello admin-laptop") {
		t.Fatalf("expected mTLS pass-through, got %d %q", mtlsRec.Code, mtlsRec.Body.String())
	}
}

func responseCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("missing %s cookie (status %d)", name, rec.Code)
	return nil
}

func TestRememberedCookieCannotOutliveServerSession(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name      string
		age, idle time.Duration
	}{
		{"idle", idleTimeout + time.Minute, idleTimeout + time.Minute},
		{"absolute", absoluteTimeout + time.Minute, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(Config{Mode: "vyos"})
			mgr.sessions["remembered"] = &session{user: "operator", created: now.Add(-tc.age), lastSeen: now.Add(-tc.idle)}
			req := httptest.NewRequest("GET", "/api/series", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "remembered"})
			rec := httptest.NewRecorder()
			mgr.Wrap(http.NotFoundHandler()).ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || len(mgr.sessions) != 0 {
				t.Fatalf("expired session: got status %d and %d remaining sessions", rec.Code, len(mgr.sessions))
			}
		})
	}
}

func TestCertificateOnlyModeDoesNotOfferPasswordLogin(t *testing.T) {
	mgr := NewManager(Config{Mode: "mtls"})
	h := mgr.Wrap(http.NotFoundHandler())
	for method, want := range map[string]int{"GET": http.StatusUnauthorized, "POST": http.StatusMethodNotAllowed} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/login", nil))
		if rec.Code != want || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s /login in certificate-only mode: got %d with %d cookies", method, rec.Code, len(rec.Result().Cookies()))
		}
	}
}

func TestProxyPasswordLoginRequiresHTTPS(t *testing.T) {
	h := NewManager(Config{Mode: "vyos", TrustProxy: true}).Wrap(http.NotFoundHandler())
	for _, method := range []string{"GET", "POST"} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/login", nil)
		r.Header.Set("X-Forwarded-Proto", "http")
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden || len(rec.Result().Cookies()) != 0 || strings.Contains(rec.Body.String(), "<form") {
			t.Errorf("%s /login through a plaintext proxy: expected 403 without cookies or a credential form, got %d", method, rec.Code)
		}
	}
}
