package repository_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/repository"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

var keySeq int

func newReceipt(userID int64, filename string) *models.Receipt {
	keySeq++
	return &models.Receipt{
		UserID:           userID,
		OriginalFilename: filename,
		StorageKey:       fmt.Sprintf("%d/%032x", userID, keySeq),
		FileType:         "jpeg",
		ContentType:      "image/jpeg",
		SizeBytes:        1234,
		ChecksumSHA256:   strings.Repeat("ab", 32),
	}
}

func TestReceiptRepository(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewReceiptRepository(db)
	ctx := context.Background()

	alice, bob := newUser("alice@example.com"), newUser("bob@example.com")
	for _, u := range []*models.User{alice, bob} {
		if err := users.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	r := newReceipt(alice.ID, "Shop 12-03.jpg")
	if err := repo.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.Status != models.ReceiptPending || r.CreatedAt.IsZero() || r.StatusMessage != "" {
		t.Fatalf("defaults not populated: %+v", r)
	}

	got, err := repo.GetForUser(ctx, alice.ID, r.ID)
	if err != nil || got.OriginalFilename != "Shop 12-03.jpg" || got.StorageKey != r.StorageKey ||
		got.SizeBytes != 1234 || got.FileType != "jpeg" || got.UserID != alice.ID {
		t.Fatalf("GetForUser: %+v %v", got, err)
	}
	// Another user's receipt is indistinguishable from a missing one.
	if _, err := repo.GetForUser(ctx, bob.ID, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob reading alice's receipt: %v", err)
	}
	if _, err := repo.DeleteForUser(ctx, bob.ID, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob deleting alice's receipt: %v", err)
	}

	// Storage keys are unique.
	dup := newReceipt(alice.ID, "dup.jpg")
	dup.StorageKey = r.StorageKey
	if err := repo.Create(ctx, dup); err == nil {
		t.Error("duplicate storage key accepted")
	}

	deleted, err := repo.DeleteForUser(ctx, alice.ID, r.ID)
	if err != nil || deleted.StorageKey != r.StorageKey {
		t.Fatalf("DeleteForUser: %+v %v", deleted, err)
	}
	if _, err := repo.GetForUser(ctx, alice.ID, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("receipt should be gone")
	}
	if _, err := repo.DeleteForUser(ctx, alice.ID, r.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("second delete should report not found")
	}
}

func TestReceiptConstraints(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewReceiptRepository(db)
	ctx := context.Background()
	u := newUser("c@example.com")
	if err := users.Create(ctx, u); err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(*models.Receipt){
		"path traversal key": func(r *models.Receipt) { r.StorageKey = "../../etc/passwd" },
		"unsupported type":   func(r *models.Receipt) { r.FileType = "gif" },
		"empty file":         func(r *models.Receipt) { r.SizeBytes = 0 },
		"bad checksum":       func(r *models.Receipt) { r.ChecksumSHA256 = "xyz" },
		"empty filename":     func(r *models.Receipt) { r.OriginalFilename = "" },
		"unknown user":       func(r *models.Receipt) { r.UserID = 999999 },
	}
	for name, mutate := range cases {
		r := newReceipt(u.ID, "ok.png")
		mutate(r)
		if err := repo.Create(ctx, r); err == nil {
			t.Errorf("%s: insert should fail", name)
		}
	}

	r := newReceipt(u.ID, "ok.png")
	if err := repo.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE receipts SET status = 'bogus' WHERE id = $1`, r.ID); err == nil {
		t.Error("unknown status accepted")
	}
	for _, s := range models.ReceiptStatuses {
		if _, err := db.ExecContext(ctx, `UPDATE receipts SET status = $2 WHERE id = $1`, r.ID, string(s)); err != nil {
			t.Errorf("status %s rejected: %v", s, err)
		}
	}

	// updated_at trigger fires.
	before, _ := repo.GetForUser(ctx, u.ID, r.ID)
	time.Sleep(10 * time.Millisecond)
	db.ExecContext(ctx, `UPDATE receipts SET status_message = 'x' WHERE id = $1`, r.ID)
	after, _ := repo.GetForUser(ctx, u.ID, r.ID)
	if !after.UpdatedAt.After(before.UpdatedAt) {
		t.Error("updated_at trigger did not fire")
	}

	// Deleting a user cascades to their receipts.
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	db.QueryRowContext(ctx, `SELECT count(*) FROM receipts`).Scan(&count)
	if count != 0 {
		t.Errorf("receipts not cascaded: %d left", count)
	}
}

func TestReceiptListing(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewReceiptRepository(db)
	ctx := context.Background()

	alice, bob := newUser("alice@example.com"), newUser("bob@example.com")
	for _, u := range []*models.User{alice, bob} {
		if err := users.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	var ids []int64
	for i := 0; i < 5; i++ {
		r := newReceipt(alice.ID, fmt.Sprintf("receipt-%d.jpg", i))
		if err := repo.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	special := newReceipt(alice.ID, "100%_off.pdf")
	if err := repo.Create(ctx, special); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, newReceipt(bob.ID, "bob.jpg")); err != nil {
		t.Fatal(err)
	}
	db.ExecContext(ctx, `UPDATE receipts SET status = 'failed' WHERE id = $1`, ids[1])

	list, total, err := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{})
	if err != nil || total != 6 || len(list) != 6 {
		t.Fatalf("all: %d/%d %v", len(list), total, err)
	}
	if list[0].ID != special.ID || list[5].ID != ids[0] {
		t.Errorf("not newest first: %d ... %d", list[0].ID, list[5].ID)
	}
	for _, r := range list {
		if r.UserID != alice.ID {
			t.Errorf("listing leaked receipt %d of user %d", r.ID, r.UserID)
		}
	}

	page, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Limit: 2, Offset: 2})
	if total != 6 || len(page) != 2 || page[0].ID != ids[3] || page[1].ID != ids[2] {
		t.Errorf("page 2: total %d, %+v", total, page)
	}
	if page, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Limit: 2, Offset: 10}); total != 6 || len(page) != 0 {
		t.Errorf("past the end: total %d, %d rows", total, len(page))
	}

	failed, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Status: models.ReceiptFailed})
	if total != 1 || len(failed) != 1 || failed[0].ID != ids[1] {
		t.Errorf("status filter: %+v", failed)
	}

	// LIKE wildcards in the query are matched literally.
	found, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Query: "100%_"})
	if total != 1 || len(found) != 1 || found[0].ID != special.ID {
		t.Errorf("literal search: %+v", found)
	}
	if found, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Query: "RECEIPT-3"}); total != 1 || found[0].ID != ids[3] {
		t.Errorf("case-insensitive search: %+v", found)
	}
	if _, total, _ := repo.ListForUser(ctx, alice.ID, models.ReceiptFilter{Query: "%"}); total != 1 {
		t.Errorf("bare %% should match only names containing it, got %d", total)
	}

	counts, err := repo.CountByStatus(ctx, alice.ID)
	if err != nil || counts[models.ReceiptPending] != 5 || counts[models.ReceiptFailed] != 1 || len(counts) != 2 {
		t.Errorf("CountByStatus: %v %v", counts, err)
	}
}
