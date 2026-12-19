package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// randomToken returns a 256-bit random token, base64url-encoded without
// padding (43 characters). Used for session cookies, pending login tokens,
// and browser IDs.
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewBrowserID returns a fresh opaque browser identifier for the anonymous
// quota cookie. Only its HMAC hash is ever stored.
func NewBrowserID() (string, error) { return randomToken() }

// hashToken returns the hex SHA-256 of a token. Only hashes are stored.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// hmacHash returns the hex HMAC-SHA256 of value keyed by the service secret.
// Used for IP addresses and browser IDs so raw values are never stored.
func (s *Service) hmacHash(value string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

// HashIP exposes the keyed IP hash for the HTTP layer (which sees raw IPs).
func (s *Service) HashIP(ip string) string { return s.hmacHash("ip:" + ip) }

// HashBrowserID exposes the keyed browser-ID hash for the HTTP layer.
func (s *Service) HashBrowserID(id string) string { return s.hmacHash("browser:" + id) }

// encryptSecret encrypts plaintext with AES-256-GCM using the service key.
// The output is nonce||ciphertext||tag. Used for TOTP secrets at rest.
func (s *Service) encryptSecret(plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("nonce: %w", err)
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

// decryptSecret reverses encryptSecret.
func (s *Service) decryptSecret(data []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	if len(data) < gcm.NonceSize() {
		return nil, errors.New("secret ciphertext too short")
	}
	nonce, ciphertext := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt secret: %w", err)
	}
	return plain, nil
}

// constantTimeEqual compares two strings in constant time.
func constantTimeEqual(a, b string) bool {
	return hmac.Equal([]byte(a), []byte(b))
}
