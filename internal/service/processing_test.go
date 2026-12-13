package service_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/extract"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/ocr"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/storage"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

// fakeExtractor answers with fn and records the file types it saw.
type fakeExtractor struct {
	mu    sync.Mutex
	types []string
	fn    func(ctx context.Context, fileType string, data []byte) (*extract.Result, error)
}

func (f *fakeExtractor) Extract(ctx context.Context, fileType string, data []byte) (*extract.Result, error) {
	f.mu.Lock()
	f.types = append(f.types, fileType)
	f.mu.Unlock()
	return f.fn(ctx, fileType, data)
}

func conf(v float64) *float64 { return &v }

func ocrResult(text string, confidence float64, words int) *extract.Result {
	return &extract.Result{PageCount: 1, Pages: []extract.Page{{Number: 1, Method: models.MethodOCR, Text: text,
		Confidence: conf(confidence), Words: words}}}
}

type procFixture struct {
	proc     *service.ProcessingService
	receipts *testutil.MemoryReceipts
	queue    *testutil.MemoryProcessing
	texts    *testutil.MemoryTexts
	upload   *service.ReceiptService
	files    *storage.Local
	clock    *testutil.Clock
	ext      *fakeExtractor
}

func newProcFixture(t *testing.T, opts service.ProcessingOptions) *procFixture {
	t.Helper()
	store := testutil.NewMemoryStore()
	files, err := storage.NewLocal(filepath.Join(t.TempDir(), "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	if opts.Timeout == 0 {
		opts.Timeout = 5 * time.Second
	}
	if opts.OCRLanguage == "" {
		opts.OCRLanguage = "eng"
	}
	f := &procFixture{
		receipts: store.Receipts(),
		queue:    store.Processing(),
		texts:    store.Texts(),
		files:    files,
		clock:    testutil.NewClock(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)),
		ext: &fakeExtractor{fn: func(context.Context, string, []byte) (*extract.Result, error) {
			return ocrResult("SHOP\nTOTAL 1.00", 88, 3), nil
		}},
	}
	f.upload = service.NewReceiptService(f.receipts, f.texts, files, 1<<20, testutil.DiscardLogger())
	f.proc, err = service.NewProcessingService(f.queue, files, f.ext, opts, testutil.DiscardLogger(),
		service.WithClock(f.clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *procFixture) add(t *testing.T, name string, content []byte) *models.Receipt {
	t.Helper()
	r, err := f.upload.Upload(context.Background(), 1, upload(name, content))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *procFixture) next(t *testing.T) service.Outcome {
	t.Helper()
	out, err := f.proc.ProcessNext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProcessImageReceipt(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	if out := f.next(t); out != service.OutcomeIdle {
		t.Fatalf("empty queue outcome %v", out)
	}
	r := f.add(t, "r.png", testutil.PNG(10, 10))
	if out := f.next(t); out != service.OutcomeDone {
		t.Fatalf("outcome %v", out)
	}
	got := f.receipts.Get(r.ID)
	if got.Status != models.ReceiptTextExtracted || got.StatusMessage != "" {
		t.Fatalf("receipt %+v", got)
	}
	text, err := f.texts.GetForUser(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if text.Method != models.MethodOCR || text.Content != "SHOP\nTOTAL 1.00" || text.CharCount != 15 ||
		text.PageCount != 1 || text.Confidence == nil || *text.Confidence != 88 || text.OCRLanguage != "eng" ||
		len(text.Pages) != 1 || text.Pages[0].End != 15 || text.Notice != "" {
		t.Errorf("text %+v", text)
	}
	if f.ext.types[0] != "png" {
		t.Errorf("file type %q", f.ext.types[0])
	}
}

func TestProcessMixedPDFBuildsPagesAndNotice(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		return &extract.Result{PageCount: 4, Truncated: true, UnreadablePages: 2, OCRError: ocr.ErrNotInstalled,
			Pages: []extract.Page{
				{Number: 1, Method: models.MethodPDFText, Text: "Invoice é1"},
				{Number: 3, Method: models.MethodOCR, Text: "Scan", Confidence: conf(90), Words: 3},
				{Number: 4, Method: models.MethodOCR, Text: "More", Confidence: conf(50), Words: 1},
			}}, nil
	}
	r := f.add(t, "inv.pdf", []byte("%PDF-1.4\nwhatever"))
	f.next(t)
	text, err := f.texts.GetForUser(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if text.Method != models.MethodMixed || text.Content != "Invoice é1\n\nScan\n\nMore" || text.PageCount != 4 {
		t.Fatalf("text %+v", text)
	}
	// Offsets count characters, not bytes.
	if p := text.Pages[1]; p.Number != 3 || p.Start != 12 || p.End != 16 || text.CharCount != 22 {
		t.Errorf("pages %+v chars %d", text.Pages, text.CharCount)
	}
	// Word-weighted mean confidence: (90*3 + 50*1) / 4 = 80.
	if text.Confidence == nil || *text.Confidence != 80 {
		t.Errorf("confidence %v", text.Confidence)
	}
	if !strings.Contains(text.Notice, "2 scanned pages could not be read because Tesseract OCR is not installed") ||
		!strings.Contains(text.Notice, "only its first part") {
		t.Errorf("notice %q", text.Notice)
	}
}

func TestProcessPDFTextHasNoConfidence(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{})
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		return &extract.Result{PageCount: 1, Pages: []extract.Page{{Number: 1, Method: models.MethodPDFText, Text: "Text"}}}, nil
	}
	r := f.add(t, "a.pdf", []byte("%PDF-1.4\nx"))
	f.next(t)
	text, _ := f.texts.GetForUser(context.Background(), 1, r.ID)
	if text.Method != models.MethodPDFText || text.Confidence != nil || text.OCRLanguage != "" {
		t.Errorf("text %+v", text)
	}
}

func TestPermanentFailures(t *testing.T) {
	cases := []struct {
		name     string
		fileType string
		err      error
		want     string
	}{
		{"tesseract missing", "png", fmt.Errorf("wrapped: %w", ocr.ErrNotInstalled), "Tesseract OCR is not installed"},
		{"language missing", "png", ocr.ErrLanguageMissing, `language data for "eng"`},
		{"ocr timeout", "png", ocr.ErrTimeout, "took too long"},
		{"ocr failed", "png", ocr.ErrFailed, "Text recognition failed"},
		{"ocr output", "png", ocr.ErrOutputTooLarge, "Text recognition failed"},
		{"bad image", "png", ocr.ErrImage, "image could not be read"},
		{"no text image", "png", extract.ErrNoText, "No text could be recognized"},
		{"no text pdf", "pdf", extract.ErrNoText, "No text was found in this PDF"},
		{"encrypted", "pdf", extract.ErrEncrypted, "password-protected"},
		{"malformed", "pdf", extract.ErrMalformed, "could not be read"},
		{"too large", "pdf", extract.ErrTooLarge, "too large"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
			f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) { return nil, c.err }
			content := testutil.PNG(5, 5)
			if c.fileType == "pdf" {
				content = []byte("%PDF-1.4\nx")
			}
			r := f.add(t, "r."+c.fileType, content)
			if out := f.next(t); out != service.OutcomeDone {
				t.Fatalf("outcome %v", out)
			}
			got := f.receipts.Get(r.ID)
			if got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, c.want) ||
				got.ProcessingError == "" || got.ProcessingAttempts != 1 {
				t.Errorf("receipt %+v", got)
			}
			if strings.Contains(got.StatusMessage, "wrapped") || got.StatusMessage == got.ProcessingError {
				t.Errorf("internal error leaked into the user message: %q", got.StatusMessage)
			}
		})
	}
}

