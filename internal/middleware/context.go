package middleware

import (
	"context"

	"github.com/nexusknox/receiptiq/internal/models"
)

type ctxKey int

const (
	userKey ctxKey = iota
	sessionKey
	requestIDKey
	sessionExpiredKey
)

// WithUser returns a context carrying the authenticated user.
func WithUser(ctx context.Context, u *models.User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// UserFrom returns the authenticated user, or nil for anonymous requests.
func UserFrom(ctx context.Context) *models.User {
	u, _ := ctx.Value(userKey).(*models.User)
	return u
}

// WithSession returns a context carrying the current session.
func WithSession(ctx context.Context, s *models.Session) context.Context {
	return context.WithValue(ctx, sessionKey, s)
}

// SessionFrom returns the current session, or nil for anonymous requests.
func SessionFrom(ctx context.Context) *models.Session {
	s, _ := ctx.Value(sessionKey).(*models.Session)
	return s
}

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// RequestIDFrom returns the request ID, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

func withSessionExpired(ctx context.Context) context.Context {
	return context.WithValue(ctx, sessionExpiredKey, true)
}

// SessionExpired reports whether the request carried an expired session.
func SessionExpired(ctx context.Context) bool {
	v, _ := ctx.Value(sessionExpiredKey).(bool)
	return v
}
