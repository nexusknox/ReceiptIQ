package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/repository"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

type queueFixture struct {
	db       *sql.DB
	receipts *repository.ReceiptRepository
	queue    *repository.ProcessingRepository
	texts    *repository.ReceiptTextRepository
	alice    *models.User
	bob      *models.User
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	db := testutil.TestDB(t)
	f := &queueFixture{
		db:       db,
		receipts: repository.NewReceiptRepository(db),
		queue:    repository.NewProcessingRepository(db),
		texts:    repository.NewReceiptTextRepository(db),
		alice:    newUser("alice@example.com"),
		bob:      newUser("bob@example.com"),
	}
	users := repository.NewUserRepository(db)
	for _, u := range []*models.User{f.alice, f.bob} {
		if err := users.Create(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *queueFixture) upload(t *testing.T, u *models.User, name string) *models.Receipt {
	t.Helper()
	r := newReceipt(u.ID, name)
	if err := f.receipts.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func sampleText() *models.ReceiptText {
	conf := 87.456
	return &models.ReceiptText{
		Method:      models.MethodMixed,
		Content:     "SHOP\nTOTAL 12.50\n\nPage two",
		CharCount:   26,
		PageCount:   2,
		Pages:       []models.TextPage{{Number: 1, Method: models.MethodPDFText, Start: 0, End: 16}, {Number: 2, Method: models.MethodOCR, Confidence: &conf, Start: 18, End: 26}},
		Confidence:  &conf,
		OCRLanguage: "eng",
		Notice:      "note",
		DurationMS:  42,
	}
}

func TestProcessingQueueLifecycle(t *testing.T) {
	f := newQueueFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, err := f.queue.ClaimNext(ctx, now); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("empty queue: %v", err)
	}
	first := f.upload(t, f.alice, "first.jpg")
	second := f.upload(t, f.bob, "second.pdf")

	claimed, err := f.queue.ClaimNext(ctx, now)
	if err != nil || claimed.ID != first.ID || claimed.Status != models.ReceiptProcessing ||
		claimed.ProcessingAttempts != 1 || claimed.ProcessingStartedAt == nil {
		t.Fatalf("claim oldest: %+v %v", claimed, err)
	}

	// A transient failure requeues with back-off: not claimable before
	// notBefore, keeping the attempt count.
	if err := f.queue.Requeue(ctx, claimed, "will retry", "boom", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := f.receipts.GetForUser(ctx, f.alice.ID, first.ID)
	if got.Status != models.ReceiptPending || got.StatusMessage != "will retry" || got.ProcessingError != "boom" ||
		got.NextAttemptAt == nil || got.ProcessingAttempts != 1 {
		t.Fatalf("after requeue: %+v", got)
	}
	// The stale claim can no longer change the receipt.
	if err := f.queue.Fail(ctx, claimed, "x", "y"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("stale fail: %v", err)
	}

	next, err := f.queue.ClaimNext(ctx, now)
	if err != nil || next.ID != second.ID {
		t.Fatalf("backing-off receipt must be skipped: %+v %v", next, err)
	}
	if err := f.queue.Complete(ctx, next, sampleText()); err != nil {
		t.Fatal(err)
	}
	done, _ := f.receipts.GetForUser(ctx, f.bob.ID, second.ID)
	if done.Status != models.ReceiptTextExtracted || done.ProcessingStartedAt != nil {
		t.Fatalf("after complete: %+v", done)
	}
	text, err := f.texts.GetForUser(ctx, f.bob.ID, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if text.Method != models.MethodMixed || text.Content != sampleText().Content || text.PageCount != 2 ||
		len(text.Pages) != 2 || text.Pages[1].Start != 18 || text.Pages[1].Confidence == nil ||
		text.Confidence == nil || *text.Confidence != 87.46 || text.OCRLanguage != "eng" || text.DurationMS != 42 {
		t.Fatalf("stored text: %+v", text)
	}
	// Text is owner-only.
	if _, err := f.texts.GetForUser(ctx, f.alice.ID, second.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("alice reading bob's text: %v", err)
	}

	// After the back-off the first receipt is claimable again, as attempt 2.
	again, err := f.queue.ClaimNext(ctx, now.Add(2*time.Minute))
	if err != nil || again.ID != first.ID || again.ProcessingAttempts != 2 {
		t.Fatalf("claim after back-off: %+v %v", again, err)
	}
	if err := f.queue.Fail(ctx, again, "Could not read.", strings.Repeat("é", 3000)); err != nil {
		t.Fatal(err)
	}
	failed, _ := f.receipts.GetForUser(ctx, f.alice.ID, first.ID)
	if failed.Status != models.ReceiptFailed || failed.StatusMessage != "Could not read." ||
		len(failed.ProcessingError) > 2000 {
		t.Fatalf("after fail: %+v", failed)
	}
}

func TestCompleteDiscardsResultForDeletedOrRetriedReceipt(t *testing.T) {
	f := newQueueFixture(t)
	ctx := context.Background()
	now := time.Now()

	r := f.upload(t, f.alice, "a.jpg")
	claimed, _ := f.queue.ClaimNext(ctx, now)
	if _, err := f.receipts.DeleteForUser(ctx, f.alice.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.queue.Complete(ctx, claimed, sampleText()); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("complete after delete: %v", err)
	}

	// A receipt failed, retried and claimed again: the old run's result
	// must not overwrite the new run.
	r2 := f.upload(t, f.alice, "b.jpg")
	old, _ := f.queue.ClaimNext(ctx, now)
	if err := f.queue.Fail(ctx, old, "failed", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, r2.ID); err != nil {
		t.Fatal(err)
	}
	fresh, _ := f.queue.ClaimNext(ctx, now)
	if fresh.ProcessingAttempts != 1 {
		t.Fatalf("retry must reset attempts: %+v", fresh)
	}
	stale := *fresh
	stale.ProcessingAttempts = 7
	if err := f.queue.Complete(ctx, &stale, sampleText()); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("stale complete: %v", err)
	}
	if err := f.queue.Complete(ctx, fresh, sampleText()); err != nil {
		t.Errorf("current complete: %v", err)
	}

	// Deleting a receipt removes its text.
	if _, err := f.receipts.DeleteForUser(ctx, f.alice.ID, r2.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	f.db.QueryRowContext(ctx, `SELECT count(*) FROM receipt_texts`).Scan(&n)
	if n != 0 {
		t.Errorf("%d texts left after delete", n)
	}
}

func TestRetryForUser(t *testing.T) {
	f := newQueueFixture(t)
	ctx := context.Background()
	r := f.upload(t, f.alice, "a.jpg")

	// Pending: no-op.
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, r.ID); err != nil {
		t.Errorf("retry pending: %v", err)
	}
	claimed, _ := f.queue.ClaimNext(ctx, time.Now())
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, r.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry processing: %v", err)
	}
	f.queue.Fail(ctx, claimed, "nope", "detail")
	if err := f.receipts.RetryForUser(ctx, f.bob.ID, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob retrying alice's receipt: %v", err)
	}
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, 999999); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("missing receipt: %v", err)
	}
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := f.receipts.GetForUser(ctx, f.alice.ID, r.ID)
	if got.Status != models.ReceiptPending || got.StatusMessage != "" || got.ProcessingAttempts != 0 ||
		got.ProcessingError != "" {
		t.Errorf("after retry: %+v", got)
	}

	// Extracted receipts cannot be retried.
	claimed, _ = f.queue.ClaimNext(ctx, time.Now())
	f.queue.Complete(ctx, claimed, sampleText())
	if err := f.receipts.RetryForUser(ctx, f.alice.ID, r.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry extracted: %v", err)
	}
}

