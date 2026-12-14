package config

import (
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPort               = 8080
	DefaultSessionTTL         = 168 * time.Hour // 7 days
	MaxSessionAbsoluteAge     = 30 * 24 * time.Hour
	SlidingRenewalThreshold   = 24 * time.Hour
	MinSessionSecretBytes     = 32
	DefaultGoogleSyncInterval = 2 * time.Minute
)

// Config holds validated runtime configuration loaded from environment variables.
type Config struct {
	DatabaseURL string

	OIDCIssuerURL           string
	OIDCClientID            string
	OIDCClientSecret        string
	OIDCRedirectURL         string
	OIDCAllowedRedirectURLs []string
	OIDCScopes              []string

	SessionSecret       string
	SessionHMACKey      []byte
	OIDCCookieAEADKey   []byte
	GoogleTokenAEADKey  []byte
	GoogleCookieAEADKey []byte

	GoogleOAuthClientID     string
	GoogleOAuthClientSecret string
	GoogleOAuthRedirectURL  string
	GoogleSyncInterval      time.Duration

	Port              int
	ListenAddr        string
	SessionTTL        time.Duration
	CookieSecure      bool
	TrustProxyHeaders bool
	AutoMigrate       bool
	DevAuthBypass     bool

	// AllowedOrigins contains normalized scheme://host[:port] origins permitted by CSRF checks.
	AllowedOrigins map[string]struct{}
	// RedirectByHost maps normalized host -> exact pre-registered OIDC redirect URL.
	RedirectByHost map[string]string
}

