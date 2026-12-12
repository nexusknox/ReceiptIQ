package auth

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestPasswordHashing(t *testing.T) {
	h, err := NewPasswordHasher(bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if hash == "correct horse battery" || !strings.HasPrefix(hash, "$2") {
		t.Fatalf("hash does not look like bcrypt: %q", hash)
	}
	if !h.Verify(hash, "correct horse battery") {
		t.Error("correct password rejected")
	}
	if h.Verify(hash, "wrong password") {
		t.Error("wrong password accepted")
	}

	again, _ := h.Hash("correct horse battery")
	if again == hash {
		t.Error("hashes of the same password should differ (salted)")
	}
}

func TestPasswordTooLong(t *testing.T) {
	h, _ := NewPasswordHasher(bcrypt.MinCost)
	long := strings.Repeat("a", MaxPasswordBytes+1)
	if _, err := h.Hash(long); err != ErrPasswordTooLong {
		t.Fatalf("expected ErrPasswordTooLong, got %v", err)
	}
	hash, _ := h.Hash(strings.Repeat("a", MaxPasswordBytes))
	if h.Verify(hash, long) {
		t.Error("over-long password must not verify against truncated prefix")
	}
}

func TestNewPasswordHasherRejectsBadCost(t *testing.T) {
	if _, err := NewPasswordHasher(100); err == nil {
		t.Error("expected error for cost 100")
	}
}

func TestTokens(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != 32 {
		t.Fatalf("hash length = %d", len(hash))
	}
	parsed, err := ParseToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(parsed, hash) {
		t.Error("parsed hash differs")
	}
	tok2, _, _ := NewToken()
	if tok == tok2 {
		t.Error("tokens should be unique")
	}
	for _, bad := range []string{"", "short", "!!!not-base64!!!", strings.Repeat("A", 100)} {
		if _, err := ParseToken(bad); err != ErrInvalidToken {
			t.Errorf("ParseToken(%q) err = %v", bad, err)
		}
	}
}
