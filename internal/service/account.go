package service

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/validation"
)

// AccountService implements self-service account settings.
type AccountService struct {
	users    UserStore
	sessions SessionStore
	hasher   *auth.PasswordHasher
	now      func() time.Time
	logger   *slog.Logger
}

func NewAccountService(users UserStore, sessions SessionStore, hasher *auth.PasswordHasher,
	logger *slog.Logger, opts ...Option) *AccountService {
	o := applyOptions(opts)
	return &AccountService{users: users, sessions: sessions, hasher: hasher, now: o.now, logger: logger}
}

// ProfileInput is the profile settings form.
type ProfileInput struct {
	DisplayName string
	Timezone    string
}

// UpdateProfile validates and saves the user's display name and time zone.
func (s *AccountService) UpdateProfile(ctx context.Context, userID int64, in ProfileInput) error {
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.Timezone = strings.TrimSpace(in.Timezone)

	v := validation.New()
	v.Check(validation.LengthBetween(in.DisplayName, 1, 100), "display_name", "Enter your name (up to 100 characters).")
	v.Check(validation.IsTimezone(in.Timezone), "timezone", "Choose a valid time zone, for example Africa/Nairobi.")
	if !v.Valid() {
		return &ValidationError{Fields: v.Errors}
	}
	return s.users.UpdateProfile(ctx, userID, in.DisplayName, in.Timezone)
}

// PasswordInput is the change-password form.
type PasswordInput struct {
	Current string
	New     string
	Confirm string
}

// ChangePassword verifies the current password, stores the new one and
// signs out every other session of the user, keeping currentSessionID so the
// user stays signed in on the device they used.
func (s *AccountService) ChangePassword(ctx context.Context, userID, currentSessionID int64, in PasswordInput) error {
	u, err := s.users.GetByID(ctx, userID)
	if err != nil {
		return err
	}
	if !s.hasher.Verify(u.PasswordHash, in.Current) {
		return fieldError("current_password", "Current password is incorrect.")
	}

	v := validation.New()
	if p := validation.PasswordProblem(in.New); p != "" {
		v.Add("new_password", p)
	}
	v.Check(in.New != in.Current, "new_password", "New password must be different from the current one.")
	v.Check(in.New == in.Confirm, "confirm_password", "Passwords do not match.")
	if !v.Valid() {
		return &ValidationError{Fields: v.Errors}
	}

	hash, err := s.hasher.Hash(in.New)
	if err != nil {
		return err
	}
	if err := s.users.UpdatePassword(ctx, userID, hash, s.now()); err != nil {
		return err
	}
	n, err := s.sessions.DeleteOthers(ctx, userID, currentSessionID)
	if err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "password changed", "user_id", userID, "sessions_revoked", n)
	return nil
}
