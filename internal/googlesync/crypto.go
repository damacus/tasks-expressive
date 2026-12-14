package googlesync

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

var (
	tokenAAD      = []byte("tasks-expressive-google-token-v1")
	oauthCookieAD = []byte("tasks-expressive-google-oauth-txn-v1")
)

type oauthTransaction struct {
	State        string    `json:"s"`
	CodeVerifier string    `json:"v"`
	UserID       uuid.UUID `json:"u"`
	ExpiresAt    int64     `json:"e"`
}

func encryptAESGCM(key, plaintext, aad []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("AES-256-GCM key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("new gcm: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	return aead.Seal(nonce, nonce, plaintext, aad), nil
}

func decryptAESGCM(key, ciphertext, aad []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("AES-256-GCM key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("new gcm: %w", err)
	}
	if len(ciphertext) < aead.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	nonce, body := ciphertext[:aead.NonceSize()], ciphertext[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, body, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt gcm: %w", err)
	}
	return plaintext, nil
}

func encryptToken(key []byte, token string) ([]byte, error) {
	if token == "" {
		return []byte{}, nil
	}
	return encryptAESGCM(key, []byte(token), tokenAAD)
}

func decryptToken(key, enc []byte) (string, error) {
	if len(enc) == 0 {
		return "", nil
	}
	pt, err := decryptAESGCM(key, enc, tokenAAD)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func sealOAuthTransaction(key []byte, txn oauthTransaction) (string, error) {
	raw, err := json.Marshal(txn)
	if err != nil {
		return "", err
	}
	ct, err := encryptAESGCM(key, raw, oauthCookieAD)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(ct), nil
}

func openOAuthTransaction(key []byte, encoded string) (oauthTransaction, error) {
	var txn oauthTransaction
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return txn, err
	}
	pt, err := decryptAESGCM(key, raw, oauthCookieAD)
	if err != nil {
		return txn, err
	}
	if err := json.Unmarshal(pt, &txn); err != nil {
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

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
