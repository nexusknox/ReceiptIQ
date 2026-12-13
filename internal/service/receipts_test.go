package service_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/storage"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

const testLimit = 64 << 10

type receiptFixture struct {
	svc      *service.ReceiptService
	receipts *testutil.MemoryReceipts
	files    *storage.Local
}

func newReceiptFixture(t *testing.T) receiptFixture {
	t.Helper()
	files, err := storage.NewLocal(filepath.Join(t.TempDir(), "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	store := testutil.NewMemoryStore()
	receipts := store.Receipts()
	return receiptFixture{
		svc:      service.NewReceiptService(receipts, store.Texts(), files, testLimit, testutil.DiscardLogger()),
		receipts: receipts,
		files:    files,
	}
}

// storedCount counts files under the storage root.
func (f receiptFixture) storedCount(t *testing.T) int {
	t.Helper()
	n := 0
	filepath.WalkDir(f.files.Root(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func upload(name string, content []byte) service.UploadInput {
	return service.UploadInput{Filename: name, Size: int64(len(content)), Content: bytes.NewReader(content)}
}

func fieldMsg(t *testing.T, err error, field string) string {
	t.Helper()
	var ve *service.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected validation error, got %v", err)
	}
	return ve.Fields[field]
}

func TestUploadStoresReceipt(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	content := testutil.PNG(20, 40)

	r, err := f.svc.Upload(ctx, 5, upload(`C:\fakepath\..\Shop "March".png`, content))
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.UserID != 5 || r.Status != models.ReceiptPending || r.FileType != "png" ||
		r.ContentType != "image/png" || r.SizeBytes != int64(len(content)) || len(r.ChecksumSHA256) != 64 {
		t.Errorf("receipt = %+v", r)
	}
	if r.OriginalFilename != `Shop "March".png` {
		t.Errorf("filename %q", r.OriginalFilename)
	}
	if !strings.HasPrefix(r.StorageKey, "5/") || !storage.ValidKey(r.StorageKey) {
		t.Errorf("storage key %q", r.StorageKey)
	}

	got, file, err := f.svc.Open(ctx, 5, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, _ := io.ReadAll(file)
	if got.ID != r.ID || !bytes.Equal(data, content) {
		t.Error("stored content differs")
	}
}

func TestUploadAcceptsAllSupportedTypes(t *testing.T) {
	f := newReceiptFixture(t)
	cases := map[string][]byte{
		"a.jpg":  testutil.JPEG(10, 10),
		"b.png":  testutil.PNG(10, 10),
		"c.webp": []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00"),
		"d.pdf":  testutil.PDF(),
	}
	want := map[string]string{"a.jpg": "jpeg", "b.png": "png", "c.webp": "webp", "d.pdf": "pdf"}
	for name, content := range cases {
		r, err := f.svc.Upload(context.Background(), 1, upload(name, content))
		if err != nil || r.FileType != want[name] {
			t.Errorf("%s: %v %v", name, r, err)
		}
	}
}

func TestUploadRejectsInvalidFiles(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	cases := []struct {
		in   service.UploadInput
		want string
	}{
		{service.UploadInput{}, "Choose a receipt file"},
		{upload("big.png", make([]byte, testLimit+1)), "larger than the 64 KB upload limit"},
		{upload("virus.exe", []byte("MZ\x90\x00")), "Only JPEG, PNG, WebP and PDF"},
		{upload("vector.svg", []byte("<svg/>")), "Only JPEG, PNG, WebP and PDF"},
		{upload("fake.jpg", []byte("<html><script>alert(1)</script>")), "do not match"},
		{upload("png.pdf", testutil.PNG(2, 2)), "do not match"},
		{upload("empty.pdf", []byte{}), "empty"},
		{upload("cut.jpg", testutil.JPEG(10, 10)[:20]), "damaged"},
	}
	for _, c := range cases {
		_, err := f.svc.Upload(ctx, 1, c.in)
		if msg := fieldMsg(t, err, "file"); !strings.Contains(msg, c.want) {
			t.Errorf("%q: message %q, want %q", c.in.Filename, msg, c.want)
		}
	}
	if n := f.storedCount(t); n != 0 || f.receipts.Count() != 0 {
		t.Errorf("rejected uploads left %d files, %d records", n, f.receipts.Count())
	}
}

func TestUploadDetectsSizeMismatch(t *testing.T) {
	f := newReceiptFixture(t)
	content := testutil.PNG(4, 4)
	in := upload("x.png", content)
	in.Size-- // declared size disagrees with the body
	_, err := f.svc.Upload(context.Background(), 1, in)
	if msg := fieldMsg(t, err, "file"); !strings.Contains(msg, "incomplete") {
		t.Errorf("message %q", msg)
	}
	if n := f.storedCount(t); n != 0 {
		t.Errorf("%d files left behind", n)
	}
}

func TestUploadRemovesFileWhenRecordFails(t *testing.T) {
	f := newReceiptFixture(t)
	f.receipts.FailCreate = errors.New("db down")
	if _, err := f.svc.Upload(context.Background(), 1, upload("a.pdf", testutil.PDF())); err == nil {
		t.Fatal("expected error")
	}
	if n := f.storedCount(t); n != 0 {
		t.Errorf("orphaned file left behind (%d)", n)
	}
}

func TestReceiptsAreOwnerOnly(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	r, err := f.svc.Upload(ctx, 1, upload("mine.pdf", testutil.PDF()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, 2, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Get by other user: %v", err)
	}
	if _, _, err := f.svc.Open(ctx, 2, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Open by other user: %v", err)
	}
	if err := f.svc.Delete(ctx, 2, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Delete by other user: %v", err)
	}
	if page, _ := f.svc.List(ctx, 2, service.ReceiptQuery{}); page.Total != 0 {
		t.Errorf("other user lists %d receipts", page.Total)
	}
	if f.storedCount(t) != 1 || f.receipts.Count() != 1 {
		t.Error("owner's receipt was affected")
	}
}

func TestDeleteRemovesFile(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	r, _ := f.svc.Upload(ctx, 1, upload("a.jpg", testutil.JPEG(3, 3)))
	if err := f.svc.Delete(ctx, 1, r.ID); err != nil {
		t.Fatal(err)
	}
	if f.storedCount(t) != 0 || f.receipts.Count() != 0 {
		t.Error("file or record not removed")
	}
	if err := f.svc.Delete(ctx, 1, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestOpenMissingFileIsNotFound(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	r, _ := f.svc.Upload(ctx, 1, upload("a.pdf", testutil.PDF()))
	f.files.Delete(ctx, r.StorageKey)
	if _, _, err := f.svc.Open(ctx, 1, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Open: %v", err)
	}
}

func TestListPaginatesAndFilters(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	var ids []int64
	for i := 0; i < service.ReceiptPageSize+5; i++ {
		r, err := f.svc.Upload(ctx, 1, upload("receipt.pdf", testutil.PDF()))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	f.receipts.SetStatus(ids[0], models.ReceiptFailed, "OCR failed")

	p, err := f.svc.List(ctx, 1, service.ReceiptQuery{})
	if err != nil || p.Page != 1 || p.TotalPages != 2 || p.Total != 25 || len(p.Receipts) != 20 || p.HasPrev() || !p.HasNext() {
		t.Fatalf("page 1: %+v %v", p, err)
	}
	if p.Receipts[0].ID != ids[len(ids)-1] {
		t.Error("not newest first")
	}
	p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Page: 2})
	if len(p.Receipts) != 5 || !p.HasPrev() || p.HasNext() {
		t.Errorf("page 2: %d receipts", len(p.Receipts))
	}
	// Out-of-range pages are clamped.
	if p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Page: 99}); p.Page != 2 || len(p.Receipts) != 5 {
		t.Errorf("page 99: page %d, %d receipts", p.Page, len(p.Receipts))
	}
	if p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Page: -3}); p.Page != 1 {
		t.Errorf("page -3: page %d", p.Page)
	}

	p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Status: "failed"})
	if p.Total != 1 || p.Receipts[0].ID != ids[0] || !p.Filtered() {
		t.Errorf("status filter: %+v", p)
	}
	// Unknown statuses are ignored rather than matching nothing.
	if p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Status: "bogus"}); p.Status != "" || p.Total != 25 || p.Filtered() {
		t.Errorf("bogus status: %+v", p)
	}
	if p, _ = f.svc.List(ctx, 1, service.ReceiptQuery{Query: "  nothing-matches  "}); p.Total != 0 || p.TotalPages != 1 || p.Query != "nothing-matches" {
		t.Errorf("search: %+v", p)
	}

	recent, _ := f.svc.Recent(ctx, 1, 3)
	if len(recent) != 3 || recent[0].ID != ids[len(ids)-1] {
		t.Errorf("recent: %d", len(recent))
	}
	counts, _ := f.svc.StatusCounts(ctx, 1)
	if counts[models.ReceiptPending] != 24 || counts[models.ReceiptFailed] != 1 {
		t.Errorf("counts: %v", counts)
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		500:      "500 bytes",
		2048:     "2 KB",
		15 << 20: "15 MB",
		1572864:  "1.5 MB",
	}
	for n, want := range cases {
		if got := service.FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestUploadAndRetryWakeWorkers(t *testing.T) {
	f := newReceiptFixture(t)
	woken := 0
	f.svc.SetQueueNotifier(func() { woken++ })
	ctx := context.Background()

	r, err := f.svc.Upload(ctx, 1, upload("a.png", testutil.PNG(4, 4)))
	if err != nil || woken != 1 {
		t.Fatalf("upload: %v (woken %d)", err, woken)
	}
	if _, err := f.svc.Upload(ctx, 1, upload("bad.png", []byte("nope"))); err == nil || woken != 1 {
		t.Errorf("rejected upload must not wake workers (woken %d)", woken)
	}

	// Only failed receipts can be retried.
	if err := f.svc.Retry(ctx, 1, r.ID); err != nil || woken != 2 {
		t.Errorf("retry pending: %v (woken %d)", err, woken)
	}
	f.receipts.SetStatus(r.ID, models.ReceiptTextExtracted, "")
	if err := f.svc.Retry(ctx, 1, r.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry extracted: %v", err)
	}
	f.receipts.SetStatus(r.ID, models.ReceiptFailed, "OCR failed")
	if err := f.svc.Retry(ctx, 2, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("retry by another user: %v", err)
	}
	if err := f.svc.Retry(ctx, 1, r.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.receipts.Get(r.ID); got.Status != models.ReceiptPending || got.StatusMessage != "" {
		t.Errorf("after retry: %+v", got)
	}
}

func TestTextMissingBeforeProcessing(t *testing.T) {
	f := newReceiptFixture(t)
	ctx := context.Background()
	r, _ := f.svc.Upload(ctx, 1, upload("a.png", testutil.PNG(4, 4)))
	if _, err := f.svc.Text(ctx, 1, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("no text yet: %v", err)
	}
}
