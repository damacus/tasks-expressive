package auth_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/auth/oidctest"
	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/store"
)

func mustConfig(t *testing.T, env map[string]string) *config.Config {
	t.Helper()
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("LoadFromLookup: %v", err)
	}
	return cfg
}

func TestOIDCPKCEFlowWithUserInfoFallbackAndSlidingRenewal(t *testing.T) {
	idp, err := oidctest.NewServer()
	if err != nil {
		t.Fatalf("oidctest.NewServer: %v", err)
	}
	defer idp.Close()

	// Simulate a Zitadel public PKCE IdP (rejects Basic Auth) that omits email/name from ID token
	// so both AuthStyleInParams and UserInfo fallback are exercised.
	idp.SetNextIdentity(oidctest.Identity{
		Sub:             "sub-oidc-42",
		Email:           "jordan@example.org",
		Name:            "Jordan Doe",
		Picture:         "https://idp.example.org/avatars/jordan.png",
		OmitProfileInID: true,
		RejectBasicAuth: true,
	})

	cfg := mustConfig(t, map[string]string{
		"DATABASE_URL":               "postgres://localhost/tasks",
		"OIDC_ISSUER_URL":            idp.IssuerURL(),
		"OIDC_CLIENT_ID":             "tasks-public-client",
		"OIDC_REDIRECT_URL":          "https://tasks.ironstone.casa/auth/callback",
		"OIDC_ALLOWED_REDIRECT_URLS": "https://tasks.damacus.io/auth/callback",
		"SESSION_SECRET":             strings.Repeat("s", 32),
		"COOKIE_SECURE":              "true",
	})

	st := store.NewMemoryStore()
	svc := auth.NewService(cfg, st, nil, idp.HTTPServer.Client())

	baseTime := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	now := baseTime
	svc.SetClock(func() time.Time { return now })

	// 1. Login via secondary allowed hostname (tasks.damacus.io) behind reverse proxy
	loginReq := httptest.NewRequest(http.MethodGet, "http://internal-pod:8080/auth/login?return_to=/", nil)
	loginReq.Header.Set("X-Forwarded-Host", "Tasks.Damacus.IO:443, proxy.local")
	loginRec := httptest.NewRecorder()
	svc.HandleLogin(loginRec, loginReq)

	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/login, got %d", loginRec.Code)
	}
	authLoc := loginRec.Header().Get("Location")
	if !strings.Contains(authLoc, "code_challenge_method=S256") || !strings.Contains(authLoc, url.QueryEscape("https://tasks.damacus.io/auth/callback")) {
		t.Fatalf("unexpected authorize URL: %s", authLoc)
	}
	oidcCookies := loginRec.Result().Cookies()
	if len(oidcCookies) != 1 || oidcCookies[0].Name != "__Host-tasks_oidc" || !oidcCookies[0].Secure || !oidcCookies[0].HttpOnly {
		t.Fatalf("unexpected OIDC cookie: %+v", oidcCookies)
	}

	// 2. Follow authorize redirect at mock IdP (do not auto-follow redirect back)
	idpClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	idpResp, err := idpClient.Get(authLoc)
	if err != nil {
		t.Fatalf("GET mock authorize: %v", err)
	}
	idpResp.Body.Close()
	if idpResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 from mock IdP authorize, got %d", idpResp.StatusCode)
	}
	cbURL := idpResp.Header.Get("Location")

	// 3. Verify host mismatch is rejected on callback
	badHostReq := httptest.NewRequest(http.MethodGet, cbURL, nil)
	badHostReq.Header.Set("X-Forwarded-Host", "tasks.ironstone.casa")
	badHostReq.AddCookie(oidcCookies[0])
	badHostRec := httptest.NewRecorder()
	svc.HandleCallback(badHostRec, badHostReq)
	if !strings.Contains(badHostRec.Header().Get("Location"), "auth_error=invalid_callback") {
		t.Fatalf("expected invalid_callback redirect, got %q", badHostRec.Header().Get("Location"))
	}

	// 4. Complete callback on matching host
	cbReq := httptest.NewRequest(http.MethodGet, cbURL, nil)
	cbReq.Header.Set("X-Forwarded-Host", "tasks.damacus.io")
	cbReq.AddCookie(oidcCookies[0])
	cbRec := httptest.NewRecorder()
	svc.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d -> %q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if got := idp.TokenRequestCount(); got != 1 {
		t.Fatalf("expected exactly 1 token endpoint request for public PKCE client, got %d", got)
	}

	var sessionCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == "__Host-tasks_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" || !sessionCookie.Secure || !sessionCookie.HttpOnly {
		t.Fatalf("missing or insecure session cookie: %+v", cbRec.Result().Cookies())
	}

	// 5. Verify authenticated handler sees UserInfo-backfilled profile
	var seen *store.SessionAuth
	protected := svc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sa, ok := auth.SessionFromContext(r.Context())
		if !ok {
			t.Fatal("missing session in context")
		}
		seen = sa
		w.WriteHeader(http.StatusOK)
	}))

	meReq := httptest.NewRequest(http.MethodGet, "https://tasks.damacus.io/api/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	protected.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/me, got %d", meRec.Code)
	}
	if seen.User.Sub != "sub-oidc-42" || seen.User.Email != "jordan@example.org" || seen.User.Name != "Jordan Doe" {
		t.Fatalf("UserInfo fallback claims missing: %+v", seen.User)
	}

	// 6. Advance clock by 25h and verify sliding renewal re-issues Set-Cookie
	now = baseTime.Add(25 * time.Hour)
	renewReq := httptest.NewRequest(http.MethodGet, "https://tasks.damacus.io/api/me", nil)
	renewReq.AddCookie(sessionCookie)
	renewRec := httptest.NewRecorder()
	protected.ServeHTTP(renewRec, renewReq)
	if renewRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after 25h, got %d", renewRec.Code)
	}
	if len(renewRec.Result().Cookies()) != 1 || renewRec.Result().Cookies()[0].Name != "__Host-tasks_session" {
		t.Fatalf("expected Set-Cookie re-issued on sliding renewal, got %+v", renewRec.Result().Cookies())
	}

	// 7. Logout revokes session
	logoutReq := httptest.NewRequest(http.MethodPost, "https://tasks.damacus.io/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	svc.HandleLogout(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on logout, got %d", logoutRec.Code)
	}

	afterReq := httptest.NewRequest(http.MethodGet, "https://tasks.damacus.io/api/me", nil)
	afterReq.AddCookie(sessionCookie)
	afterRec := httptest.NewRecorder()
	protected.ServeHTTP(afterRec, afterReq)
	if afterRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterRec.Code)
	}
}

