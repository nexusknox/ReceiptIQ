package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/nexusknox/receiptiq/internal/models"
)

// ReceiptRepository persists receipt metadata. Every query that reads or
// changes an existing receipt is scoped by user_id, so one user can never
// see or modify another user's receipts.
type ReceiptRepository struct {
	db DBTX
}

func NewReceiptRepository(db DBTX) *ReceiptRepository {
	return &ReceiptRepository{db: db}
}

const receiptColumns = `id, user_id, original_filename, storage_key, file_type, content_type,
	size_bytes, checksum_sha256, status, status_message, processing_attempts, processing_started_at,
	next_attempt_at, processing_error, created_at, updated_at`

// maxListLimit caps a single page of receipts.
const maxListLimit = 100

func scanReceipt(row scanner) (*models.Receipt, error) {
	var r models.Receipt
	var started, next sql.NullTime
	err := row.Scan(&r.ID, &r.UserID, &r.OriginalFilename, &r.StorageKey, &r.FileType, &r.ContentType,
		&r.SizeBytes, &r.ChecksumSHA256, &r.Status, &r.StatusMessage, &r.ProcessingAttempts, &started,
		&next, &r.ProcessingError, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if started.Valid {
		r.ProcessingStartedAt = &started.Time
	}
	if next.Valid {
		r.NextAttemptAt = &next.Time
	}
	return &r, nil
}

func oneReceipt(row *sql.Row) (*models.Receipt, error) {
	r, err := scanReceipt(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select receipt: %w", err)
	}
	return r, nil
}

// Create inserts rc and fills in its ID, status and timestamps.
func (r *ReceiptRepository) Create(ctx context.Context, rc *models.Receipt) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO receipts (user_id, original_filename, storage_key, file_type, content_type,
			size_bytes, checksum_sha256)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, status, status_message, created_at, updated_at`,
		rc.UserID, rc.OriginalFilename, rc.StorageKey, rc.FileType, rc.ContentType,
		rc.SizeBytes, rc.ChecksumSHA256,
	).Scan(&rc.ID, &rc.Status, &rc.StatusMessage, &rc.CreatedAt, &rc.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert receipt: %w", err)
	}
	return nil
}

// GetForUser returns the user's receipt, or models.ErrNotFound if it does
// not exist or belongs to someone else.
func (r *ReceiptRepository) GetForUser(ctx context.Context, userID, id int64) (*models.Receipt, error) {
	return oneReceipt(r.db.QueryRowContext(ctx,
		`SELECT `+receiptColumns+` FROM receipts WHERE id = $1 AND user_id = $2`, id, userID))
}

// ListForUser returns one page of the user's receipts, newest first, and
// the total number of receipts matching the filter.
func (r *ReceiptRepository) ListForUser(ctx context.Context, userID int64, f models.ReceiptFilter) ([]models.Receipt, int, error) {
	limit := f.Limit
	if limit <= 0 || limit > maxListLimit {
		limit = maxListLimit
	}
	offset := max(f.Offset, 0)
	pattern := ""
	if q := strings.TrimSpace(f.Query); q != "" {
		pattern = "%" + escapeLike(q) + "%"
	}
	const where = `WHERE user_id = $1
		  AND ($2::text = '' OR status = $2)
		  AND ($3::text = '' OR original_filename ILIKE $3)`

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM receipts `+where,
		userID, string(f.Status), pattern).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count receipts: %w", err)
	}
	if total == 0 || offset >= total {
		return nil, total, nil
	}

	rows, err := r.db.QueryContext(ctx, `SELECT `+receiptColumns+` FROM receipts `+where+`
		ORDER BY created_at DESC, id DESC
		LIMIT $4 OFFSET $5`, userID, string(f.Status), pattern, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list receipts: %w", err)
	}
	defer rows.Close()
	var out []models.Receipt
	for rows.Next() {
		rc, err := scanReceipt(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan receipt: %w", err)
		}
		out = append(out, *rc)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list receipts: %w", err)
	}
	return out, total, nil
}

// CountByStatus returns how many receipts the user has in each status.
// Statuses without receipts are absent from the map.
func (r *ReceiptRepository) CountByStatus(ctx context.Context, userID int64) (map[models.ReceiptStatus]int, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT status, count(*) FROM receipts WHERE user_id = $1 GROUP BY status`, userID)
	if err != nil {
		return nil, fmt.Errorf("count receipts by status: %w", err)
	}
	defer rows.Close()
	out := map[models.ReceiptStatus]int{}
	for rows.Next() {
		var s models.ReceiptStatus
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, fmt.Errorf("scan receipt count: %w", err)
		}
		out[s] = n
	}
	return out, rows.Err()
}

// DeleteForUser removes the user's receipt and returns it, so the caller
// can remove the stored file.
func (r *ReceiptRepository) DeleteForUser(ctx context.Context, userID, id int64) (*models.Receipt, error) {
	return oneReceipt(r.db.QueryRowContext(ctx,
		`DELETE FROM receipts WHERE id = $1 AND user_id = $2 RETURNING `+receiptColumns, id, userID))
}

// RetryForUser puts the user's failed receipt back in the processing queue
// with a fresh attempt count. It returns models.ErrNotFound for a missing
// or foreign receipt and models.ErrInvalidState when the receipt has not
// failed. Retrying a receipt that is already pending is a no-op.
func (r *ReceiptRepository) RetryForUser(ctx context.Context, userID, id int64) error {
	var status models.ReceiptStatus
	err := r.db.QueryRowContext(ctx, `
		WITH target AS (
			SELECT id, status FROM receipts WHERE id = $1 AND user_id = $2
		), retried AS (
			UPDATE receipts rc
			SET status = 'pending', status_message = '', processing_attempts = 0,
			    processing_started_at = NULL, next_attempt_at = NULL, processing_error = ''
			FROM target
			WHERE rc.id = target.id AND target.status = 'failed'
			RETURNING rc.id
		)
		SELECT CASE WHEN EXISTS (SELECT 1 FROM retried) THEN 'pending' ELSE target.status END
		FROM target`, id, userID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("retry receipt: %w", err)
	}
	if status != models.ReceiptPending {
		return models.ErrInvalidState
	}
	return nil
}

// escapeLike escapes the LIKE wildcards in s (the default escape is '\').
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
