package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/service"
)

// Authenticator resolves a session token to a user.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (*models.User, *models.Session, error)
}

// Auth loads the current user from the session cookie, if present.
type Auth struct {
	auth   Authenticator
	cookie SessionCookie
	logger *slog.Logger
}

// NewAuth builds the auth middleware.
func NewAuth(a Authenticator, cookie SessionCookie, logger *slog.Logger) *Auth {
	return &Auth{auth: a, cookie: cookie, logger: logger}
}

// LoadUser attaches the authenticated user to the request context. Invalid,
// expired or revoked sessions clear the cookie and continue anonymously.
func (m *Auth) LoadUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := m.cookie.Read(r)
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		user, sess, err := m.auth.Authenticate(r.Context(), token)
		switch {
		case err == nil:
			r = r.WithContext(WithSession(WithUser(r.Context(), user), sess))
		case errors.Is(err, service.ErrSessionExpired):
			m.cookie.Clear(w)
			r = r.WithContext(withSessionExpired(r.Context()))
		case errors.Is(err, service.ErrSessionInvalid):
			m.cookie.Clear(w)
		default:
			// Database trouble: fail closed (anonymous) but keep the cookie so
			// the user is not logged out by a transient error.
			m.logger.ErrorContext(r.Context(), "authenticate session", "err", err)
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAuth redirects anonymous users to the login page, remembering where
// they were going.
func (m *Auth) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFrom(r.Context()) == nil {
			q := url.Values{}
			if r.Method == http.MethodGet {
				q.Set("next", r.URL.RequestURI())
			}
			if SessionExpired(r.Context()) {
				q.Set("expired", "1")
			}
			target := "/login"
			if len(q) > 0 {
				target += "?" + q.Encode()
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// RequireGuest redirects signed-in users away from pages such as login and
// registration.
func (m *Auth) RequireGuest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := UserFrom(r.Context()); u != nil {
			http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}
