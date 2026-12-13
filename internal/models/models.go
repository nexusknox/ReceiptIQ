// Package models defines the domain types shared across the application.
package models

import (
	"errors"
	"time"
)

// DefaultTimezone is used for new accounts until the user picks their own.
const DefaultTimezone = "UTC"

// User is a registered account.
type User struct {
	ID                int64
	Email             string
	DisplayName       string
	PasswordHash      string
	Timezone          string
	LastLoginAt       *time.Time
	PasswordChangedAt time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// Session is a server-side login session. The raw token lives only in the
// user's cookie; the database stores its SHA-256 hash.
type Session struct {
	ID        int64
	TokenHash []byte
	UserID    int64
	IPAddress string
	UserAgent string
	ExpiresAt time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Common errors returned by repositories and services.
var (
	ErrNotFound       = errors.New("not found")
	ErrDuplicateEmail = errors.New("email already registered")
	// ErrInvalidState is returned when an action does not apply to a
	// record in its current state, such as retrying a receipt that has
	// not failed.
	ErrInvalidState = errors.New("action not allowed in the current state")
)
