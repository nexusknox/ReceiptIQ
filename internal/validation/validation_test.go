package validation

import (
	"strings"
	"testing"
)

func TestIsEmail(t *testing.T) {
	good := []string{"a@b.co", "jane.doe+tag@example.com", "x@sub.example.org"}
	bad := []string{"", "plain", "@example.com", "a@b", "a@b.", "Jane <jane@example.com>", "a b@example.com", strings.Repeat("a", 250) + "@b.co"}
	for _, s := range good {
		if !IsEmail(s) {
			t.Errorf("IsEmail(%q) = false", s)
		}
	}
	for _, s := range bad {
		if IsEmail(s) {
			t.Errorf("IsEmail(%q) = true", s)
		}
	}
}

func TestNormalizeEmail(t *testing.T) {
	if got := NormalizeEmail("  Jane@Example.COM "); got != "jane@example.com" {
		t.Errorf("got %q", got)
	}
}

func TestPasswordProblem(t *testing.T) {
	cases := map[string]bool{
		"short1":                  false,
		"onlyletters":             false,
		"12345678":                false,
		"letters123":              true,
		strings.Repeat("a1", 37):  false, // 74 bytes
		"pässwörd1":               true,
		"correct horse battery 9": true,
	}
	for pw, ok := range cases {
		if got := PasswordProblem(pw) == ""; got != ok {
			t.Errorf("PasswordProblem(%q) acceptable=%v, want %v", pw, got, ok)
		}
	}
}

func TestValidatorFirstErrorWins(t *testing.T) {
	v := New()
	v.Check(false, "email", "first")
	v.Check(false, "email", "second")
	v.Check(true, "name", "never")
	if v.Valid() || v.Errors["email"] != "first" || len(v.Errors) != 1 {
		t.Errorf("unexpected errors: %v", v.Errors)
	}
}

func TestIsTimezone(t *testing.T) {
	for _, ok := range []string{"UTC", "Africa/Nairobi", "America/New_York"} {
		if !IsTimezone(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Olympus", "../../etc/passwd", "Africa/Nairobi ", `Africa\Nairobi`} {
		if IsTimezone(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
	for _, tz := range CommonTimezones {
		if !IsTimezone(tz) {
			t.Errorf("suggested zone %q is not valid", tz)
		}
	}
}
