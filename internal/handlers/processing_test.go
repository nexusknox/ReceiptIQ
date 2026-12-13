package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/extract"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/ocr"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

// stubExtractor returns text or err for every receipt.
type stubExtractor struct {
	text string
	err  error
}

func (s *stubExtractor) Extract(context.Context, string, []byte) (*extract.Result, error) {
	if s.err != nil {
		return nil, s.err
	}
	c := 91.0
	return &extract.Result{PageCount: 1, Pages: []extract.Page{{Number: 1, Method: models.MethodOCR,
		Text: s.text, Confidence: &c, Words: 4}}}, nil
}

// processAll runs the processor until the queue is empty, as the
// background workers would.
func (a *app) processAll(t *testing.T) {
	t.Helper()
	for i := 0; i < 20; i++ {
		out, err := a.proc.ProcessNext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if out == service.OutcomeIdle {
			return
		}
	}
	t.Fatal("queue did not drain")
}

type statusJSON struct {
	Status   string `json:"status"`
	Label    string `json:"label"`
	Message  string `json:"message"`
	InQueue  bool   `json:"in_queue"`
	CanRetry bool   `json:"can_retry"`
}

func (b *browser) status(path string) (statusJSON, response) {
	b.t.Helper()
	res := b.get(path + "/status")
	var s statusJSON
	if res.status == http.StatusOK {
		if ct := res.header.Get("Content-Type"); ct != "application/json" {
			b.t.Fatalf("status content type %q", ct)
		}
		if err := json.Unmarshal([]byte(res.body), &s); err != nil {
			b.t.Fatalf("status JSON %q: %v", res.body, err)
		}
	}
	return s, res
}

func TestStatusPollingAndExtractedText(t *testing.T) {
	a := newApp(t)
	alice := registerAs(t, a, "Alice", "alice@example.com")
	bob := registerAs(t, a, "Bob", "bob@example.com")
	a.extractor.text = "CORNER SHOP <script>alert(1)</script>\nTOTAL 12.50"

	path := alice.mustUpload("shop.png", testutil.PNG(5, 5))
	page := alice.get(path)
	if !strings.Contains(page.body, `data-status-url="`+path+`/status"`) || !strings.Contains(page.body, "Extracting text") {
		t.Fatalf("queued receipt page lacks polling:\n%s", page.body)
	}
	s, res := alice.status(path)
	if res.header.Get("Cache-Control") != "no-store" || s.Status != "pending" || s.Label != "Uploaded" ||
		!s.InQueue || s.CanRetry {
		t.Fatalf("pending status %+v", s)
	}

	// Other users and missing receipts get a JSON 404.
	for _, p := range []string{path, "/receipts/999999", "/receipts/abc"} {
		if _, res := bob.status(p); res.status != http.StatusNotFound ||
			res.header.Get("Content-Type") != "application/json" || strings.Contains(res.body, "shop") {
			t.Errorf("bob status %s: %d %q", p, res.status, res.body)
		}
	}
	// Anonymous requests are sent to the login page.
	if res := a.browser(t).get(path + "/status"); res.status != http.StatusSeeOther ||
		!strings.HasPrefix(res.location, "/login") {
		t.Errorf("anonymous status: %d %s", res.status, res.location)
	}

	a.processAll(t)
	s, _ = alice.status(path)
	if s.Status != "text_extracted" || s.Label != "Text extracted" || s.InQueue {
		t.Fatalf("after processing %+v", s)
	}
	page = alice.get(path)
	for _, want := range []string{"Extracted text", "CORNER SHOP &lt;script&gt;alert(1)&lt;/script&gt;\nTOTAL 12.50",
		"OCR confidence: 91%", "Text extracted"} {
		if !strings.Contains(page.body, want) {
			t.Errorf("receipt page lacks %q", want)
		}
	}
	if strings.Contains(page.body, "<script>alert(1)") || strings.Contains(page.body, "data-status-url") {
		t.Error("extracted text not escaped, or still polling")
	}
	if res := bob.get(path); res.status != http.StatusNotFound || strings.Contains(res.body, "CORNER SHOP") {
		t.Errorf("bob sees alice's text: %d", res.status)
	}
	// The status filter knows the new status.
	if list := alice.get("/receipts?status=text_extracted"); !strings.Contains(list.body, "shop.png") {
		t.Error("text_extracted filter does not list the receipt")
	}
}

func TestRetryFailedReceipt(t *testing.T) {
	a := newApp(t)
	alice := registerAs(t, a, "Alice", "alice@example.com")
	bob := registerAs(t, a, "Bob", "bob@example.com")
	a.extractor.err = ocr.ErrNotInstalled

	path := alice.mustUpload("photo.jpg", testutil.JPEG(5, 5))
	a.processAll(t)
	page := alice.get(path)
	if !strings.Contains(page.body, "Tesseract OCR is not installed") || !strings.Contains(page.body, `action="`+path+`/retry"`) {
		t.Fatalf("failed receipt page:\n%s", page.body)
	}
	if s, _ := alice.status(path); s.Status != "failed" || !s.CanRetry || !strings.Contains(s.Message, "Tesseract") {
		t.Errorf("failed status %+v", s)
	}

	// Without a CSRF token the retry is refused.
	if res := alice.postRaw(path+"/retry", url.Values{}); res.status != http.StatusForbidden {
		t.Errorf("retry without CSRF: %d", res.status)
	}
	if res := alice.postRaw(path+"/retry", url.Values{"csrf_token": {"forged"}}); res.status != http.StatusForbidden {
		t.Errorf("retry with a forged token: %d", res.status)
	}
	// Bob cannot retry Alice's receipt, nor learn that it exists.
	if res := bob.post("/receipts", path+"/retry", nil); res.status != http.StatusNotFound {
		t.Errorf("bob retry: %d", res.status)
	}
	if s, _ := alice.status(path); s.Status != "failed" {
		t.Fatalf("refused retries changed the status: %+v", s)
	}

	// "Tesseract installed": retry succeeds.
	a.extractor.err, a.extractor.text = nil, "RECEIPT TEXT"
	res := alice.post(path, path+"/retry", nil)
	if res.status != http.StatusSeeOther || res.location != path {
		t.Fatalf("retry: %d %s", res.status, res.location)
	}
	page = alice.get(path)
	if !strings.Contains(page.body, "queued for text extraction again") || !strings.Contains(page.body, "data-status-url") {
		t.Errorf("after retry:\n%s", page.body)
	}
	a.processAll(t)
	if page := alice.get(path); !strings.Contains(page.body, "RECEIPT TEXT") {
		t.Error("text not shown after a successful retry")
	}

	// Retrying a receipt that has not failed is refused politely.
	res = alice.post(path, path+"/retry", nil)
	if res.status != http.StatusSeeOther {
		t.Fatalf("retry extracted: %d", res.status)
	}
	if page := alice.get(path); !strings.Contains(page.body, "Only receipts whose processing failed can be retried") {
		t.Error("missing 'cannot retry' message")
	}
	if res := alice.post(path, "/receipts/999999/retry", nil); res.status != http.StatusNotFound {
		t.Errorf("retry missing: %d", res.status)
	}
}
