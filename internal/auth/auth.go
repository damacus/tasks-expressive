package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/store"
)

const (
	oidcTxnTTL      = 10 * time.Minute
	discoveryTimeout = 5 * time.Second
	userInfoTimeout = 3 * time.Second
)

type contextKey int

const sessionContextKey contextKey = 1

// SessionFromContext retrieves the authenticated session from a request context.
func SessionFromContext(ctx context.Context) (*store.SessionAuth, bool) {
	v, ok := ctx.Value(sessionContextKey).(*store.SessionAuth)
	return v, ok && v != nil
}

// Service implements generic OIDC Authorization Code + PKCE (S256), server-side sessions,
// optional local dev bypass, and dual-layer CSRF protection.
type Service struct {
	cfg        *config.Config
	store      store.Store
	logger     *slog.Logger
	httpClient *http.Client
	now        func() time.Time

	providerMu sync.Mutex
	provider   *oidc.Provider
}

// NewService constructs an auth Service. httpClient may be nil (defaults to 10s timeout client).
func NewService(cfg *config.Config, st store.Store, logger *slog.Logger, httpClient *http.Client) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Service{
		cfg:        cfg,
		store:      st,
		logger:     logger,
		httpClient: httpClient,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides time.Now for deterministic session renewal tests.
func (s *Service) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// WarmDiscovery performs a best-effort OIDC discovery at startup so misconfigurations
// surface in logs immediately without crash-looping the pod if the IdP starts later.
func (s *Service) WarmDiscovery(ctx context.Context) {
	if s.cfg.DevAuthBypass {
		s.logger.Warn("DEV_AUTH_BYPASS is enabled — local development authentication bypass active; NEVER use in production")
		return
	}
	dCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	if _, err := s.getProvider(dCtx); err != nil {
		s.logger.Warn("OIDC discovery unavailable at startup; will retry lazily on auth requests", "error", err)
	} else {
		s.logger.Info("OIDC provider discovery initialized", "issuer", s.cfg.OIDCIssuerURL)
	}
}

func (s *Service) getProvider(ctx context.Context) (*oidc.Provider, error) {
	s.providerMu.Lock()
	defer s.providerMu.Unlock()

	if s.provider != nil {
		return s.provider, nil
	}
	pCtx := oidc.ClientContext(ctx, s.httpClient)
	p, err := oidc.NewProvider(pCtx, s.cfg.OIDCIssuerURL)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	s.provider = p
	return p, nil
}

func (s *Service) sessionCookieName() string {
	if s.cfg.CookieSecure {
		return "__Host-tasks_session"
	}
	return "tasks_session"
}

func (s *Service) oidcCookieName() string {
	if s.cfg.CookieSecure {
		return "__Host-tasks_oidc"
	}
	return "tasks_oidc"
}

type oidcTransaction struct {
	State        string `json:"s"`
	Nonce        string `json:"n"`
	CodeVerifier string `json:"v"`
	RedirectURI  string `json:"r"`
	ReturnTo     string `json:"t"`
	ExpiresAt    int64  `json:"e"`
}

// HandleLogin initiates OIDC Authorization Code Flow with PKCE (S256), or creates a
// local dev session when DEV_AUTH_BYPASS=true.
func (s *Service) HandleLogin(w http.ResponseWriter, r *http.Request) {
	returnTo := sanitizeReturnTo(r.URL.Query().Get("return_to"))

	if s.cfg.DevAuthBypass {
		s.handleDevBypassLogin(w, r, returnTo)
		return
	}

	provider, err := s.getProvider(r.Context())
	if err != nil {
		s.logger.Error("OIDC discovery failed during login", "error", err)
		redirectAuthError(w, r, "provider_error")
		return
	}

	state, err := randomBase64URL(32)
	if err != nil {
		s.logger.Error("generate OIDC state", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}
	nonce, err := randomBase64URL(32)
	if err != nil {
		s.logger.Error("generate OIDC nonce", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}
	verifier := oauth2.GenerateVerifier()
	redirectURI := s.resolveRedirectURI(r)

	txn := oidcTransaction{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
		ReturnTo:     returnTo,
		ExpiresAt:    s.now().Add(oidcTxnTTL).Unix(),
	}
	sealed, err := s.sealTransaction(txn)
	if err != nil {
		s.logger.Error("seal OIDC transaction cookie", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     s.oidcCookieName(),
		Value:    sealed,
		Path:     "/",
		MaxAge:   int(oidcTxnTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})

	oauthCfg := s.oauthConfig(provider, redirectURI)
	authURL := oauthCfg.AuthCodeURL(
		state,
		oauth2.S256ChallengeOption(verifier),
		oidc.Nonce(nonce),
	)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Service) handleDevBypassLogin(w http.ResponseWriter, r *http.Request, returnTo string) {
	rawUser := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("user")))
	if rawUser == "" {
		rawUser = "dev"
	}
	var clean strings.Builder
	for _, ch := range rawUser {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			clean.WriteRune(ch)
		}
	}
	handle := clean.String()
	if handle == "" {
		handle = "dev"
	}
	display := strings.ToUpper(handle[:1]) + handle[1:]

	uwp, err := s.store.UpsertUser(r.Context(), store.UpsertUserInput{
		Sub:   "dev:" + handle,
		Email: handle + "@localhost",
		Name:  display,
	})
	if err != nil {
		s.logger.Error("dev bypass upsert user failed", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}
	if err := s.issueSession(r.Context(), w, uwp.User); err != nil {
		s.logger.Error("dev bypass issue session failed", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}
	http.Redirect(w, r, returnTo, http.StatusFound)
}

// HandleCallback completes OIDC Authorization Code + PKCE exchange, verifies ID token & nonce,
// falls back to UserInfo when profile claims are omitted, upserts the user, and sets a session cookie.
func (s *Service) HandleCallback(w http.ResponseWriter, r *http.Request) {
	// Always clear short-lived transaction cookie immediately.
	s.clearCookie(w, s.oidcCookieName())

	if s.cfg.DevAuthBypass {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	if idpErr := r.URL.Query().Get("error"); idpErr != "" {
		s.logger.Warn("OIDC provider returned error on callback", "error_code", idpErr)
		if idpErr == "access_denied" {
			redirectAuthError(w, r, "access_denied")
			return
		}
		redirectAuthError(w, r, "provider_error")
		return
	}

	cookie, err := r.Cookie(s.oidcCookieName())
	if err != nil || cookie.Value == "" {
		redirectAuthError(w, r, "state_mismatch")
		return
	}
	txn, err := s.openTransaction(cookie.Value)
	if err != nil {
		s.logger.Warn("failed to decrypt OIDC transaction cookie", "error", err)
		redirectAuthError(w, r, "state_mismatch")
		return
	}
	if s.now().Unix() > txn.ExpiresAt {
		redirectAuthError(w, r, "state_mismatch")
		return
	}

	// Verify callback host matches the encrypted transaction's redirect_uri host.
	if !s.callbackHostMatches(r, txn.RedirectURI) {
		s.logger.Warn("OIDC callback host mismatch", "expected_redirect_uri", txn.RedirectURI)
		redirectAuthError(w, r, "invalid_callback")
		return
	}

	gotState := r.URL.Query().Get("state")
	if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(txn.State)) != 1 {
		redirectAuthError(w, r, "state_mismatch")
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		redirectAuthError(w, r, "invalid_callback")
		return
	}

	provider, err := s.getProvider(r.Context())
	if err != nil {
		s.logger.Error("OIDC discovery failed during callback", "error", err)
		redirectAuthError(w, r, "provider_error")
		return
	}

	oauthCfg := s.oauthConfig(provider, txn.RedirectURI)
	exchangeCtx := oidc.ClientContext(r.Context(), s.httpClient)
	token, err := oauthCfg.Exchange(exchangeCtx, code, oauth2.VerifierOption(txn.CodeVerifier))
	if err != nil {
		s.logger.Warn("OIDC code exchange failed", "error", err)
		redirectAuthError(w, r, "provider_error")
		return
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		s.logger.Warn("OIDC token response missing id_token")
		redirectAuthError(w, r, "invalid_callback")
		return
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: s.cfg.OIDCClientID})
	idToken, err := verifier.Verify(exchangeCtx, rawIDToken)
	if err != nil {
		s.logger.Warn("OIDC id_token verification failed", "error", err)
		redirectAuthError(w, r, "invalid_callback")
		return
	}

	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(txn.Nonce)) != 1 {
		s.logger.Warn("OIDC nonce mismatch")
		redirectAuthError(w, r, "state_mismatch")
		return
	}

	var claims struct {
		Sub               string `json:"sub"`
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		GivenName         string `json:"given_name"`
		Picture           string `json:"picture"`
	}
	if err := idToken.Claims(&claims); err != nil {
		s.logger.Warn("decode id_token claims", "error", err)
		redirectAuthError(w, r, "invalid_callback")
		return
	}
	if claims.Sub == "" {
		claims.Sub = idToken.Subject
	}
	if claims.Sub == "" {
		redirectAuthError(w, r, "invalid_callback")
		return
	}

	displayName := firstNonEmpty(claims.Name, claims.PreferredUsername, claims.GivenName)
	email := claims.Email
	picture := claims.Picture

	// Many standard OIDC providers omit email/profile claims from the ID token
	// unless explicitly configured; perform a best-effort UserInfo fallback.
	if email == "" || displayName == "" {
		uiCtx, cancel := context.WithTimeout(exchangeCtx, userInfoTimeout)
		userInfo, uiErr := provider.UserInfo(uiCtx, oauth2.StaticTokenSource(token))
		cancel()
		if uiErr != nil {
			s.logger.Debug("OIDC UserInfo fallback skipped or failed", "error", uiErr)
		} else if userInfo != nil {
			// OIDC Core §5.3.4: UserInfo sub MUST match ID token sub before using claims.
			if subtle.ConstantTimeCompare([]byte(userInfo.Subject), []byte(claims.Sub)) != 1 {
				s.logger.Warn("OIDC UserInfo subject mismatch; ignoring UserInfo claims", "expected_sub", claims.Sub, "userinfo_sub", userInfo.Subject)
			} else {
				var uiClaims struct {
					Email             string `json:"email"`
					Name              string `json:"name"`
					PreferredUsername string `json:"preferred_username"`
					GivenName         string `json:"given_name"`
					Picture           string `json:"picture"`
				}
				if err := userInfo.Claims(&uiClaims); err == nil {
					if email == "" {
						email = firstNonEmpty(uiClaims.Email, userInfo.Email)
					}
					if displayName == "" {
						displayName = firstNonEmpty(uiClaims.Name, uiClaims.PreferredUsername, uiClaims.GivenName)
					}
					if picture == "" {
						picture = uiClaims.Picture
					}
				} else if email == "" && userInfo.Email != "" {
					email = userInfo.Email
				}
			}
		}
	}

	uwp, err := s.store.UpsertUser(r.Context(), store.UpsertUserInput{
		Sub:     claims.Sub,
		Email:   strings.TrimSpace(email),
		Name:    strings.TrimSpace(displayName),
		Picture: strings.TrimSpace(picture),
	})
	if err != nil {
		s.logger.Error("upsert user on OIDC callback failed", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}

	if err := s.issueSession(r.Context(), w, uwp.User); err != nil {
		s.logger.Error("create session on OIDC callback failed", "error", err)
		redirectAuthError(w, r, "server_error")
		return
	}

	http.Redirect(w, r, sanitizeReturnTo(txn.ReturnTo), http.StatusFound)
}

// HandleLogout deletes the server-side session and clears the session cookie.
func (s *Service) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.sessionCookieName()); err == nil && c.Value != "" {
		hash := s.hashSessionToken(c.Value)
		if err := s.store.DeleteSession(r.Context(), hash); err != nil {
			s.logger.Warn("failed to delete session during logout", "error", err)
		}
	}
	s.clearCookie(w, s.sessionCookieName())
	w.WriteHeader(http.StatusNoContent)
}