func TestRecoverStale(t *testing.T) {
	f := newQueueFixture(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)

	a := f.upload(t, f.alice, "a.jpg")
	b := f.upload(t, f.alice, "b.jpg")
	ca, _ := f.queue.ClaimNext(ctx, start)
	cb, _ := f.queue.ClaimNext(ctx, start)
	// b has used up its attempts.
	f.db.ExecContext(ctx, `UPDATE receipts SET processing_attempts = 3 WHERE id = $1`, cb.ID)
	_ = ca

	// A recent claim is not stale.
	c := f.upload(t, f.alice, "c.jpg")
	f.queue.ClaimNext(ctx, time.Now())

	n, err := f.queue.RecoverStale(ctx, time.Now().Add(-10*time.Minute), 3, "interrupted")
	if err != nil || n != 2 {
		t.Fatalf("recovered %d (%v), want 2", n, err)
	}
	ga, _ := f.receipts.GetForUser(ctx, f.alice.ID, a.ID)
	gb, _ := f.receipts.GetForUser(ctx, f.alice.ID, b.ID)
	gc, _ := f.receipts.GetForUser(ctx, f.alice.ID, c.ID)
	if ga.Status != models.ReceiptPending || gb.Status != models.ReceiptFailed || gb.StatusMessage != "interrupted" ||
		gc.Status != models.ReceiptProcessing {
		t.Errorf("statuses: a=%s b=%s(%q) c=%s", ga.Status, gb.Status, gb.StatusMessage, gc.Status)
	}
}

func TestConcurrentClaimsNeverShareAReceipt(t *testing.T) {
	f := newQueueFixture(t)
	ctx := context.Background()
	const n = 12
	for i := 0; i < n; i++ {
		f.upload(t, f.alice, "r.jpg")
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				r, err := f.queue.ClaimNext(ctx, time.Now())
				if errors.Is(err, models.ErrNotFound) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[r.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("claimed %d distinct receipts, want %d", len(seen), n)
	}
	for id, c := range seen {
		if c != 1 {
			t.Errorf("receipt %d claimed %d times", id, c)
		}
	}
}
