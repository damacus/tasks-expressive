package oidctest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Identity defines claims issued by the mock OIDC server for the next authorization code.
type Identity struct {
	Sub             string
	Email           string
	Name            string
	Picture         string
	OmitProfileInID bool   // when true, ID token contains only sub/nonce; /userinfo supplies email/name/picture
	ExpectedSecret  string
	RejectBasicAuth bool   // when true, reject Authorization header at /token (simulates Zitadel public PKCE / NONE)
	UserInfoSub     string // when non-empty, returned as /userinfo "sub" instead of Sub (tests OIDC Core §5.3.4)
}

type authCodeRecord struct {
	CodeChallenge string
	Nonce         string
	RedirectURI   string
	ClientID      string
	Identity      Identity
}

// Server is an in-process standard OIDC Identity Provider for unit and integration tests.
type Server struct {
	HTTPServer *httptest.Server
	privKey    *rsa.PrivateKey
	kid        string

	mu            sync.Mutex
	nextUser      Identity
	codes         map[string]authCodeRecord
	tokens        map[string]Identity
	seq           int
	tokenRequests int
}

// NewServer starts an httptest.Server speaking standard OIDC Discovery, JWKS, Authorize, Token (PKCE S256), and UserInfo.
func NewServer() (*Server, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	s := &Server{
		privKey: key,
		kid:     "mock-oidc-key-1",
		nextUser: Identity{
			Sub:   "user-sub-1",
			Email: "alice@example.com",
			Name:  "Alice Example",
		},
		codes:  make(map[string]authCodeRecord),
		tokens: make(map[string]Identity),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", s.handleDiscovery)
	mux.HandleFunc("/jwks", s.handleJWKS)
	mux.HandleFunc("/authorize", s.handleAuthorize)
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/userinfo", s.handleUserInfo)

	s.HTTPServer = httptest.NewServer(mux)
	return s, nil
}

func (s *Server) Close() {
	s.HTTPServer.Close()
}

func (s *Server) IssuerURL() string {
	return s.HTTPServer.URL
}

func (s *Server) SetNextIdentity(id Identity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextUser = id
}

func (s *Server) TokenRequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenRequests
}

func (s *Server) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	base := s.HTTPServer.URL
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/authorize",
		"token_endpoint":                        base + "/token",
		"userinfo_endpoint":                     base + "/userinfo",
		"jwks_uri":                              base + "/jwks",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

func (s *Server) handleJWKS(w http.ResponseWriter, r *http.Request) {
	pub := s.privKey.Public().(*rsa.PublicKey)
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"alg": "RS256",
				"use": "sig",
				"kid": s.kid,
				"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(eBytes),
			},
		},
	})
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "invalid authorize request (PKCE S256 required)", http.StatusBadRequest)
		return
	}
	redirectURI := q.Get("redirect_uri")
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	s.seq++
	code := "code-" + big.NewInt(int64(s.seq)).String()
	s.codes[code] = authCodeRecord{
		CodeChallenge: q.Get("code_challenge"),
		Nonce:         q.Get("nonce"),
		RedirectURI:   redirectURI,
		ClientID:      q.Get("client_id"),
		Identity:      s.nextUser,
	}
	s.mu.Unlock()

	params := u.Query()
	params.Set("code", code)
	params.Set("state", q.Get("state"))
	u.RawQuery = params.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	code := r.FormValue("code")
	verifier := r.FormValue("code_verifier")
	redirectURI := r.FormValue("redirect_uri")

	s.mu.Lock()
	s.tokenRequests++
	rec, ok := s.codes[code]
	delete(s.codes, code)
	s.mu.Unlock()
	if !ok {
		http.Error(w, "invalid_grant", http.StatusBadRequest)
		return
	}

	if rec.Identity.RejectBasicAuth {
		if r.Header.Get("Authorization") != "" || r.FormValue("client_id") != rec.ClientID {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_client",
				"error_description": "public PKCE client must send client_id in form params without Basic Auth",
			})
			return
		}
	}

	if rec.RedirectURI != redirectURI {
		http.Error(w, "redirect_uri mismatch", http.StatusBadRequest)
		return
	}

	// Verify PKCE S256
	sum := sha256.Sum256([]byte(verifier))
	expectedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if expectedChallenge != rec.CodeChallenge {
		http.Error(w, "pkce verification failed", http.StatusBadRequest)
		return
	}

	if rec.Identity.ExpectedSecret != "" {
		_, pass, hasBasic := r.BasicAuth()
		formSecret := r.FormValue("client_secret")
		if (!hasBasic || pass != rec.Identity.ExpectedSecret) && formSecret != rec.Identity.ExpectedSecret {
			http.Error(w, "invalid_client", http.StatusUnauthorized)
			return
		}
	}

	now := time.Now().UTC()
	claims := map[string]any{
		"iss":   s.HTTPServer.URL,
		"sub":   rec.Identity.Sub,
		"aud":   rec.ClientID,
		"exp":   now.Add(10 * time.Minute).Unix(),
		"iat":   now.Unix(),
		"nonce": rec.Nonce,
	}
	if !rec.Identity.OmitProfileInID {
		if rec.Identity.Email != "" {
			claims["email"] = rec.Identity.Email
		}
		if rec.Identity.Name != "" {
			claims["name"] = rec.Identity.Name
		}
		if rec.Identity.Picture != "" {
			claims["picture"] = rec.Identity.Picture
		}
	}

	idToken, err := s.signJWT(claims)
	if err != nil {
		http.Error(w, "sign error", http.StatusInternalServerError)
		return
	}

	accessToken := "at-" + code
	s.mu.Lock()
	s.tokens[accessToken] = rec.Identity
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   600,
		"id_token":     idToken,
	})
}

func (s *Server) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	authz := r.Header.Get("Authorization")
	token := strings.TrimPrefix(authz, "Bearer ")
	s.mu.Lock()
	id, ok := s.tokens[token]
	s.mu.Unlock()
	if !ok || token == authz {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sub := id.Sub
	if id.UserInfoSub != "" {
		sub = id.UserInfoSub
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sub":     sub,
		"email":   id.Email,
		"name":    id.Name,
		"picture": id.Picture,
	})
}

func (s *Server) signJWT(claims map[string]any) (string, error) {
	headerJSON, err := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
		"kid": s.kid,
	})
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.privKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