// RequireAuth verifies the session cookie, performs sliding renewal when due,
// and attaches *store.SessionAuth to the request context. Returns 401 JSON if unauthenticated.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(s.sessionCookieName())
		if err != nil || c.Value == "" {
			writeAuthJSONError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
			return
		}

		tokenHash := s.hashSessionToken(c.Value)
		authData, err := s.store.GetSessionAuth(r.Context(), tokenHash)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				s.logger.Error("lookup session failed", "error", err)
				writeAuthJSONError(w, http.StatusInternalServerError, "internal_error", "Session verification failed")
				return
			}
			writeAuthJSONError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
			return
		}

		now := s.now()
		if !authData.Session.ExpiresAt.After(now) {
			writeAuthJSONError(w, http.StatusUnauthorized, "unauthorized", "Session expired")
			return
		}

		// Sliding renewal after 24h elapsed, hard-capped at created_at + 30d.
		if now.Sub(authData.Session.LastSeenAt) >= config.SlidingRenewalThreshold {
			hardCap := authData.Session.CreatedAt.Add(config.MaxSessionAbsoluteAge)
			newExp := now.Add(s.cfg.SessionTTL)
			if newExp.After(hardCap) {
				newExp = hardCap
			}
			if newExp.After(authData.Session.ExpiresAt) || now.After(authData.Session.LastSeenAt) {
				if err := s.store.RenewSession(r.Context(), tokenHash, newExp, now); err != nil {
					s.logger.Warn("sliding session renewal failed", "error", err)
				} else {
					authData.Session.ExpiresAt = newExp
					authData.Session.LastSeenAt = now
					s.setSessionCookie(w, c.Value, newExp)
				}
			}
		}

		ctx := context.WithValue(r.Context(), sessionContextKey, authData)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireCSRF enforces dual-layer CSRF protection on mutating requests (POST/PUT/PATCH/DELETE):
