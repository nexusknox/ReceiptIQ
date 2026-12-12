package middleware

import (
	"context"
	"log/slog"
	"mime"
	"net/http"

	"github.com/nexusknox/receiptiq/internal/auth"
)

// CSRF names.
const (
	CSRFCookieName = "receiptiq_csrf"
	CSRFFormField  = "csrf_token"
	CSRFHeader     = "X-CSRF-Token"
)

// maxCSRFFormBytes bounds how much of a URL-encoded body is read to find the
// token. Handlers apply the same limit when they parse the form.
const maxCSRFFormBytes = 1 << 20

// CSRF protects state-changing requests with signed double-submit tokens.
type CSRF struct {
	signer *auth.CSRF
	secure bool
	logger *slog.Logger
	reject http.HandlerFunc
	// maxMultipartBytes bounds multipart bodies read while looking for the
	// token (used for file uploads from Phase 2).
	maxMultipartBytes int64
}

// NewCSRF builds the middleware. reject renders the response for requests
// that fail the check.
func NewCSRF(signer *auth.CSRF, secure bool, maxMultipartBytes int64, logger *slog.Logger, reject http.HandlerFunc) *CSRF {
	return &CSRF{signer: signer, secure: secure, logger: logger, reject: reject, maxMultipartBytes: maxMultipartBytes}
}

type csrfKey struct{}

// CSRFTokenFrom returns the token to embed in forms for this request.
func CSRFTokenFrom(ctx context.Context) string {
	tok, _ := ctx.Value(csrfKey{}).(string)
	return tok
}

// Protect ensures every visitor has a CSRF cookie, exposes the matching token
// to handlers, and rejects POST, PUT, PATCH and DELETE requests whose token
// does not match the cookie.
func (m *CSRF) Protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookieVal := ""
		if c, err := r.Cookie(CSRFCookieName); err == nil && m.signer.ValidCookieValue(c.Value) {
			cookieVal = c.Value
		}
		hadCookie := cookieVal != ""
		if !hadCookie {
			v, err := m.signer.NewCookieValue()
			if err != nil {
				m.logger.ErrorContext(r.Context(), "generate csrf cookie", "err", err)
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
			cookieVal = v
			m.setCookie(w, v)
		}
		r = r.WithContext(context.WithValue(r.Context(), csrfKey{}, m.signer.Token(cookieVal)))

		if isSafeMethod(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		if !hadCookie || !m.signer.Verify(cookieVal, m.submittedToken(w, r)) {
			m.logger.WarnContext(r.Context(), "csrf check failed", "path", r.URL.Path, "had_cookie", hadCookie)
			m.reject(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Rotate issues a new CSRF cookie. Call it when the user's authentication
// state changes (login, logout) so tokens from before are no longer valid.
func (m *CSRF) Rotate(w http.ResponseWriter) error {
	v, err := m.signer.NewCookieValue()
	if err != nil {
		return err
	}
	m.setCookie(w, v)
	return nil
}

func (m *CSRF) setCookie(w http.ResponseWriter, v string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    v,
		Path:     "/",
		HttpOnly: true,
		Secure:   m.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// submittedToken reads the token from the X-CSRF-Token header (for
// JavaScript requests) or from the csrf_token form field.
func (m *CSRF) submittedToken(w http.ResponseWriter, r *http.Request) string {
	if tok := r.Header.Get(CSRFHeader); tok != "" {
		return tok
	}
	limit := int64(maxCSRFFormBytes)
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		limit = m.maxMultipartBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return r.PostFormValue(CSRFFormField)
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}
