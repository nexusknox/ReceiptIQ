package handlers

import (
	"context"
	"net/http"
	"time"
)

// Home renders the landing page.
func (h *Handlers) Home(w http.ResponseWriter, r *http.Request) {
	h.Renderer.Render(w, http.StatusOK, "home", h.page(w, r, "", ""))
}

// Dashboard renders the signed-in user's dashboard with their most recent
// receipts and how many receipts are in each processing status.
func (h *Handlers) Dashboard(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	recent, err := h.Receipts.Recent(r.Context(), userID, dashboardRecent)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	counts, err := h.Receipts.StatusCounts(r.Context(), userID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, "Dashboard", "dashboard")
	p.Data = map[string]any{"Recent": recent, "Counts": counts}
	h.Renderer.Render(w, http.StatusOK, "dashboard", p)
}

// Health reports whether the app and database are reachable.
func (h *Handlers) Health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := h.DB.PingContext(ctx); err != nil {
		h.Logger.ErrorContext(r.Context(), "health check failed", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"unavailable"}`))
		return
	}
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