//  1. Fetch Metadata (`Sec-Fetch-Site: same-origin`) or allowlisted `Origin`/`Referer`.
//  2. Custom request header (`X-Requested-With: fetch`) blocking simple cross-site HTML forms.
func (s *Service) RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "fetch") {
			writeAuthJSONError(w, http.StatusForbidden, "csrf_rejected", "Missing required request header")
			return
		}

		if secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); secFetchSite != "" {
			if secFetchSite != "same-origin" {
				writeAuthJSONError(w, http.StatusForbidden, "csrf_rejected", "Cross-site request blocked")
				return
			}
		} else {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin == "" {
				origin = strings.TrimSpace(r.Header.Get("Referer"))
			}
			if !s.isAllowedOrigin(r, origin) {
				writeAuthJSONError(w, http.StatusForbidden, "csrf_rejected", "Origin not allowed")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Service) isAllowedOrigin(r *http.Request, raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	norm := config.NormalizeOrigin(u)
	if _, ok := s.cfg.AllowedOrigins[norm]; ok {
		return true
	}
	// Allow exact match with the request's own Host in local dev/test harnesses.
	if s.cfg.DevAuthBypass {
		reqHost := config.NormalizeHost(r.Host)
		if config.NormalizeHost(u.Host) == reqHost {
			return true
		}
	}
	return false
}

func (s *Service) oauthConfig(provider *oidc.Provider, redirectURI string) *oauth2.Config {
	ep := provider.Endpoint()
	if s.cfg.OIDCClientSecret == "" {
		// RFC 6749 §2.3.1 / Zitadel public PKCE clients (auth method NONE):
		// send client_id in POST form params rather than probing HTTP Basic Auth.
		ep.AuthStyle = oauth2.AuthStyleInParams
	}
	return &oauth2.Config{
		ClientID:     s.cfg.OIDCClientID,
		ClientSecret: s.cfg.OIDCClientSecret, // empty for public PKCE clients
		RedirectURL:  redirectURI,
		Endpoint:     ep,
		Scopes:       s.cfg.OIDCScopes,
	}
}

func (s *Service) resolveRedirectURI(r *http.Request) string {
	host := s.requestHost(r)
	if uri, ok := s.cfg.RedirectByHost[host]; ok {
		return uri
	}
	return s.cfg.OIDCRedirectURL
}

func (s *Service) callbackHostMatches(r *http.Request, expectedRedirectURI string) bool {
	u, err := url.Parse(expectedRedirectURI)
	if err != nil {
		return false
	}
	return s.requestHost(r) == config.NormalizeHost(u.Host)
}

func (s *Service) requestHost(r *http.Request) string {
	if s.cfg.TrustProxyHeaders {
		if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
			return config.NormalizeHost(xfh)
		}
	}
	return config.NormalizeHost(r.Host)
}

