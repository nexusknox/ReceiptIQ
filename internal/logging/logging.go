// Package logging builds the application's structured logger.
package logging

import (
	"io"
	"log/slog"
)

// New returns a slog.Logger. Production uses JSON output so logs can be
// shipped to journald or a log aggregator; development uses readable text.
func New(w io.Writer, level slog.Level, production bool) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if production {
		h = slog.NewJSONHandler(w, opts)
	} else {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(h).With("app", "receiptiq")
}
