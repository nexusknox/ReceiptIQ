package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// tokenBytes is the amount of randomness in a session token (256 bits).
const tokenBytes = 32

// ErrInvalidToken is returned when a cookie value is not a well-formed token.
var ErrInvalidToken = errors.New("invalid session token")

// NewToken returns a random URL-safe token and its SHA-256 hash. The token
// goes in the cookie; only the hash is stored.
func NewToken() (token string, hash []byte, err error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken returns the SHA-256 hash of a token.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// ParseToken validates the shape of a token from a cookie and returns its hash.
func ParseToken(token string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != tokenBytes {
		return nil, ErrInvalidToken
	}
	return HashToken(token), nil
}
