// Package handlers contains thin HTTP handlers: they parse requests, call
// services and render responses. Business rules live in package service.
package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/render"
	"github.com/nexusknox/receiptiq/internal/service"
)

// maxFormBytes caps the size of URL-encoded form bodies.
const maxFormBytes = 1 << 20

// AuthService is the authentication behaviour the handlers need.
type AuthService interface {
	Register(ctx context.Context, in service.RegisterInput) (*models.User, error)
	Login(ctx context.Context, email, password string, client service.ClientInfo) (*service.LoginResult, error)
	Logout(ctx context.Context, token string) error
	Authenticate(ctx context.Context, token string) (*models.User, *models.Session, error)
}

// AccountService is the account-settings behaviour the handlers need.
type AccountService interface {
	UpdateProfile(ctx context.Context, userID int64, in service.ProfileInput) error
	ChangePassword(ctx context.Context, userID, currentSessionID int64, in service.PasswordInput) error
}

// Pinger reports database health.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Deps are the dependencies of the HTTP layer.
type Deps struct {
	Auth       AuthService
	Account    AccountService
	Receipts   ReceiptService
	Renderer   *render.Renderer
	Cookie     middleware.SessionCookie
	CSRF       *middleware.CSRF
	Logger     *slog.Logger
	DB         Pinger
	Production bool
	// MaxUploadBytes is the per-file upload limit.
	MaxUploadBytes int64
}

// Handlers implements the application's HTTP endpoints.
type Handlers struct {
	Deps
	flash flashCookie
}

func New(d Deps) *Handlers {
	return &Handlers{Deps: d, flash: flashCookie{secure: d.Production}}
}

// page builds PageData with the current user, CSRF token and any pending
// flash message.
func (h *Handlers) page(w http.ResponseWriter, r *http.Request, title, nav string) *render.PageData {
	return &render.PageData{
		Title:       title,
		Nav:         nav,
		CurrentUser: middleware.UserFrom(r.Context()),
		CSRFToken:   middleware.CSRFTokenFrom(r.Context()),
		Flash:       h.flash.pop(w, r),
	}
}

func (h *Handlers) errorPage(w http.ResponseWriter, r *http.Request, status int, heading, message string) {
	p := &render.PageData{
		Title:       heading,
		CurrentUser: middleware.UserFrom(r.Context()),
		CSRFToken:   middleware.CSRFTokenFrom(r.Context()),
	}
	p.Data = map[string]any{"Status": status, "Heading": heading, "Message": message}
	h.Renderer.Render(w, status, "error", p)
}

// NotFound renders the 404 page.
func (h *Handlers) NotFound(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusNotFound, "Page not found", "The page you are looking for does not exist.")
}

// CSRFFailed renders the response for requests that fail CSRF validation.
func (h *Handlers) CSRFFailed(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusForbidden, "Form expired",
		"Your form session expired or the request could not be verified. Go back, refresh the page and try again.")
}

func (h *Handlers) badRequest(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusBadRequest, "Bad request", "The request could not be understood.")
}

func (h *Handlers) serverError(w http.ResponseWriter, r *http.Request, err error) {
	h.Logger.ErrorContext(r.Context(), "internal error",
		"err", err, "path", r.URL.Path, "request_id", middleware.RequestIDFrom(r.Context()))
	h.errorPage(w, r, http.StatusInternalServerError, "Something went wrong",
		"An unexpected error occurred. Please try again shortly.")
}

// parseForm limits the body size and parses a URL-encoded form.
func parseForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	return r.ParseForm()
}

// safeRedirectPath returns p if it is a local path, otherwise "". This
// prevents open redirects via the ?next= parameter.
func safeRedirectPath(p string) string {
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return ""
	}
	if strings.ContainsAny(p, "\r\n\t") {
		return ""
	}
	return p
}

func clientInfo(r *http.Request) service.ClientInfo {
	return service.ClientInfo{IPAddress: middleware.ClientIP(r), UserAgent: r.UserAgent()}
}

// rotateCSRF issues a fresh CSRF cookie after the authentication state
// changes. Failure is logged, not fatal: the old cookie stays valid.
func (h *Handlers) rotateCSRF(w http.ResponseWriter, r *http.Request) {
	if err := h.CSRF.Rotate(w); err != nil {
		h.Logger.WarnContext(r.Context(), "could not rotate csrf cookie", "err", err)
	}
}
