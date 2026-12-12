// Package validation provides small helpers for validating user input and
// collecting per-field error messages.
package validation

import (
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Errors maps form field names to a human-readable message.
type Errors map[string]string

// Validator accumulates field errors. The first error per field wins.
type Validator struct {
	Errors Errors
}

// New returns an empty Validator.
func New() *Validator { return &Validator{Errors: Errors{}} }

// Valid reports whether no errors were recorded.
func (v *Validator) Valid() bool { return len(v.Errors) == 0 }

// Add records msg for field unless the field already has an error.
func (v *Validator) Add(field, msg string) {
	if _, exists := v.Errors[field]; !exists {
		v.Errors[field] = msg
	}
}

// Check records msg for field when ok is false.
func (v *Validator) Check(ok bool, field, msg string) {
	if !ok {
		v.Add(field, msg)
	}
}

// NormalizeEmail trims whitespace and lower-cases an email address.
func NormalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// IsEmail reports whether s is a plain address such as a@b.co (no display
// name, must contain a dot in the domain, max 254 chars).
func IsEmail(s string) bool {
	if len(s) < 3 || len(s) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s {
		return false
	}
	at := strings.LastIndex(s, "@")
	domain := s[at+1:]
	return at > 0 && strings.Contains(domain, ".") && !strings.HasSuffix(domain, ".")
}

// LengthBetween reports whether s has between min and max runes.
func LengthBetween(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	return n >= min && n <= max
}

// Password limits.
const (
	PasswordMinLength = 8
	PasswordMaxBytes  = 72 // bcrypt limit
)

// PasswordProblem returns a message describing why password is unacceptable,
// or "" when it is acceptable. It requires a minimum length and at least one
// letter and one digit, and rejects inputs beyond bcrypt's 72-byte limit.
func PasswordProblem(password string) string {
	if utf8.RuneCountInString(password) < PasswordMinLength {
		return "Password must be at least 8 characters."
	}
	if len(password) > PasswordMaxBytes {
		return "Password must be at most 72 bytes."
	}
	var hasLetter, hasDigit bool
	for _, r := range password {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return "Password must contain at least one letter and one number."
	}
	return ""
}
