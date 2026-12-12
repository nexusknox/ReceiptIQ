// Package service holds business logic. Services depend on small storage
// interfaces so they can be unit tested without a database.
package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/validation"
)

// Errors shared by services. Handlers translate these into responses.
var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrSessionInvalid     = errors.New("session invalid")
	ErrSessionExpired     = errors.New("session expired")
)

// ValidationError carries per-field messages for invalid input.
type ValidationError struct {
	Fields validation.Errors
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for f, m := range e.Fields {
		parts = append(parts, f+": "+m)
	}
	sort.Strings(parts)
	return "validation failed: " + strings.Join(parts, "; ")
}

func fieldError(field, msg string) error {
	return &ValidationError{Fields: validation.Errors{field: msg}}
}

// UserStore is the user persistence the services need.
type UserStore interface {
	Create(ctx context.Context, u *models.User) error
	GetByID(ctx context.Context, id int64) (*models.User, error)
	GetByEmail(ctx context.Context, email string) (*models.User, error)
	UpdateLastLogin(ctx context.Context, id int64, at time.Time) error
	UpdateProfile(ctx context.Context, id int64, name, timezone string) error
	UpdatePassword(ctx context.Context, id int64, hash string, at time.Time) error
}

// SessionStore is the session persistence the services need.
type SessionStore interface {
	Create(ctx context.Context, s *models.Session) error
	GetByTokenHash(ctx context.Context, hash []byte) (*models.Session, error)
	DeleteByTokenHash(ctx context.Context, hash []byte) error
	DeleteOthers(ctx context.Context, userID, keepID int64) (int64, error)
	DeleteExpired(ctx context.Context, now time.Time) (int64, error)
}

// Option customizes a service.
type Option func(*options)

type options struct {
	now func() time.Time
}

// WithClock overrides the time source (used by tests for expiry).
func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

func applyOptions(opts []Option) options {
	o := options{now: time.Now}
	for _, fn := range opts {
		fn(&o)
	}
	return o
}

// truncate shortens s to at most n bytes without splitting a UTF-8 sequence,
// and drops invalid UTF-8 (which PostgreSQL TEXT would reject).
func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
