package middleware_test

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

// stubAuth maps tokens to users or errors.
type stubAuth struct {
	users map[string]*models.User
	errs  map[string]error
}

func (s stubAuth) Authenticate(_ context.Context, token string) (*models.User, *models.Session, error) {
	if err, ok := s.errs[token]; ok {
		return nil, nil, err
	}
	if u, ok := s.users[token]; ok {
		return u, &models.Session{ID: 10, UserID: u.ID}, nil
	}
	return nil, nil, service.ErrSessionInvalid
}

var amina = &models.User{ID: 1, DisplayName: "Amina"}

func newAuth() *middleware.Auth {
	stub := stubAuth{
		users: map[string]*models.User{"good": amina},
		errs:  map[string]error{"expired": service.ErrSessionExpired},
	}
	return middleware.NewAuth(stub, middleware.SessionCookie{Name: "sid"}, testutil.DiscardLogger())
}

var echo = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	u := middleware.UserFrom(r.Context())
	if u == nil {
		w.Write([]byte("anonymous"))
		return
	}
	if s := middleware.SessionFrom(r.Context()); s == nil || s.UserID != u.ID {
		http.Error(w, "session missing", http.StatusInternalServerError)
		return
	}
	w.Write([]byte("user:" + u.DisplayName))
})

func get(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: token})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLoadUser(t *testing.T) {
	h := newAuth().LoadUser(echo)
	if body := get(h, "/", "").Body.String(); body != "anonymous" {
		t.Errorf("no cookie: %q", body)
	}
	if body := get(h, "/", "good").Body.String(); body != "user:Amina" {
		t.Errorf("valid cookie: %q", body)
	}
	for _, tok := range []string{"expired", "garbage"} {
		rec := get(h, "/", tok)
		if rec.Body.String() != "anonymous" || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
			t.Errorf("%s: body %q, cookie %q", tok, rec.Body.String(), rec.Header().Get("Set-Cookie"))
		}
	}
}