func (s *Service) issueSession(ctx context.Context, w http.ResponseWriter, user store.User) error {
	rawToken, err := randomBase64URL(32)
	if err != nil {
		return fmt.Errorf("generate session token: %w", err)
	}
	now := s.now()
	expiresAt := now.Add(s.cfg.SessionTTL)
	sess := store.Session{
		TokenHash:  s.hashSessionToken(rawToken),
		UserID:     user.ID,
		OIDCSub:    user.Sub,
		ExpiresAt:  expiresAt,
		CreatedAt:  now,
		LastSeenAt: now,
	}
	if err := s.store.CreateSession(ctx, sess); err != nil {
		return err
	}
	s.setSessionCookie(w, rawToken, expiresAt)
	return nil
}

func (s *Service) setSessionCookie(w http.ResponseWriter, rawToken string, expiresAt time.Time) {
	maxAge := int(expiresAt.Sub(s.now()).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName(),
		Value:    rawToken,
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Service) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Service) hashSessionToken(rawToken string) []byte {
	mac := hmac.New(sha256.New, s.cfg.SessionHMACKey)
	mac.Write([]byte(rawToken))
	return mac.Sum(nil)
}

func (s *Service) sealTransaction(txn oidcTransaction) (string, error) {
	plaintext, err := json.Marshal(txn)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.cfg.OIDCCookieAEADKey)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := aead.Seal(nonce, nonce, plaintext, []byte("tasks-expressive-oidc-txn-v1"))
	return base64.RawURLEncoding.EncodeToString(ciphertext), nil
}

func (s *Service) openTransaction(encoded string) (oidcTransaction, error) {
	var txn oidcTransaction
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return txn, err
	}
	block, err := aes.NewCipher(s.cfg.OIDCCookieAEADKey)
	if err != nil {
		return txn, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return txn, err
	}
	if len(raw) < aead.NonceSize() {
		return txn, errors.New("ciphertext too short")
	}
	nonce, ciphertext := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte("tasks-expressive-oidc-txn-v1"))
	if err != nil {
		return txn, err
	}
	if err := json.Unmarshal(plaintext, &txn); err != nil {
		return txn, err
	}
	return txn, nil
}

func randomBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func sanitizeReturnTo(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") {
		return "/"
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "/"
		}
	}
	return raw
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func redirectAuthError(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/?auth_error="+url.QueryEscape(code), http.StatusFound)
}

func writeAuthJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}
