package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nexusknox/receiptiq/internal/models"
)

// ProcessingRepository is the receipt processing queue used by the
// background workers. The queue is the receipts table itself: workers claim
// pending rows with FOR UPDATE SKIP LOCKED, so several workers (or server
// processes) never pick the same receipt.
//
// Every state change after a claim is conditional on the receipt still
// being in 'processing' with the claimed attempt number. If the user
// deleted or retried the receipt meanwhile, the stale worker's update
// matches nothing and models.ErrNotFound is returned.
type ProcessingRepository struct {
	db *sql.DB
}

func NewProcessingRepository(db *sql.DB) *ProcessingRepository {
	return &ProcessingRepository{db: db}
}

// maxProcessingError keeps the internal error inside the column limit.
const maxProcessingError = 2000

// ClaimNext marks the oldest pending receipt that is not backing off as
// processing, increments its attempt count and returns it. It returns
// models.ErrNotFound when nothing is ready.
func (r *ProcessingRepository) ClaimNext(ctx context.Context, now time.Time) (*models.Receipt, error) {
	return oneReceipt(r.db.QueryRowContext(ctx, `
		UPDATE receipts
		SET status = 'processing', processing_attempts = processing_attempts + 1,
		    processing_started_at = $1, next_attempt_at = NULL
		WHERE id = (
			SELECT id FROM receipts
			WHERE status = 'pending' AND (next_attempt_at IS NULL OR next_attempt_at <= $1)
			ORDER BY created_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING `+receiptColumns, now))
}

// Complete stores the extracted text of a claimed receipt and marks it
// text_extracted, in one transaction. An earlier text is replaced.
func (r *ProcessingRepository) Complete(ctx context.Context, rc *models.Receipt, text *models.ReceiptText) error {
	pages, err := json.Marshal(text.Pages)
	if err != nil {
		return fmt.Errorf("encode pages: %w", err)
	}
	if text.Pages == nil {
		pages = []byte("[]")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var userID int64
	err = tx.QueryRowContext(ctx, `
		SELECT user_id FROM receipts
		WHERE id = $1 AND status = 'processing' AND processing_attempts = $2
		FOR UPDATE`, rc.ID, rc.ProcessingAttempts).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock receipt: %w", err)
	}

	var confidence any
	if text.Confidence != nil {
		confidence = *text.Confidence
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO receipt_texts (receipt_id, user_id, method, content, char_count, page_count, pages,
			confidence, ocr_language, notice, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, round($8::numeric, 2), $9, $10, $11)
		ON CONFLICT (receipt_id) DO UPDATE SET
			method = EXCLUDED.method, content = EXCLUDED.content, char_count = EXCLUDED.char_count,
			page_count = EXCLUDED.page_count, pages = EXCLUDED.pages, confidence = EXCLUDED.confidence,
			ocr_language = EXCLUDED.ocr_language, notice = EXCLUDED.notice,
			duration_ms = EXCLUDED.duration_ms, created_at = now()`,
		rc.ID, userID, text.Method, text.Content, text.CharCount, text.PageCount, string(pages),
		confidence, text.OCRLanguage, text.Notice, text.DurationMS)
	if err != nil {
		return fmt.Errorf("save receipt text: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE receipts
		SET status = 'text_extracted', status_message = '', processing_started_at = NULL,
		    next_attempt_at = NULL, processing_error = ''
		WHERE id = $1`, rc.ID); err != nil {
		return fmt.Errorf("mark receipt extracted: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Fail marks a claimed receipt as failed. message is shown to the owner;
// internalErr is kept for troubleshooting only.
func (r *ProcessingRepository) Fail(ctx context.Context, rc *models.Receipt, message, internalErr string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE receipts
		SET status = 'failed', status_message = $3, processing_error = $4,
		    processing_started_at = NULL, next_attempt_at = NULL
		WHERE id = $1 AND status = 'processing' AND processing_attempts = $2`,
		rc.ID, rc.ProcessingAttempts, message, clip(internalErr, maxProcessingError))
	if err != nil {
		return fmt.Errorf("fail receipt: %w", err)
	}
	return expectOne(res)
}

// Requeue returns a claimed receipt to the queue after a temporary error.
// It is not claimed again before notBefore, and its attempt count is kept
// so repeated failures eventually fail it.
func (r *ProcessingRepository) Requeue(ctx context.Context, rc *models.Receipt, message, internalErr string, notBefore time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE receipts
		SET status = 'pending', status_message = $3, processing_error = $4,
		    processing_started_at = NULL, next_attempt_at = $5
		WHERE id = $1 AND status = 'processing' AND processing_attempts = $2`,
		rc.ID, rc.ProcessingAttempts, message, clip(internalErr, maxProcessingError), notBefore)
	if err != nil {
		return fmt.Errorf("requeue receipt: %w", err)
	}
	return expectOne(res)
}

// RecoverStale handles receipts left in 'processing' since before
// startedBefore, which happens when the server stops mid-run. Receipts
// with attempts left go back to the queue; the rest fail with
// failMessage. It returns the number of receipts changed.
func (r *ProcessingRepository) RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE receipts
		SET status = CASE WHEN processing_attempts >= $2 THEN 'failed' ELSE 'pending' END,
		    status_message = CASE WHEN processing_attempts >= $2 THEN $3 ELSE '' END,
		    processing_error = 'processing was interrupted (server stopped or crashed)',
		    processing_started_at = NULL, next_attempt_at = NULL
		WHERE status = 'processing' AND (processing_started_at IS NULL OR processing_started_at < $1)`,
		startedBefore, maxAttempts, failMessage)
	if err != nil {
		return 0, fmt.Errorf("recover stale receipts: %w", err)
	}
	return res.RowsAffected()
}

// clip shortens s to at most n bytes on a UTF-8 boundary and drops invalid
// UTF-8, which PostgreSQL TEXT rejects.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
