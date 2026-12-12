package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/repository"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

func newUser(email string) *models.User {
	return &models.User{Email: email, DisplayName: "Test User", PasswordHash: "$2a$04$x", Timezone: "UTC"}
}

func TestUserRepository(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewUserRepository(db)
	ctx := context.Background()

	u := newUser("amina@example.com")
	if err := repo.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.CreatedAt.IsZero() || u.PasswordChangedAt.IsZero() {
		t.Fatalf("ID/timestamps not populated: %+v", u)
	}
	if err := repo.Create(ctx, newUser("amina@example.com")); !errors.Is(err, models.ErrDuplicateEmail) {
		t.Errorf("duplicate email: got %v", err)
	}
	// The schema rejects non-normalized emails, so case variants cannot
	// sneak past the unique index.
	if err := repo.Create(ctx, newUser("AMINA@example.com")); err == nil {
		t.Error("upper-case email should violate users_email_check")
	}
	empty := newUser("b@example.com")
	empty.DisplayName = ""
	if err := repo.Create(ctx, empty); err == nil {
		t.Error("empty display name should violate users_name_check")
	}

	got, err := repo.GetByEmail(ctx, "amina@example.com")
	if err != nil || got.ID != u.ID || got.LastLoginAt != nil || got.Timezone != "UTC" {
		t.Fatalf("GetByEmail: %+v %v", got, err)
	}
	if _, err := repo.GetByID(ctx, 999999); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("missing user: %v", err)
	}

	before := got.UpdatedAt
	time.Sleep(10 * time.Millisecond)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := repo.UpdateLastLogin(ctx, u.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateProfile(ctx, u.ID, "Amina W.", "Africa/Nairobi"); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdatePassword(ctx, u.ID, "$2a$04$y", now); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, u.ID)
	if got.LastLoginAt == nil || !got.LastLoginAt.Equal(now) || got.DisplayName != "Amina W." || got.Timezone != "Africa/Nairobi" ||
		got.PasswordHash != "$2a$04$y" || !got.PasswordChangedAt.Equal(now) {
		t.Errorf("updates not persisted: %+v", got)
	}
	if !got.UpdatedAt.After(before) {
		t.Error("updated_at trigger did not fire")
	}
	if err := repo.UpdateProfile(ctx, 999999, "x", "UTC"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("update missing user: %v", err)
	}
}

func TestSessionRepository(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewSessionRepository(db)
	ctx := context.Background()

	u := newUser("s@example.com")
	if err := users.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	newSession := func(expires time.Time) (*models.Session, string) {
		tok, hash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		s := &models.Session{TokenHash: hash, UserID: u.ID, UserAgent: "test", ExpiresAt: expires}
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		return s, tok
	}

	live, liveTok := newSession(now.Add(time.Hour))
	other, _ := newSession(now.Add(time.Hour))
	expired, _ := newSession(now.Add(time.Second))

	hash, _ := auth.ParseToken(liveTok)
	got, err := repo.GetByTokenHash(ctx, hash)
	if err != nil || got.ID != live.ID || got.UserID != u.ID {
		t.Fatalf("GetByTokenHash: %+v %v", got, err)
	}

	n, err := repo.DeleteExpired(ctx, now.Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("DeleteExpired removed %d (%v), want 1", n, err)
	}
	if _, err := repo.GetByTokenHash(ctx, expired.TokenHash); !errors.Is(err, models.ErrNotFound) {
		t.Error("expired session should be gone")
	}

	n, err = repo.DeleteOthers(ctx, u.ID, live.ID)
	if err != nil || n != 1 {
		t.Fatalf("DeleteOthers removed %d (%v), want 1", n, err)
	}
	if _, err := repo.GetByTokenHash(ctx, other.TokenHash); !errors.Is(err, models.ErrNotFound) {
		t.Error("other session should be gone")
	}

	if err := repo.DeleteByTokenHash(ctx, live.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetByTokenHash(ctx, live.TokenHash); !errors.Is(err, models.ErrNotFound) {
		t.Error("session should be deleted")
	}

	// Deleting a user cascades to their sessions.
	newSession(now.Add(time.Hour))
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	db.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&count)
	if count != 0 {
		t.Errorf("sessions not cascaded: %d left", count)
	}
}
