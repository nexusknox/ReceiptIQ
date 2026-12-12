package auth

import (
	"strings"
	"testing"
)

func newCSRF(t *testing.T, secret string) *CSRF {
	t.Helper()
	c, err := NewCSRF(secret)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCSRFRoundTrip(t *testing.T) {
	c := newCSRF(t, strings.Repeat("k", 32))
	cookie, err := c.NewCookieValue()
	if err != nil {
		t.Fatal(err)
	}
	tok := c.Token(cookie)
	if tok == cookie || tok == "" {
		t.Fatalf("token must differ from cookie: %q", tok)
	}
	if !c.Verify(cookie, tok) {
		t.Error("valid token rejected")
	}
}

func TestCSRFRejectsForgeries(t *testing.T) {
	c := newCSRF(t, strings.Repeat("k", 32))
	cookie, _ := c.NewCookieValue()
	other, _ := c.NewCookieValue()

	cases := map[string]struct{ cookie, token string }{
		"empty token":                  {cookie, ""},
		"token for another cookie":     {cookie, c.Token(other)},
		"cookie echoed as token":       {cookie, cookie},
		"malformed cookie":             {"not-a-cookie", c.Token("not-a-cookie")},
		"empty cookie":                 {"", c.Token("")},
		"token signed by other secret": {cookie, newCSRF(t, strings.Repeat("x", 32)).Token(cookie)},
	}
	for name, tc := range cases {
		if c.Verify(tc.cookie, tc.token) {
			t.Errorf("%s: forged token accepted", name)
		}
	}
}

func TestCSRFRequiresStrongSecret(t *testing.T) {
	if _, err := NewCSRF("short"); err != ErrWeakSecret {
		t.Errorf("got %v", err)
	}
}

func TestCSRFCookieValuesAreUnique(t *testing.T) {
	c := newCSRF(t, strings.Repeat("k", 32))
	a, _ := c.NewCookieValue()
	b, _ := c.NewCookieValue()
	if a == b || !c.ValidCookieValue(a) {
		t.Error("cookie values should be random and well-formed")
	}
}
