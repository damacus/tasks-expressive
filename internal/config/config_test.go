package config

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadValidOIDCConfig(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":               "postgres://user:pass@localhost:5432/tasks?sslmode=disable",
		"OIDC_ISSUER_URL":            "https://idp.example.com/",
		"OIDC_CLIENT_ID":             "tasks-client",
		"OIDC_REDIRECT_URL":          "https://tasks.ironstone.casa/auth/callback",
		"OIDC_ALLOWED_REDIRECT_URLS": "https://tasks.damacus.io:443/auth/callback",
		"SESSION_SECRET":             strings.Repeat("a", 32),
		"PORT":                       "9090",
		"SESSION_TTL":                "48h",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.OIDCIssuerURL != "https://idp.example.com" {
		t.Fatalf("expected trimmed issuer, got %q", cfg.OIDCIssuerURL)
	}
	if cfg.Port != 9090 || cfg.ListenAddr != ":9090" {
		t.Fatalf("unexpected port/listen addr: %d / %s", cfg.Port, cfg.ListenAddr)
	}
	if cfg.SessionTTL != 48*time.Hour {
		t.Fatalf("unexpected session ttl: %v", cfg.SessionTTL)
	}
	if len(cfg.SessionHMACKey) != 32 || len(cfg.OIDCCookieAEADKey) != 32 {
		t.Fatalf("expected 32-byte derived keys")
	}
	if bytes.Equal(cfg.SessionHMACKey, cfg.OIDCCookieAEADKey) {
		t.Fatalf("derived HKDF keys must be distinct")
	}
	if got := cfg.RedirectByHost["tasks.ironstone.casa"]; got != "https://tasks.ironstone.casa/auth/callback" {
		t.Fatalf("missing primary redirect mapping: %q", got)
	}
	if got := cfg.RedirectByHost["tasks.damacus.io"]; got != "https://tasks.damacus.io:443/auth/callback" {
		t.Fatalf("missing secondary redirect mapping: %q", got)
	}
	if _, ok := cfg.AllowedOrigins["https://tasks.damacus.io"]; !ok {
		t.Fatalf("expected normalized origin https://tasks.damacus.io in %v", cfg.AllowedOrigins)
	}
}

func TestDevAuthBypassGuards(t *testing.T) {
	// Must fail if OIDC_ISSUER_URL is set alongside DEV_AUTH_BYPASS=true.
	_, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":    "postgres://localhost/tasks",
		"SESSION_SECRET":  strings.Repeat("x", 32),
		"DEV_AUTH_BYPASS": "true",
		"OIDC_ISSUER_URL": "https://idp.example.com",
	}))
	if err == nil || !strings.Contains(err.Error(), "DEV_AUTH_BYPASS=true cannot be combined") {
		t.Fatalf("expected DEV_AUTH_BYPASS guard error, got: %v", err)
	}

	// Valid dev bypass without OIDC env vars.
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":    "postgres://localhost/tasks",
		"SESSION_SECRET":  strings.Repeat("x", 32),
		"DEV_AUTH_BYPASS": "true",
		"COOKIE_SECURE":   "false",
	}))
	if err != nil {
		t.Fatalf("unexpected error in valid dev bypass: %v", err)
	}
	if !cfg.DevAuthBypass || cfg.CookieSecure {
		t.Fatalf("unexpected dev bypass flags: %+v", cfg)
	}
	if _, ok := cfg.AllowedOrigins["http://localhost:8080"]; !ok {
		t.Fatalf("expected localhost origin in dev bypass mode")
	}
}

func TestShortSessionSecretRejected(t *testing.T) {
	_, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":    "postgres://localhost/tasks",
		"SESSION_SECRET":  "too-short",
		"DEV_AUTH_BYPASS": "true",
	}))
	if err == nil || !strings.Contains(err.Error(), "SESSION_SECRET") {
		t.Fatalf("expected SESSION_SECRET validation error, got: %v", err)
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"Tasks.Ironstone.Casa:443":                   "tasks.ironstone.casa",
		"tasks.damacus.io:443, proxy.internal:8080":  "tasks.damacus.io",
		"localhost:8080":                             "localhost:8080",
		"example.com:80":                             "example.com",
	}
	for in, want := range cases {
		if got := NormalizeHost(in); got != want {
			t.Errorf("NormalizeHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGoogleSyncConfig(t *testing.T) {
	// Disabled by default when unset
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":    "postgres://localhost/tasks",
		"SESSION_SECRET":  strings.Repeat("k", 32),
		"DEV_AUTH_BYPASS": "true",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.GoogleSyncEnabled() {
		t.Fatalf("expected GoogleSyncEnabled=false when env vars unset")
	}
	if cfg.GoogleSyncInterval != DefaultGoogleSyncInterval {
		t.Fatalf("expected default GoogleSyncInterval %v, got %v", DefaultGoogleSyncInterval, cfg.GoogleSyncInterval)
	}
	if len(cfg.GoogleTokenAEADKey) != 32 || len(cfg.GoogleCookieAEADKey) != 32 {
		t.Fatalf("expected 32-byte Google AEAD keys")
	}
	if bytes.Equal(cfg.GoogleTokenAEADKey, cfg.OIDCCookieAEADKey) || bytes.Equal(cfg.GoogleTokenAEADKey, cfg.GoogleCookieAEADKey) {
		t.Fatalf("Google HKDF keys must be distinct from OIDC and each other")
	}

	// Partial Google config rejected
	_, err = LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":           "postgres://localhost/tasks",
		"SESSION_SECRET":         strings.Repeat("k", 32),
		"DEV_AUTH_BYPASS":        "true",
		"GOOGLE_OAUTH_CLIENT_ID": "only-client-id",
	}))
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_OAUTH_CLIENT_ID") {
		t.Fatalf("expected partial Google OAuth validation error, got: %v", err)
	}

	// Complete Google config + custom interval
	cfg2, err := LoadFromLookup(mapLookup(map[string]string{
		"DATABASE_URL":               "postgres://localhost/tasks",
		"SESSION_SECRET":             strings.Repeat("k", 32),
		"DEV_AUTH_BYPASS":            "true",
		"GOOGLE_OAUTH_CLIENT_ID":     "google-client-id",
		"GOOGLE_OAUTH_CLIENT_SECRET": "google-client-secret",
		"GOOGLE_OAUTH_REDIRECT_URL":  "https://tasks.ironstone.casa/api/integrations/google/callback",
		"GOOGLE_SYNC_INTERVAL":       "45s",
	}))
	if err != nil {
		t.Fatalf("unexpected error for full Google config: %v", err)
	}
	if !cfg2.GoogleSyncEnabled() {
		t.Fatalf("expected GoogleSyncEnabled=true")
	}
	if cfg2.GoogleSyncInterval != 45*time.Second {
		t.Fatalf("expected GoogleSyncInterval=45s, got %v", cfg2.GoogleSyncInterval)
	}
}