func TestMissingTesseractIsRetryableAfterInstall(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	installed := false
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		if !installed {
			return nil, ocr.ErrNotInstalled
		}
		return ocrResult("NOW READABLE", 90, 2), nil
	}
	r := f.add(t, "r.png", testutil.PNG(5, 5))
	f.next(t)
	if got := f.receipts.Get(r.ID); got.Status != models.ReceiptFailed {
		t.Fatalf("status %s", got.Status)
	}
	installed = true
	if err := f.upload.Retry(context.Background(), 1, r.ID); err != nil {
		t.Fatal(err)
	}
	f.next(t)
	if got := f.receipts.Get(r.ID); got.Status != models.ReceiptTextExtracted || got.ProcessingAttempts != 1 {
		t.Fatalf("after retry %+v", got)
	}
}

func TestTransientErrorsBackOffThenFail(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 2, RetryBackoff: 10 * time.Second})
	calls := 0
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		calls++
		return nil, errors.New("start tesseract: resource temporarily unavailable")
	}
	r := f.add(t, "r.png", testutil.PNG(5, 5))

	if out := f.next(t); out != service.OutcomeRetry {
		t.Fatalf("first outcome %v", out)
	}
	got := f.receipts.Get(r.ID)
	if got.Status != models.ReceiptPending || !strings.Contains(got.StatusMessage, "retried automatically") ||
		got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(f.clock.Now().Add(10*time.Second)) {
		t.Fatalf("after first failure %+v", got)
	}
	// Not claimable during the back-off.
	if out := f.next(t); out != service.OutcomeIdle {
		t.Fatalf("claimed during back-off: %v", out)
	}
	f.clock.Advance(10 * time.Second)
	f.next(t)
	got = f.receipts.Get(r.ID)
	if got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(f.clock.Now().Add(20*time.Second)) {
		t.Fatalf("second back-off should double: %+v", got.NextAttemptAt)
	}
	f.clock.Advance(20 * time.Second)
	if out := f.next(t); out != service.OutcomeDone {
		t.Fatalf("final outcome %v", out)
	}
	got = f.receipts.Get(r.ID)
	if got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, "failed 3 times") || calls != 3 {
		t.Errorf("after retries: %+v (calls %d)", got, calls)
	}
}

