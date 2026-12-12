package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// CSRF implements the signed double-submit cookie pattern:
//
//   - The browser holds a random, HttpOnly CSRF cookie.
//   - Forms carry Token(cookie) = HMAC-SHA256(secret, cookie).
//   - A state-changing request is accepted only when the submitted token
//     matches the HMAC of the cookie it arrived with.
//
// A cross-site attacker cannot read the cookie, and because the token is
// signed with a server secret, an attacker who manages to plant a cookie
// (for example from a sibling subdomain) still cannot forge a matching token.
type CSRF struct {
	secret []byte
}

// ErrWeakSecret is returned when the CSRF secret is too short.
var ErrWeakSecret = errors.New("csrf secret must be at least 32 bytes")

// NewCSRF returns a CSRF signer using secret (SESSION_SECRET).
func NewCSRF(secret string) (*CSRF, error) {
	if len(secret) < 32 {
		return nil, ErrWeakSecret
	}
	// Derive a purpose-specific key so the same secret can safely sign other
	// things later without tokens being interchangeable.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("receiptiq/csrf/v1"))
	return &CSRF{secret: mac.Sum(nil)}, nil
}

// NewCookieValue returns a fresh random value for the CSRF cookie.
func (c *CSRF) NewCookieValue() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidCookieValue reports whether v looks like a value from NewCookieValue.
func (c *CSRF) ValidCookieValue(v string) bool {
	b, err := base64.RawURLEncoding.DecodeString(v)
	return err == nil && len(b) == 32
}

// Token returns the form token for a cookie value.
func (c *CSRF) Token(cookieValue string) string {
	mac := hmac.New(sha256.New, c.secret)
	mac.Write([]byte(cookieValue))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Verify reports whether token is valid for cookieValue, in constant time.
func (c *CSRF) Verify(cookieValue, token string) bool {
	if !c.ValidCookieValue(cookieValue) || token == "" {
		return false
	}
	return hmac.Equal([]byte(c.Token(cookieValue)), []byte(token))
}
