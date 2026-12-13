package handlers_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/handlers"
	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/render"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/storage"
	"github.com/nexusknox/receiptiq/internal/testutil"
	"github.com/nexusknox/receiptiq/web"
)

type okPinger struct{}

func (okPinger) PingContext(context.Context) error { return nil }

type app struct {
	server   *httptest.Server
	sessions *testutil.MemorySessions
	receipts *testutil.MemoryReceipts
	clock    *testutil.Clock
	// proc processes queued receipts with extractor, standing in for the
	// background workers.
	proc      *service.ProcessingService
	extractor *stubExtractor
	// storageDir is where uploaded files are written.
	storageDir string
}

// testMaxUpload is the per-file upload limit used by handler tests.
const testMaxUpload = 64 << 10

func newApp(t *testing.T) *app {
	t.Helper()
	logger := testutil.DiscardLogger()
	hasher, err := auth.NewPasswordHasher(bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := render.New(web.Templates(), logger)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewCSRF(strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}

	store := testutil.NewMemoryStore()
	clock := testutil.NewClock(time.Now())
	users, sessions := store.Users(), store.Sessions()
	authSvc := service.NewAuthService(users, sessions, hasher, time.Hour, logger, service.WithClock(clock.Now))
	accountSvc := service.NewAccountService(users, sessions, hasher, logger, service.WithClock(clock.Now))
	storageDir := t.TempDir()
	files, err := storage.NewLocal(storageDir)
	if err != nil {
		t.Fatal(err)
	}
	receipts := store.Receipts()
	receiptSvc := service.NewReceiptService(receipts, store.Texts(), files, testMaxUpload, logger)

	var h *handlers.Handlers
	csrf := middleware.NewCSRF(signer, false, handlers.UploadRequestLimit(testMaxUpload), logger, func(w http.ResponseWriter, r *http.Request) {
		h.CSRFFailed(w, r)
	})
	h = handlers.New(handlers.Deps{
		Auth:           authSvc,
		Account:        accountSvc,
		Receipts:       receiptSvc,
		Renderer:       renderer,
		Cookie:         middleware.SessionCookie{Name: "sid"},
		CSRF:           csrf,
		Logger:         logger,
		DB:             okPinger{},
		MaxUploadBytes: testMaxUpload,
	})
	csrf.OnBodyTooLarge(h.BodyTooLarge)

	extractor := &stubExtractor{}
	proc, err := service.NewProcessingService(store.Processing(), files, extractor,
		service.ProcessingOptions{Timeout: 5 * time.Second, MaxRetries: 3, OCRLanguage: "eng"}, logger,
		service.WithClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(h.Routes(web.Static()))
	t.Cleanup(srv.Close)
	return &app{server: srv, sessions: sessions, receipts: receipts, clock: clock, storageDir: storageDir,
		proc: proc, extractor: extractor}
}

// browser is an HTTP client with a cookie jar that does not follow redirects.
type browser struct {
	t      *testing.T
	app    *app
	client *http.Client
}

func (a *app) browser(t *testing.T) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, app: a, client: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type response struct {
	status   int
	location string
	body     string
	header   http.Header
}

func (b *browser) do(req *http.Request) response {
	b.t.Helper()
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return response{status: res.StatusCode, location: res.Header.Get("Location"), body: sb.String(), header: res.Header}
}

func (b *browser) get(path string) response {
	req, _ := http.NewRequest(http.MethodGet, b.app.server.URL+path, nil)
	return b.do(req)
}

var tokenRe = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// csrfToken loads a page and returns the CSRF token embedded in its forms.
func (b *browser) csrfToken(path string) string {
	b.t.Helper()
	m := tokenRe.FindStringSubmatch(b.get(path).body)
	if m == nil {
		b.t.Fatalf("no csrf token on %s", path)
	}
	return m[1]
}

// postRaw submits a form exactly as given.
func (b *browser) postRaw(path string, form url.Values) response {
	req, _ := http.NewRequest(http.MethodPost, b.app.server.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

// post submits a form with a valid CSRF token taken from tokenPage.
func (b *browser) post(tokenPage, path string, form url.Values) response {
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", b.csrfToken(tokenPage))
	return b.postRaw(path, form)
}

func registerForm() url.Values {
	return url.Values{
		"display_name":     {"Amina Student"},
		"email":            {"amina@example.com"},
		"password":         {"secret123"},
		"confirm_password": {"secret123"},
		"timezone":         {"Africa/Nairobi"},
	}
}

func (b *browser) register() {
	b.t.Helper()
	if res := b.post("/register", "/register", registerForm()); res.status != http.StatusSeeOther || res.location != "/dashboard" {
		b.t.Fatalf("register: %d %q", res.status, res.location)
	}
}

func (b *browser) login(email, password string) response {
	return b.post("/login", "/login", url.Values{"email": {email}, "password": {password}})
}

func TestRegisterSignsInAndShowsDashboard(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	res := b.get("/dashboard")
	if res.status != http.StatusOK || !strings.Contains(res.body, "Hi Amina") || !strings.Contains(res.body, "Welcome to ReceiptIQ") ||
		!strings.Contains(res.body, "Africa/Nairobi") {
		t.Fatalf("dashboard: %d\n%s", res.status, res.body)
	}
}

func TestRegisterValidationErrorsKeepInput(t *testing.T) {
	b := newApp(t).browser(t)
	form := registerForm()
	form.Set("confirm_password", "different1")
	res := b.post("/register", "/register", form)
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, "Passwords do not match") ||
		!strings.Contains(res.body, `value="amina@example.com"`) {
		t.Fatalf("status %d\n%s", res.status, res.body)
	}
	if strings.Contains(res.body, "secret123") {
		t.Error("password must not be echoed back")
	}
}

func TestDuplicateRegistrationRejected(t *testing.T) {
	a := newApp(t)
	a.browser(t).register()
	res := a.browser(t).post("/register", "/register", registerForm())
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, "already exists") {
		t.Fatalf("status %d", res.status)
	}
}

func TestLoginAndLogout(t *testing.T) {
	a := newApp(t)
	a.browser(t).register()
	b := a.browser(t)

	if res := b.login("amina@example.com", "wrongpass1"); res.status != http.StatusUnauthorized ||
		!strings.Contains(res.body, "Incorrect email or password") {
		t.Fatalf("bad login: %d", res.status)
	}
	if res := b.login("AMINA@example.com", "secret123"); res.status != http.StatusSeeOther || res.location != "/dashboard" {
		t.Fatalf("login: %d %q", res.status, res.location)
	}
	if res := b.get("/dashboard"); res.status != http.StatusOK {
		t.Fatalf("dashboard after login: %d", res.status)
	}

	if res := b.post("/dashboard", "/logout", nil); res.status != http.StatusSeeOther || res.location != "/" {
		t.Fatalf("logout: %d %q", res.status, res.location)
	}
	if res := b.get("/dashboard"); res.status != http.StatusSeeOther || !strings.HasPrefix(res.location, "/login") {
		t.Fatalf("dashboard after logout: %d %q", res.status, res.location)
	}
	if n := a.sessions.Count(); n != 1 { // only the registering browser's session remains
		t.Errorf("sessions = %d", n)
	}
}

func TestLoginRedirectsToSafeNext(t *testing.T) {
	a := newApp(t)
	a.browser(t).register()
	b := a.browser(t)

	if res := b.get("/settings"); res.location != "/login?next=%2Fsettings" {
		t.Fatalf("redirect: %q", res.location)
	}
	form := url.Values{"email": {"amina@example.com"}, "password": {"secret123"}, "next": {"/settings"}}
	if res := b.post("/login?next=%2Fsettings", "/login", form); res.location != "/settings" {
		t.Errorf("next not honoured: %q", res.location)
	}

	evil := a.browser(t)
	form.Set("next", "//evil.example.com")
	if res := evil.post("/login", "/login", form); res.location != "/dashboard" {
		t.Errorf("open redirect: %q", res.location)
	}
}

func TestProtectedPagesRequireLogin(t *testing.T) {
	b := newApp(t).browser(t)
	for _, p := range []string{"/dashboard", "/settings"} {
		if res := b.get(p); res.status != http.StatusSeeOther || !strings.HasPrefix(res.location, "/login") {
			t.Errorf("%s: %d %q", p, res.status, res.location)
		}
	}
}

func TestSignedInUserSkipsGuestPages(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	for _, p := range []string{"/login", "/register"} {
		if res := b.get(p); res.location != "/dashboard" {
			t.Errorf("%s: %q", p, res.location)
		}
	}
}

func TestExpiredSessionRedirectsWithNotice(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	a.clock.Advance(2 * time.Hour)

	res := b.get("/dashboard")
	if res.status != http.StatusSeeOther || !strings.Contains(res.location, "expired=1") {
		t.Fatalf("expected expiry redirect, got %d %q", res.status, res.location)
	}
	if res := b.get(res.location); !strings.Contains(res.body, "session has expired") {
		t.Error("expiry notice not shown")
	}
}

func TestCSRFRejectsMissingAndForeignTokens(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.get("/register") // obtain a CSRF cookie

	if res := b.postRaw("/register", registerForm()); res.status != http.StatusForbidden || !strings.Contains(res.body, "Form expired") {
		t.Fatalf("missing token: %d", res.status)
	}

	// A token issued to another browser must not work with this cookie.
	other := a.browser(t)
	form := registerForm()
	form.Set("csrf_token", other.csrfToken("/register"))
	if res := b.postRaw("/register", form); res.status != http.StatusForbidden {
		t.Fatalf("foreign token: %d", res.status)
	}

	// Logout without a token must not end the session.
	b.register()
	if res := b.postRaw("/logout", url.Values{}); res.status != http.StatusForbidden {
		t.Fatalf("logout without token: %d", res.status)
	}
	if res := b.get("/dashboard"); res.status != http.StatusOK {
		t.Error("session should survive a forged logout")
	}
}

func TestCSRFTokenRotatesOnLogin(t *testing.T) {
	a := newApp(t)
	a.browser(t).register()
	b := a.browser(t)
	before := b.csrfToken("/login")
	b.login("amina@example.com", "secret123")
	if after := b.csrfToken("/dashboard"); after == before {
		t.Error("CSRF token should change after login")
	}
}

func TestSettingsUpdateDisplayName(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()

	res := b.post("/settings", "/settings/profile", url.Values{"display_name": {"Amina W."}, "timezone": {"Europe/London"}})
	if res.status != http.StatusSeeOther || res.location != "/settings" {
		t.Fatalf("update: %d %q", res.status, res.location)
	}
	page := b.get("/settings")
	if !strings.Contains(page.body, `value="Amina W."`) || !strings.Contains(page.body, `value="Europe/London"`) ||
		!strings.Contains(page.body, "profile has been updated") {
		t.Errorf("settings page does not reflect update")
	}

	res = b.post("/settings", "/settings/profile", url.Values{"display_name": {"  "}, "timezone": {"UTC"}})
	if res.status != http.StatusUnprocessableEntity {
		t.Errorf("blank name: %d", res.status)
	}
	res = b.post("/settings", "/settings/profile", url.Values{"display_name": {"Amina"}, "timezone": {"Mars/Olympus"}})
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, "valid time zone") {
		t.Errorf("bad time zone: %d", res.status)
	}
}

func TestSettingsChangePassword(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	other := a.browser(t)
	other.login("amina@example.com", "secret123")

	form := url.Values{"current_password": {"wrong1234"}, "new_password": {"newsecret456"}, "confirm_password": {"newsecret456"}}
	if res := b.post("/settings", "/settings/password", form); res.status != http.StatusUnprocessableEntity ||
		!strings.Contains(res.body, "Current password is incorrect") {
		t.Fatalf("wrong current password: %d", res.status)
	}

	form.Set("current_password", "secret123")
	if res := b.post("/settings", "/settings/password", form); res.status != http.StatusSeeOther {
		t.Fatalf("change password: %d", res.status)
	}
	if res := b.get("/settings"); res.status != http.StatusOK {
		t.Error("current session should stay signed in")
	}
	if res := other.get("/dashboard"); res.status != http.StatusSeeOther {
		t.Error("other session should be signed out")
	}
	if res := a.browser(t).login("amina@example.com", "newsecret456"); res.status != http.StatusSeeOther {
		t.Error("new password should work")
	}
}

func TestPublicPagesAndErrors(t *testing.T) {
	b := newApp(t).browser(t)
	cases := map[string]int{
		"/":                   http.StatusOK,
		"/login":              http.StatusOK,
		"/register":           http.StatusOK,
		"/healthz":            http.StatusOK,
		"/static/css/app.css": http.StatusOK,
		"/static/":            http.StatusNotFound,
		"/nope":               http.StatusNotFound,
	}
	for path, want := range cases {
		if res := b.get(path); res.status != want {
			t.Errorf("%s: %d, want %d", path, res.status, want)
		}
	}
}