func TestZeroRetriesFailsAtOnce(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 0})
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) { return nil, errors.New("temp") }
	r := f.add(t, "r.png", testutil.PNG(5, 5))
	if out := f.next(t); out != service.OutcomeDone || f.receipts.Get(r.ID).Status != models.ReceiptFailed {
		t.Errorf("outcome %v status %s", out, f.receipts.Get(r.ID).Status)
	}
}

func TestDatabaseErrorOnCompleteIsRetried(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	r := f.add(t, "r.png", testutil.PNG(5, 5))
	f.queue.FailComplete = errors.New("connection reset")
	if out := f.next(t); out != service.OutcomeRetry {
		t.Fatalf("outcome %v", out)
	}
	if got := f.receipts.Get(r.ID); got.Status != models.ReceiptPending {
		t.Errorf("status %s", got.Status)
	}
}

func TestProcessingTimeout(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3, Timeout: 100 * time.Millisecond})
	release := make(chan struct{})
	defer close(release)
	// An extractor that ignores cancellation must not hold the worker.
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		<-release
		return nil, nil
	}
	r := f.add(t, "r.png", testutil.PNG(5, 5))
	start := time.Now()
	f.next(t)
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not enforced")
	}
	got := f.receipts.Get(r.ID)
	if got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, "took longer than") {
		t.Errorf("receipt %+v", got)
	}
}

func TestExtractorPanicIsAPermanentFailure(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) { panic("parser bug") }
	r := f.add(t, "r.pdf", []byte("%PDF-1.4\nx"))
	f.next(t)
	if got := f.receipts.Get(r.ID); got.Status != models.ReceiptFailed || !strings.Contains(got.ProcessingError, "parser bug") {
		t.Errorf("receipt %+v", got)
	}
}