func TestCSRFMiddleware(t *testing.T) {
	cfg := mustConfig(t, map[string]string{
		"DATABASE_URL":      "postgres://localhost/tasks",
		"OIDC_ISSUER_URL":   "https://idp.example.com",
		"OIDC_CLIENT_ID":    "client",
		"OIDC_REDIRECT_URL": "https://tasks.ironstone.casa/auth/callback",
		"SESSION_SECRET":    strings.Repeat("k", 32),
	})
	svc := auth.NewService(cfg, store.NewMemoryStore(), nil, nil)
	h := svc.RequireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Missing X-Requested-With -> 403
	r1 := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	r1.Header.Set("Sec-Fetch-Site", "same-origin")
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, r1)
	if w1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Requested-With, got %d", w1.Code)
	}

	// Cross-site Sec-Fetch-Site -> 403
	r2 := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	r2.Header.Set("X-Requested-With", "fetch")
	r2.Header.Set("Sec-Fetch-Site", "cross-site")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site Sec-Fetch-Site, got %d", w2.Code)
	}

	// Same-origin Sec-Fetch-Site + X-Requested-With -> 204
	r3 := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	r3.Header.Set("X-Requested-With", "fetch")
	r3.Header.Set("Sec-Fetch-Site", "same-origin")
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on valid CSRF headers, got %d", w3.Code)
	}

	// Fallback Origin check when Sec-Fetch-Site absent
	r4 := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	r4.Header.Set("X-Requested-With", "fetch")
	r4.Header.Set("Origin", "https://tasks.ironstone.casa")
	w4 := httptest.NewRecorder()
	h.ServeHTTP(w4, r4)
	if w4.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on allowlisted Origin, got %d", w4.Code)
	}

	r5 := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	r5.Header.Set("X-Requested-With", "fetch")
	r5.Header.Set("Origin", "https://evil.example.com")
	w5 := httptest.NewRecorder()
	h.ServeHTTP(w5, r5)
	if w5.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disallowed Origin, got %d", w5.Code)
	}
}