// Load reads and validates configuration from os.LookupEnv.
func Load() (*Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup reads and validates configuration using a custom lookup function (for testing).
func LoadFromLookup(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}

	var errs []error
	cfg := &Config{
		DatabaseURL:             get("DATABASE_URL"),
		OIDCIssuerURL:           strings.TrimRight(get("OIDC_ISSUER_URL"), "/"),
		OIDCClientID:            get("OIDC_CLIENT_ID"),
		OIDCClientSecret:        get("OIDC_CLIENT_SECRET"),
		OIDCRedirectURL:         get("OIDC_REDIRECT_URL"),
		GoogleOAuthClientID:     get("GOOGLE_OAUTH_CLIENT_ID"),
		GoogleOAuthClientSecret: get("GOOGLE_OAUTH_CLIENT_SECRET"),
		GoogleOAuthRedirectURL:  get("GOOGLE_OAUTH_REDIRECT_URL"),
		GoogleSyncInterval:      DefaultGoogleSyncInterval,
		SessionSecret:           get("SESSION_SECRET"),
		Port:                    DefaultPort,
		SessionTTL:              DefaultSessionTTL,
		CookieSecure:            true,
		TrustProxyHeaders:       true,
		AutoMigrate:             true,
		AllowedOrigins:          make(map[string]struct{}),
		RedirectByHost:          make(map[string]string),
	}

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	if v := get("PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			errs = append(errs, fmt.Errorf("PORT must be a valid TCP port (1-65535), got %q", v))
		} else {
			cfg.Port = p
		}
	}
	cfg.ListenAddr = fmt.Sprintf(":%d", cfg.Port)

	if v := get("SESSION_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > MaxSessionAbsoluteAge {
			errs = append(errs, fmt.Errorf("SESSION_TTL must be a positive duration <= %s, got %q", MaxSessionAbsoluteAge, v))
		} else {
			cfg.SessionTTL = d
		}
	}

	parseBoolEnv := func(key string, dst *bool) {
		if v := get(key); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s must be a boolean, got %q", key, v))
				return
			}
			*dst = b
		}
	}
	parseBoolEnv("COOKIE_SECURE", &cfg.CookieSecure)
	parseBoolEnv("TRUST_PROXY_HEADERS", &cfg.TrustProxyHeaders)
	parseBoolEnv("AUTO_MIGRATE", &cfg.AutoMigrate)
	parseBoolEnv("DEV_AUTH_BYPASS", &cfg.DevAuthBypass)

	// Guard against accidentally enabling DEV_AUTH_BYPASS in production OIDC environments.
	if cfg.DevAuthBypass && cfg.OIDCIssuerURL != "" {
		errs = append(errs, errors.New("DEV_AUTH_BYPASS=true cannot be combined with OIDC_ISSUER_URL"))
	}

	if len(cfg.SessionSecret) < MinSessionSecretBytes {
		errs = append(errs, fmt.Errorf("SESSION_SECRET is required and must be at least %d bytes", MinSessionSecretBytes))
	} else {
		hmacKey, err := hkdf.Key(sha256.New, []byte(cfg.SessionSecret), nil, "tasks-expressive/session-hmac/v1", 32)
		if err != nil {
			errs = append(errs, fmt.Errorf("derive session HMAC key: %w", err))
		}
		aeadKey, err := hkdf.Key(sha256.New, []byte(cfg.SessionSecret), nil, "tasks-expressive/oidc-cookie-aead/v1", 32)
		if err != nil {
			errs = append(errs, fmt.Errorf("derive OIDC cookie AEAD key: %w", err))
		}
		googleTokenKey, err := hkdf.Key(sha256.New, []byte(cfg.SessionSecret), nil, "tasks-expressive-google-tokens-v1", 32)
		if err != nil {
			errs = append(errs, fmt.Errorf("derive Google token AEAD key: %w", err))
		}
		googleCookieKey, err := hkdf.Key(sha256.New, []byte(cfg.SessionSecret), nil, "tasks-expressive-google-cookie-v1", 32)
		if err != nil {
			errs = append(errs, fmt.Errorf("derive Google cookie AEAD key: %w", err))
		}
		cfg.SessionHMACKey = hmacKey
		cfg.OIDCCookieAEADKey = aeadKey
		cfg.GoogleTokenAEADKey = googleTokenKey
		cfg.GoogleCookieAEADKey = googleCookieKey
	}

	if v := get("GOOGLE_SYNC_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("GOOGLE_SYNC_INTERVAL must be a positive duration, got %q", v))
		} else {
			cfg.GoogleSyncInterval = d
		}
	}

	// Optional Google Tasks OAuth configuration: either all unset (disabled) or all three set.
	googleFieldsSet := 0
	if cfg.GoogleOAuthClientID != "" {
		googleFieldsSet++
	}
	if cfg.GoogleOAuthClientSecret != "" {
		googleFieldsSet++
	}
	if cfg.GoogleOAuthRedirectURL != "" {
		googleFieldsSet++
	}
	if googleFieldsSet > 0 && googleFieldsSet < 3 {
		errs = append(errs, errors.New("GOOGLE_OAUTH_CLIENT_ID, GOOGLE_OAUTH_CLIENT_SECRET, and GOOGLE_OAUTH_REDIRECT_URL must all be set together to enable Google Tasks sync"))
	} else if cfg.GoogleOAuthRedirectURL != "" {
		u, err := parseHTTPURL(cfg.GoogleOAuthRedirectURL)
		if err != nil {
			errs = append(errs, fmt.Errorf("GOOGLE_OAUTH_REDIRECT_URL invalid: %w", err))
		} else {
			cfg.AllowedOrigins[NormalizeOrigin(u)] = struct{}{}
		}
	}

	// OIDC scopes
	if rawScopes := get("OIDC_SCOPES"); rawScopes != "" {
		fields := strings.FieldsFunc(rawScopes, func(r rune) bool {
			return r == ' ' || r == ',' || r == '\t'
		})
		seen := make(map[string]struct{}, len(fields))
		for _, s := range fields {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; !ok {
				seen[s] = struct{}{}
				cfg.OIDCScopes = append(cfg.OIDCScopes, s)
			}
		}
	}
	if len(cfg.OIDCScopes) == 0 {
		cfg.OIDCScopes = []string{"openid", "profile", "email"}
	} else if !containsString(cfg.OIDCScopes, "openid") {
		cfg.OIDCScopes = append([]string{"openid"}, cfg.OIDCScopes...)
	}

	if !cfg.DevAuthBypass {
		if cfg.OIDCIssuerURL == "" {
			errs = append(errs, errors.New("OIDC_ISSUER_URL is required (unless DEV_AUTH_BYPASS=true)"))
		} else if _, err := parseHTTPURL(cfg.OIDCIssuerURL); err != nil {
			errs = append(errs, fmt.Errorf("OIDC_ISSUER_URL invalid: %w", err))
		}
		if cfg.OIDCClientID == "" {
			errs = append(errs, errors.New("OIDC_CLIENT_ID is required (unless DEV_AUTH_BYPASS=true)"))
		}
		if cfg.OIDCRedirectURL == "" {
			errs = append(errs, errors.New("OIDC_REDIRECT_URL is required (unless DEV_AUTH_BYPASS=true)"))
		}
	}

	// Parse primary & allowlisted redirect URLs (used for both OIDC host matching and CSRF origins).
	registerRedirect := func(raw string, envName string) {
		if raw == "" {
			return
		}
		u, err := parseHTTPURL(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s contains invalid URL %q: %w", envName, raw, err))
			return
		}
		normHost := NormalizeHost(u.Host)
		origin := NormalizeOrigin(u)
		cfg.AllowedOrigins[origin] = struct{}{}
		if _, exists := cfg.RedirectByHost[normHost]; !exists {
			cfg.RedirectByHost[normHost] = raw
			cfg.OIDCAllowedRedirectURLs = append(cfg.OIDCAllowedRedirectURLs, raw)
		}
	}

	registerRedirect(cfg.OIDCRedirectURL, "OIDC_REDIRECT_URL")
	if extra := get("OIDC_ALLOWED_REDIRECT_URLS"); extra != "" {
		for _, part := range strings.Split(extra, ",") {
			registerRedirect(strings.TrimSpace(part), "OIDC_ALLOWED_REDIRECT_URLS")
		}
	}

	if cfg.DevAuthBypass && len(cfg.AllowedOrigins) == 0 {
		cfg.AllowedOrigins[fmt.Sprintf("http://localhost:%d", cfg.Port)] = struct{}{}
		cfg.AllowedOrigins[fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)] = struct{}{}
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cfg, nil
}