func TestRequireAuth(t *testing.T) {
	m := newAuth()
	h := m.LoadUser(m.RequireAuth(echo))

	if rec := get(h, "/settings?x=1", ""); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?next=%2Fsettings%3Fx%3D1" {
		t.Errorf("anonymous: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get(h, "/dashboard", "expired"); rec.Header().Get("Location") != "/login?expired=1&next=%2Fdashboard" {
		t.Errorf("expired: %q", rec.Header().Get("Location"))
	}
	rec := get(h, "/dashboard", "good")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("authenticated: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

func TestRequireGuest(t *testing.T) {
	m := newAuth()
	h := m.LoadUser(m.RequireGuest(echo))
	if rec := get(h, "/login", ""); rec.Code != http.StatusOK {
		t.Errorf("anonymous: %d", rec.Code)
	}
	if rec := get(h, "/login", "good"); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/dashboard" {
		t.Errorf("signed in: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// --- CSRF ---

func newCSRF(t *testing.T) (*middleware.CSRF, *auth.CSRF) {
	t.Helper()
	signer, err := auth.NewCSRF(strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	reject := func(w http.ResponseWriter, r *http.Request) { http.Error(w, "csrf", http.StatusForbidden) }
	return middleware.NewCSRF(signer, false, 1<<20, testutil.DiscardLogger(), reject), signer
}

var tokenEcho = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(middleware.CSRFTokenFrom(r.Context())))
})

func TestCSRFIssuesCookieAndToken(t *testing.T) {
	m, signer := newCSRF(t)
	rec := get(m.Protect(tokenEcho), "/", "")
	res := rec.Result()
	var cookie *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == middleware.CSRFCookieName {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("csrf cookie missing or insecure: %+v", cookie)
	}
	if !signer.Verify(cookie.Value, rec.Body.String()) {
		t.Error("token in context does not match cookie")
	}
}

func post(h http.Handler, cookie, token, header string) int {
	body := url.Values{}
	if token != "" {
		body.Set(middleware.CSRFFormField, token)
	}
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if header != "" {
		req.Header.Set(middleware.CSRFHeader, header)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: middleware.CSRFCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestCSRFValidatesUnsafeRequests(t *testing.T) {
	m, signer := newCSRF(t)
	h := m.Protect(tokenEcho)
	cookie, _ := signer.NewCookieValue()
	other, _ := signer.NewCookieValue()
	good := signer.Token(cookie)

	cases := []struct {
		name                  string
		cookie, token, header string
		want                  int
	}{
		{"valid form token", cookie, good, "", http.StatusOK},
		{"valid header token", cookie, "", good, http.StatusOK},
		{"no token", cookie, "", "", http.StatusForbidden},
		{"no cookie", "", good, "", http.StatusForbidden},
		{"token for other cookie", cookie, signer.Token(other), "", http.StatusForbidden},
		{"cookie echoed as token", cookie, cookie, "", http.StatusForbidden},
		{"tampered token", cookie, good[:len(good)-2] + "AA", "", http.StatusForbidden},
	}
	for _, c := range cases {
		if got := post(h, c.cookie, c.token, c.header); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	if rec := get(h, "/", ""); rec.Code != http.StatusOK {
		t.Errorf("GET without token should pass: %d", rec.Code)
	}
}

// multipartPost sends a multipart form with an optional token and a file
// of the given size.
func multipartPost(h http.Handler, cookie, token string, fileSize int) *httptest.ResponseRecorder {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if token != "" {
		mw.WriteField(middleware.CSRFFormField, token)
	}
	fw, _ := mw.CreateFormFile("file", "receipt.pdf")
	fw.Write(bytes.Repeat([]byte("x"), fileSize))
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: middleware.CSRFCookieName, Value: cookie})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCSRFMultipartUploads(t *testing.T) {
	m, signer := newCSRF(t) // multipart limit 1 MiB
	cookie, _ := signer.NewCookieValue()
	good := signer.Token(cookie)
	fileSeen := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("handler cannot read file: %v", err)
			return
		}
		fmt.Fprint(w, hdr.Size)
	})
	h := m.Protect(fileSeen)

	if rec := multipartPost(h, cookie, good, 1000); rec.Code != http.StatusOK || rec.Body.String() != "1000" {
		t.Errorf("valid multipart: %d %q", rec.Code, rec.Body)
	}
	if rec := multipartPost(h, cookie, "", 10); rec.Code != http.StatusForbidden {
		t.Errorf("multipart without token: %d", rec.Code)
	}
	// Without a too-large handler an oversized body is simply rejected.
	if rec := multipartPost(h, cookie, good, 2<<20); rec.Code != http.StatusForbidden {
		t.Errorf("oversized, no handler: %d", rec.Code)
	}
	m.OnBodyTooLarge(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
	})
	if rec := multipartPost(h, cookie, good, 2<<20); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: %d", rec.Code)
	}
}

func TestCSRFRotate(t *testing.T) {
	m, _ := newCSRF(t)
	rec := httptest.NewRecorder()
	if err := m.Rotate(rec); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Header().Get("Set-Cookie"), middleware.CSRFCookieName+"=") {
		t.Errorf("rotate did not set cookie: %q", rec.Header().Get("Set-Cookie"))
	}
}

// --- common ---

func TestSessionCookieAttributes(t *testing.T) {
	rec := httptest.NewRecorder()
	middleware.SessionCookie{Name: "sid", Secure: true}.Set(rec, "tok", time.Now().Add(time.Hour))
	sc := rec.Header().Get("Set-Cookie")
	for _, want := range []string{"sid=tok", "HttpOnly", "Secure", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("cookie %q missing %s", sc, want)
		}
	}
}

func TestRecovererAndSecurityHeaders(t *testing.T) {
	panicky := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	h := middleware.Chain(panicky, middleware.SecurityHeaders(true), middleware.Recoverer(testutil.DiscardLogger()))
	rec := get(h, "/", "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
	}
	for _, hdr := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Strict-Transport-Security"} {
		if rec.Header().Get(hdr) == "" {
			t.Errorf("missing %s", hdr)
		}
	}
}
