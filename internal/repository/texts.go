package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nexusknox/receiptiq/internal/models"
)

// ReceiptTextRepository reads extracted receipt text. Text is written by
// ProcessingRepository.Complete as part of the processing state machine.
type ReceiptTextRepository struct {
	db DBTX
}

func NewReceiptTextRepository(db DBTX) *ReceiptTextRepository {
	return &ReceiptTextRepository{db: db}
}

// GetForUser returns the extracted text of the user's receipt, or
// models.ErrNotFound when there is none or the receipt belongs to someone
// else.
func (r *ReceiptTextRepository) GetForUser(ctx context.Context, userID, receiptID int64) (*models.ReceiptText, error) {
	var t models.ReceiptText
	var pages []byte
	var confidence sql.NullFloat64
	err := r.db.QueryRowContext(ctx, `
		SELECT receipt_id, user_id, method, content, char_count, page_count, pages,
		       confidence::float8, ocr_language, notice, duration_ms, created_at
		FROM receipt_texts WHERE receipt_id = $1 AND user_id = $2`, receiptID, userID,
	).Scan(&t.ReceiptID, &t.UserID, &t.Method, &t.Content, &t.CharCount, &t.PageCount, &pages,
		&confidence, &t.OCRLanguage, &t.Notice, &t.DurationMS, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select receipt text: %w", err)
	}
	if confidence.Valid {
		t.Confidence = &confidence.Float64
	}
	if err := json.Unmarshal(pages, &t.Pages); err != nil {
		return nil, fmt.Errorf("decode receipt text pages: %w", err)
	}
	return &t, nil
}
