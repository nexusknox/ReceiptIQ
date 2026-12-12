package handlers

import (
	"errors"
	"net/http"

	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/service"
)

// Settings renders the account settings page.
func (h *Handlers) Settings(w http.ResponseWriter, r *http.Request) {
	u := middleware.UserFrom(r.Context())
	p := h.page(w, r, "Settings", "settings")
	p.Form = map[string]string{"display_name": u.DisplayName, "timezone": u.Timezone}
	h.Renderer.Render(w, http.StatusOK, "settings", p)
}

// UpdateProfile saves the profile form.
func (h *Handlers) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	u := middleware.UserFrom(r.Context())
	in := service.ProfileInput{
		DisplayName: r.PostForm.Get("display_name"),
		Timezone:    r.PostForm.Get("timezone"),
	}

	err := h.Account.UpdateProfile(r.Context(), u.ID, in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		p := h.page(w, r, "Settings", "settings")
		p.Form = map[string]string{"display_name": in.DisplayName, "timezone": in.Timezone}
		p.Errors = ve.Fields
		h.Renderer.Render(w, http.StatusUnprocessableEntity, "settings", p)
		return
	}
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	h.flash.set(w, "profile_saved")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// ChangePassword handles the change-password form.
func (h *Handlers) ChangePassword(w http.ResponseWriter, r *http.Request) {
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	u := middleware.UserFrom(r.Context())
	sess := middleware.SessionFrom(r.Context())
	in := service.PasswordInput{
		Current: r.PostForm.Get("current_password"),
		New:     r.PostForm.Get("new_password"),
		Confirm: r.PostForm.Get("confirm_password"),
	}

	err := h.Account.ChangePassword(r.Context(), u.ID, sess.ID, in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		p := h.page(w, r, "Settings", "settings")
		p.Form = map[string]string{"display_name": u.DisplayName, "timezone": u.Timezone}
		p.Errors = ve.Fields
		h.Renderer.Render(w, http.StatusUnprocessableEntity, "settings", p)
		return
	}
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	h.flash.set(w, "password_changed")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}
