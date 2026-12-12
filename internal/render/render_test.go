package render_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/render"
	"github.com/nexusknox/receiptiq/internal/testutil"
	"github.com/nexusknox/receiptiq/internal/validation"
	"github.com/nexusknox/receiptiq/web"
)

func newRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	r, err := render.New(web.Templates(), testutil.DiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var user = &models.User{ID: 1, DisplayName: "Amina Student", Email: "amina@example.com", Timezone: "UTC"}

func pages() map[string]*render.PageData {
	return map[string]*render.PageData{
		"home":      {CSRFToken: "tok"},
		"login":     {CSRFToken: "tok", Form: map[string]string{"email": "a@b.co"}},
		"register":  {CSRFToken: "tok", Errors: validation.Errors{"email": "bad"}},
		"dashboard": {CSRFToken: "tok", CurrentUser: user, Nav: "dashboard"},
		"settings":  {CSRFToken: "tok", CurrentUser: user, Nav: "settings", Flash: "Saved"},
		"error":     {CSRFToken: "tok", Data: map[string]any{"Status": 404, "Heading": "Not found", "Message": "x"}},
	}
}

func TestAllPagesRender(t *testing.T) {
	r := newRenderer(t)
	for page, data := range pages() {
		t.Run(page, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.Render(rec, http.StatusOK, page, data)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), "</html>") {
				t.Error("layout not rendered")
			}
		})
	}
}

// Every POST form must carry the CSRF token, otherwise the CSRF middleware
// would reject it.
func TestEveryPostFormHasCSRFToken(t *testing.T) {
	r := newRenderer(t)
	formRe := regexp.MustCompile(`(?s)<form[^>]*method="post"[^>]*>(.*?)</form>`)
	for page, data := range pages() {
		rec := httptest.NewRecorder()
		r.Render(rec, http.StatusOK, page, data)
		for _, m := range formRe.FindAllStringSubmatch(rec.Body.String(), -1) {
			if !strings.Contains(m[1], `name="csrf_token" value="tok"`) {
				t.Errorf("page %s has a POST form without a CSRF token", page)
			}
		}
	}
}

func TestRenderEscapesUserInput(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	evil := &models.User{DisplayName: `<script>alert(1)</script>`, Email: "x@y.z"}
	r.Render(rec, http.StatusOK, "dashboard", &render.PageData{CurrentUser: evil})
	if strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Error("user input was not escaped")
	}
}

func TestRenderUnknownPage(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "nope", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", rec.Code)
	}
}

func TestDatesUseUserTimezone(t *testing.T) {
	r := newRenderer(t)
	login := time.Date(2026, 1, 1, 21, 30, 0, 0, time.UTC)
	u := &models.User{DisplayName: "Amina", Email: "a@b.co", Timezone: "Africa/Nairobi", LastLoginAt: &login}
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "dashboard", &render.PageData{CurrentUser: u})
	if !strings.Contains(rec.Body.String(), "2 Jan 2026 00:30 EAT") {
		t.Errorf("last login not shown in Nairobi time:\n%s", rec.Body.String())
	}
}
