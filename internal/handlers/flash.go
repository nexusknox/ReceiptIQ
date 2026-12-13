package handlers

import (
	"net/http"
	"time"
)

// Flash messages are carried across a redirect in a short-lived cookie. The
// cookie holds only a key from this table, never free text, so it cannot be
// used to inject content into the page.
var flashMessages = map[string]string{
	"profile_saved":    "Your profile has been updated.",
	"password_changed": "Your password has been changed. Other sessions were signed out.",
	"welcome":          "Welcome to ReceiptIQ! Your account is ready.",
	"logged_out":       "You have been logged out.",

	"receipt_uploaded":          "Your receipt was uploaded. Its text is being extracted.",
	"receipt_deleted":           "The receipt was deleted.",
	"receipt_retry":             "The receipt was queued for text extraction again.",
	"receipt_retry_unavailable": "Only receipts whose processing failed can be retried.",
}

const flashCookieName = "receiptiq_flash"

type flashCookie struct {
	secure bool
}

func (f flashCookie) set(w http.ResponseWriter, key string) {
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookieName,
		Value:    key,
		Path:     "/",
		MaxAge:   60,
		HttpOnly: true,
		Secure:   f.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// pop returns and clears the pending flash message, if any.
func (f flashCookie) pop(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(flashCookieName)
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookieName,
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   f.secure,
		SameSite: http.SameSiteLaxMode,
	})
	return flashMessages[c.Value]
}
