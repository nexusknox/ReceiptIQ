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
	"github.com/nexusknox/receiptiq/internal/service"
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

var user = &models.User{ID: 1, DisplayName: "Amina Student", Email: "amina@example.com", Timezone: "Africa/Nairobi"}

var (
	imageReceipt = models.Receipt{ID: 7, UserID: 1, OriginalFilename: "shop.jpg", FileType: "jpeg",
		ContentType: "image/jpeg", SizeBytes: 2048, Status: models.ReceiptPending,
		CreatedAt: time.Date(2026, 3, 1, 22, 15, 0, 0, time.UTC)}
	pdfReceipt = models.Receipt{ID: 8, UserID: 1, OriginalFilename: "invoice.pdf", FileType: "pdf",
		ContentType: "application/pdf", SizeBytes: 4096, Status: models.ReceiptFailed, StatusMessage: "OCR failed",
		CreatedAt: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)}
)

func listPage() *service.ReceiptPage {
	return &service.ReceiptPage{Receipts: []models.Receipt{imageReceipt, pdfReceipt}, Status: models.ReceiptPending,
		Query: "a&b", Page: 2, TotalPages: 3, Total: 45}
}

func pages() map[string]*render.PageData {
	return map[string]*render.PageData{
		"home":     {CSRFToken: "tok"},
		"login":    {CSRFToken: "tok", Form: map[string]string{"email": "a@b.co"}},
		"register": {CSRFToken: "tok", Errors: validation.Errors{"email": "bad"}},
		"dashboard": {CSRFToken: "tok", CurrentUser: user, Nav: "dashboard", Data: map[string]any{
			"Recent": []models.Receipt{imageReceipt},
			"Counts": map[models.ReceiptStatus]int{models.ReceiptPending: 3, models.ReceiptFailed: 1}}},
		"receipts": {CSRFToken: "tok", CurrentUser: user, Nav: "receipts", Data: map[string]any{"Page": listPage()}},
		"receipt_upload": {CSRFToken: "tok", CurrentUser: user, Nav: "receipts", Errors: validation.Errors{"file": "bad"},
			Data: map[string]any{"MaxBytes": int64(1 << 20), "MaxSize": "1 MB", "Accept": ".pdf"}},
		"receipt":  {CSRFToken: "tok", CurrentUser: user, Nav: "receipts", Data: map[string]any{"Receipt": &imageReceipt}},
		"settings": {CSRFToken: "tok", CurrentUser: user, Nav: "settings", Flash: "Saved"},
		"error":    {CSRFToken: "tok", Data: map[string]any{"Status": 404, "Heading": "Not found", "Message": "x"}},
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

func render1(t *testing.T, page string, data *render.PageData) string {
	t.Helper()
	rec := httptest.NewRecorder()
	newRenderer(t).Render(rec, http.StatusOK, page, data)
	if rec.Code != http.StatusOK {
		t.Fatalf("render %s: %d %s", page, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func TestUploadFormIsMultipart(t *testing.T) {
	body := render1(t, "receipt_upload", pages()["receipt_upload"])
	if !strings.Contains(body, `enctype="multipart/form-data"`) || !strings.Contains(body, `data-max-bytes="1048576"`) {
		t.Errorf("upload form wrong:\n%s", body)
	}
}

func TestReceiptListKeepsFiltersInPagination(t *testing.T) {
	body := render1(t, "receipts", pages()["receipts"])
	for _, want := range []string{
		`href="/receipts?page=1&amp;status=pending&amp;q=a%26b"`,
		`href="/receipts?page=3&amp;status=pending&amp;q=a%26b"`,
		"Page 2 of 3",
		`<option value="pending" selected>`,
		`href="/receipts/8"`,
		"text-bg-danger",
		"2 Mar 2026 12:00 EAT", // shown in the user's time zone
	} {
		if !strings.Contains(body, want) {
			t.Errorf("receipt list lacks %q", want)
		}
	}
}

func TestReceiptPagePreviewsImagesOnly(t *testing.T) {
	data := pages()["receipt"]
	if body := render1(t, "receipt", data); !strings.Contains(body, `<img class="receipt-preview`) ||
		!strings.Contains(body, `src="/receipts/7/file"`) || !strings.Contains(body, "waiting for text extraction") {
		t.Errorf("image receipt page wrong:\n%s", body)
	}
	data.Data = map[string]any{"Receipt": &pdfReceipt}
	body := render1(t, "receipt", data)
	if strings.Contains(body, "<img class=\"receipt-preview") || !strings.Contains(body, "Download PDF") ||
		!strings.Contains(body, "OCR failed") {
		t.Errorf("pdf receipt page wrong:\n%s", body)
	}
}

func TestReceiptPagesEscapeFilenames(t *testing.T) {
	evil := imageReceipt
	evil.OriginalFilename = `<img src=x onerror=alert(1)>.jpg`
	data := pages()["receipt"]
	data.Data = map[string]any{"Receipt": &evil}
	if body := render1(t, "receipt", data); strings.Contains(body, "<img src=x") {
		t.Error("receipt file name was not escaped on the detail page")
	}
	list := pages()["receipts"]
	list.Data = map[string]any{"Page": &service.ReceiptPage{Receipts: []models.Receipt{evil}, Page: 1, TotalPages: 1, Total: 1}}
	if body := render1(t, "receipts", list); strings.Contains(body, "<img src=x") {
		t.Error("receipt file name was not escaped in the list")
	}
}

func TestDashboardShowsReceiptSummary(t *testing.T) {
	body := render1(t, "dashboard", pages()["dashboard"])
	if !strings.Contains(body, `href="/receipts/7"`) || !strings.Contains(body, `href="/receipts?status=failed"`) ||
		strings.Contains(body, `href="/receipts?status=confirmed"`) {
		t.Errorf("dashboard summary wrong:\n%s", body)
	}
}

func TestReceiptPageProcessingStates(t *testing.T) {
	data := pages()["receipt"]

	// Queued receipts poll for status changes and offer no retry.
	body := render1(t, "receipt", data)
	if !strings.Contains(body, `data-status-url="/receipts/7/status"`) || !strings.Contains(body, `data-status="pending"`) ||
		!strings.Contains(body, "Extracting text") || strings.Contains(body, `action="/receipts/7/retry"`) {
		t.Errorf("pending receipt page wrong:\n%s", body)
	}

	// Failed receipts show the reason and a CSRF-protected Retry form.
	data.Data = map[string]any{"Receipt": &pdfReceipt}
	body = render1(t, "receipt", data)
	retryRe := regexp.MustCompile(`(?s)<form method="post" action="/receipts/8/retry">(.*?)</form>`)
	m := retryRe.FindStringSubmatch(body)
	if m == nil || !strings.Contains(m[1], `name="csrf_token" value="tok"`) || strings.Contains(body, "data-status-url") {
		t.Errorf("failed receipt page wrong:\n%s", body)
	}
}

func TestReceiptPageShowsExtractedTextEscaped(t *testing.T) {
	done := imageReceipt
	done.Status = models.ReceiptTextExtracted
	low := 41.6
	text := &models.ReceiptText{Method: models.MethodOCR, Content: "SHOP <b>&</b>\nTOTAL 9.99", CharCount: 24,
		PageCount: 1, Confidence: &low, OCRLanguage: "eng", Notice: "1 scanned page could not be read.", DurationMS: 2400}
	data := pages()["receipt"]
	data.Data = map[string]any{"Receipt": &done, "Text": text}
	body := render1(t, "receipt", data)
	for _, want := range []string{"Extracted text", "OCR (Tesseract)", "OCR confidence: 42%", "Language: eng",
		"2.4 s", "SHOP &lt;b&gt;&amp;&lt;/b&gt;\nTOTAL 9.99", "may contain mistakes", "1 scanned page could not be read."} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "<b>&</b>") || strings.Contains(body, "data-status-url") ||
		strings.Contains(body, "/retry") {
		t.Errorf("extracted receipt page wrong:\n%s", body)
	}

	high := 93.0
	text.Confidence, text.Method, text.Notice = &high, models.MethodPDFText, ""
	if body := render1(t, "receipt", data); strings.Contains(body, "may contain mistakes") {
		t.Error("confident text flagged as inaccurate")
	}
}