func TestDevAuthBypassMultiUser(t *testing.T) {
	cfg := mustConfig(t, map[string]string{
		"DATABASE_URL":    "postgres://localhost/tasks",
		"SESSION_SECRET":  strings.Repeat("d", 32),
		"DEV_AUTH_BYPASS": "true",
		"COOKIE_SECURE":   "false",
	})
	st := store.NewMemoryStore()
	svc := auth.NewService(cfg, st, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "http://localhost:8080/auth/login?user=alice", nil)
	rec := httptest.NewRecorder()
	svc.HandleLogin(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "tasks_session" {
		t.Fatalf("expected tasks_session cookie, got %+v", cookies)
	}
}

func TestOIDCUserInfoSubjectMismatchIgnored(t *testing.T) {
	idp, err := oidctest.NewServer()
	if err != nil {
		t.Fatalf("oidctest.NewServer: %v", err)
	}
	defer idp.Close()

	idp.SetNextIdentity(oidctest.Identity{
		Sub:             "sub-expected",
		UserInfoSub:     "sub-different-user",
		Email:           "spoofed@example.org",
		Name:            "Spoofed Name",
		Picture:         "https://idp.example.org/spoofed.png",
		OmitProfileInID: true,
		RejectBasicAuth: true,
	})

	cfg := mustConfig(t, map[string]string{
		"DATABASE_URL":      "postgres://localhost/tasks",
		"OIDC_ISSUER_URL":   idp.IssuerURL(),
		"OIDC_CLIENT_ID":    "tasks-public-client",
		"OIDC_REDIRECT_URL": "http://localhost:8080/auth/callback",
		"SESSION_SECRET":    strings.Repeat("u", 32),
		"COOKIE_SECURE":     "false",
	})

	st := store.NewMemoryStore()
	svc := auth.NewService(cfg, st, nil, idp.HTTPServer.Client())

	loginReq := httptest.NewRequest(http.MethodGet, "http://localhost:8080/auth/login", nil)
	loginRec := httptest.NewRecorder()
	svc.HandleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/login, got %d", loginRec.Code)
	}

	idpClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	idpResp, err := idpClient.Get(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("GET mock authorize: %v", err)
	}
	idpResp.Body.Close()

	cbReq := httptest.NewRequest(http.MethodGet, idpResp.Header.Get("Location"), nil)
	for _, c := range loginRec.Result().Cookies() {
		cbReq.AddCookie(c)
	}
	cbRec := httptest.NewRecorder()
	svc.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d -> %q", cbRec.Code, cbRec.Header().Get("Location"))
	}

	var sessionCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == "tasks_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("missing tasks_session cookie")
	}

	var seen *store.SessionAuth
	protected := svc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = auth.SessionFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	meReq := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	protected.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK || seen == nil {
		t.Fatalf("expected 200 on /api/me, got %d", meRec.Code)
	}
	if seen.User.Sub != "sub-expected" {
		t.Fatalf("expected sub-expected, got %q", seen.User.Sub)
	}
	if seen.User.Email != "" || seen.User.Name != "" || seen.User.Picture != "" {
		t.Fatalf("mismatched UserInfo claims must not be merged, got %+v", seen.User)
	}
}

func TestOIDCConfidentialClientBasicAuthWithPKCE(t *testing.T) {
	idp, err := oidctest.NewServer()
	if err != nil {
		t.Fatalf("oidctest.NewServer: %v", err)
	}
	defer idp.Close()

	idp.SetNextIdentity(oidctest.Identity{
		Sub:            "sub-conf-1",
		Email:          "conf@example.org",
		Name:           "Confidential User",
		ExpectedSecret: "super-secret-value",
	})

	cfg := mustConfig(t, map[string]string{
		"DATABASE_URL":       "postgres://localhost/tasks",
		"OIDC_ISSUER_URL":    idp.IssuerURL(),
		"OIDC_CLIENT_ID":     "tasks-web-client",
		"OIDC_CLIENT_SECRET": "super-secret-value",
		"OIDC_REDIRECT_URL":  "https://tasks.ironstone.casa/auth/callback",
		"SESSION_SECRET":     strings.Repeat("c", 32),
		"COOKIE_SECURE":      "true",
	})

	st := store.NewMemoryStore()
	svc := auth.NewService(cfg, st, nil, idp.HTTPServer.Client())

	loginReq := httptest.NewRequest(http.MethodGet, "http://internal:8080/auth/login", nil)
	loginReq.Header.Set("X-Forwarded-Host", "tasks.ironstone.casa")
	loginRec := httptest.NewRecorder()
	svc.HandleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/login, got %d", loginRec.Code)
	}

	idpClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	idpResp, err := idpClient.Get(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("GET mock authorize: %v", err)
	}
	idpResp.Body.Close()

	cbReq := httptest.NewRequest(http.MethodGet, idpResp.Header.Get("Location"), nil)
	cbReq.Header.Set("X-Forwarded-Host", "tasks.ironstone.casa")
	for _, c := range loginRec.Result().Cookies() {
		cbReq.AddCookie(c)
	}
	cbRec := httptest.NewRecorder()
	svc.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d -> %q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if got := idp.TokenRequestCount(); got != 1 {
		t.Fatalf("expected 1 token request for confidential Basic client, got %d", got)
	}
}