func TestShutdownRequeuesWithoutDelay(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	ctx, cancel := context.WithCancel(context.Background())
	f.ext.fn = func(ctx context.Context, _ string, _ []byte) (*extract.Result, error) {
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r := f.add(t, "r.png", testutil.PNG(5, 5))
	out, err := f.proc.ProcessNext(ctx)
	if err != nil || out != service.OutcomeRetry {
		t.Fatalf("outcome %v err %v", out, err)
	}
	got := f.receipts.Get(r.ID)
	if got.Status != models.ReceiptPending || got.StatusMessage != "" || got.NextAttemptAt == nil ||
		got.NextAttemptAt.After(f.clock.Now()) {
		t.Errorf("receipt %+v", got)
	}
}

func TestStoredFileProblemsArePermanent(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	missing := f.add(t, "gone.png", testutil.PNG(5, 5))
	if err := f.files.Delete(context.Background(), missing.StorageKey); err != nil {
		t.Fatal(err)
	}
	f.next(t)
	if got := f.receipts.Get(missing.ID); got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, "missing") {
		t.Errorf("missing file: %+v", got)
	}

	changed := f.add(t, "changed.png", testutil.PNG(5, 5))
	f.receipts.SetChecksum(changed.ID, strings.Repeat("0", 64))
	f.next(t)
	if got := f.receipts.Get(changed.ID); got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, "does not match") {
		t.Errorf("checksum: %+v", got)
	}
	if len(f.ext.types) != 0 {
		t.Error("extractor must not run for bad files")
	}
}

func TestResultDiscardedWhenReceiptDeletedDuringProcessing(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 3})
	var r *models.Receipt
	f.ext.fn = func(context.Context, string, []byte) (*extract.Result, error) {
		if err := f.upload.Delete(context.Background(), 1, r.ID); err != nil {
			t.Error(err)
		}
		return ocrResult("late", 90, 1), nil
	}
	r = f.add(t, "r.png", testutil.PNG(5, 5))
	if out := f.next(t); out != service.OutcomeDone {
		t.Fatalf("outcome %v", out)
	}
	if _, err := f.texts.GetForUser(context.Background(), 1, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("text stored for a deleted receipt: %v", err)
	}
}

func TestClaimErrorIsReported(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{})
	f.queue.FailClaim = errors.New("db down")
	if _, err := f.proc.ProcessNext(context.Background()); err == nil {
		t.Error("expected error")
	}
}

func TestRecoverStale(t *testing.T) {
	f := newProcFixture(t, service.ProcessingOptions{MaxRetries: 1, Timeout: time.Minute})
	a := f.add(t, "a.png", testutil.PNG(5, 5))
	f.queue.ClaimNext(context.Background(), f.clock.Now())

	if n, _ := f.proc.RecoverStale(context.Background()); n != 0 {
		t.Fatalf("fresh run recovered: %d", n)
	}
	f.clock.Advance(f.proc.StaleAfter() + time.Second)
	if n, err := f.proc.RecoverStale(context.Background()); n != 1 || err != nil {
		t.Fatalf("recovered %d %v", n, err)
	}
	if got := f.receipts.Get(a.ID); got.Status != models.ReceiptPending {
		t.Errorf("status %s", got.Status)
	}
	// Second interruption uses up MaxAttempts (2): failed.
	f.queue.ClaimNext(context.Background(), f.clock.Now())
	f.clock.Advance(f.proc.StaleAfter() + time.Second)
	f.proc.RecoverStale(context.Background())
	if got := f.receipts.Get(a.ID); got.Status != models.ReceiptFailed || !strings.Contains(got.StatusMessage, "interrupted") {
		t.Errorf("receipt %+v", got)
	}
}

func TestNewProcessingServiceValidates(t *testing.T) {
	if _, err := service.NewProcessingService(nil, nil, nil, service.ProcessingOptions{}, testutil.DiscardLogger()); err == nil {
		t.Error("zero timeout accepted")
	}
	if _, err := service.NewProcessingService(nil, nil, nil, service.ProcessingOptions{Timeout: time.Second, MaxRetries: -1},
		testutil.DiscardLogger()); err == nil {
		t.Error("negative retries accepted")
	}
}