// GoogleSyncEnabled reports whether Google Tasks OAuth integration is configured.
func (c *Config) GoogleSyncEnabled() bool {
	return c != nil &&
		c.GoogleOAuthClientID != "" &&
		c.GoogleOAuthClientSecret != "" &&
		c.GoogleOAuthRedirectURL != ""
}

// NormalizeHost normalizes an HTTP Host or X-Forwarded-Host header value:
// takes the first comma-separated item, trims whitespace, lowercases, and strips default :80/:443 ports.
func NormalizeHost(raw string) string {
	if idx := strings.IndexByte(raw, ','); idx >= 0 {
		raw = raw[:idx]
	}
	host := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasSuffix(host, ":443") {
		host = strings.TrimSuffix(host, ":443")
	} else if strings.HasSuffix(host, ":80") {
		host = strings.TrimSuffix(host, ":80")
	}
	return host
}

// NormalizeOrigin formats a URL into canonical lowercase scheme://host[:non-default-port].
func NormalizeOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if scheme == "https" && strings.HasSuffix(host, ":443") {
		host = strings.TrimSuffix(host, ":443")
	} else if scheme == "http" && strings.HasSuffix(host, ":80") {
		host = strings.TrimSuffix(host, ":80")
	}
	return scheme + "://" + host
}

func parseHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("must be an absolute http or https URL with host")
	}
	return u, nil
}

func containsString(items []string, target string) bool {
	for _, s := range items {
		if s == target {
			return true
		}
	}
	return false
}
