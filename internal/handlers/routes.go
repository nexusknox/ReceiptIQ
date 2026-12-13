package handlers

import (
	"io/fs"
	"net/http"

	"github.com/nexusknox/receiptiq/internal/middleware"
)

// Routes builds the application's router with all middleware applied.
func (h *Handlers) Routes(static fs.FS) http.Handler {
	mux := http.NewServeMux()
	authMW := middleware.NewAuth(h.Auth, h.Cookie, h.Logger)

	guest := authMW.RequireGuest
	signedIn := authMW.RequireAuth
	handle := func(pattern string, mw func(http.Handler) http.Handler, fn http.HandlerFunc) {
		mux.Handle(pattern, mw(fn))
	}

	mux.Handle("GET /static/", http.StripPrefix("/static/", staticFiles(static)))
	mux.HandleFunc("GET /healthz", h.Health)
	mux.HandleFunc("GET /{$}", h.Home)

	handle("GET /register", guest, h.RegisterForm)
	handle("POST /register", guest, h.Register)
	handle("GET /login", guest, h.LoginForm)
	handle("POST /login", guest, h.Login)
	handle("POST /logout", signedIn, h.Logout)

	handle("GET /dashboard", signedIn, h.Dashboard)
	handle("GET /settings", signedIn, h.Settings)
	handle("POST /settings/profile", signedIn, h.UpdateProfile)
	handle("POST /settings/password", signedIn, h.ChangePassword)

	handle("GET /receipts", signedIn, h.ListReceipts)
	handle("GET /receipts/upload", signedIn, h.UploadForm)
	handle("POST /receipts", signedIn, h.UploadReceipt)
	handle("GET /receipts/{id}", signedIn, h.ShowReceipt)
	handle("GET /receipts/{id}/file", signedIn, h.ReceiptFile)
	handle("GET /receipts/{id}/status", signedIn, h.ReceiptStatus)
	handle("POST /receipts/{id}/retry", signedIn, h.RetryReceipt)
	handle("POST /receipts/{id}/delete", signedIn, h.DeleteReceipt)

	mux.HandleFunc("/", h.NotFound)

	// Order matters: the user is loaded before CSRF so the CSRF error page
	// can show the navigation for signed-in users.
	return middleware.Chain(mux,
		middleware.RequestID,
		middleware.Logger(h.Logger),
		middleware.Recoverer(h.Logger),
		middleware.SecurityHeaders(h.Production),
		authMW.LoadUser,
		h.CSRF.Protect,
	)
}

// staticFiles serves embedded assets without directory listings.
func staticFiles(fsys fs.FS) http.Handler {
	fileServer := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || r.URL.Path[len(r.URL.Path)-1] == '/' {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fileServer.ServeHTTP(w, r)
	})
}
