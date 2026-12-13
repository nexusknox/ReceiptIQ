package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/nexusknox/receiptiq/internal/filetype"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/storage"
)

// ReceiptStore is the receipt persistence the services need. Every method is
// scoped to one user.
type ReceiptStore interface {
	Create(ctx context.Context, r *models.Receipt) error
	GetForUser(ctx context.Context, userID, id int64) (*models.Receipt, error)
	ListForUser(ctx context.Context, userID int64, f models.ReceiptFilter) ([]models.Receipt, int, error)
	CountByStatus(ctx context.Context, userID int64) (map[models.ReceiptStatus]int, error)
	DeleteForUser(ctx context.Context, userID, id int64) (*models.Receipt, error)
	RetryForUser(ctx context.Context, userID, id int64) error
}

// ReceiptTextStore reads extracted receipt text, scoped to one user.
type ReceiptTextStore interface {
	GetForUser(ctx context.Context, userID, receiptID int64) (*models.ReceiptText, error)
}

// ReceiptPageSize is the number of receipts per page in listings.
const ReceiptPageSize = 20

// maxQueryRunes bounds the listing search term.
const maxQueryRunes = 100

// ReceiptService manages uploaded receipts: validation, storage on disk,
// metadata in the database, and access to extracted text.
type ReceiptService struct {
	receipts       ReceiptStore
	texts          ReceiptTextStore
	files          storage.Store
	maxUploadBytes int64
	logger         *slog.Logger
	// notify wakes the processing workers when work is queued.
	notify func()
}

func NewReceiptService(receipts ReceiptStore, texts ReceiptTextStore, files storage.Store, maxUploadBytes int64,
	logger *slog.Logger) *ReceiptService {
	return &ReceiptService{receipts: receipts, texts: texts, files: files, maxUploadBytes: maxUploadBytes,
		logger: logger, notify: func() {}}
}

// SetQueueNotifier sets the function called after a receipt is queued for
// processing (an upload or a retry), so workers start at once instead of
// at their next poll. It must be called before the service is used.
func (s *ReceiptService) SetQueueNotifier(fn func()) {
	if fn != nil {
		s.notify = fn
	}
}

// MaxUploadBytes is the configured per-file limit.
func (s *ReceiptService) MaxUploadBytes() int64 { return s.maxUploadBytes }

// UploadContent is an uploaded file body. multipart.File satisfies it.
type UploadContent interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

// UploadInput is the upload form.
type UploadInput struct {
	Filename string
	Size     int64
	// Content is nil when no file was chosen.
	Content UploadContent
}

// Upload validates the file, stores it on disk and records its metadata.
// The receipt starts in the pending processing state.
func (s *ReceiptService) Upload(ctx context.Context, userID int64, in UploadInput) (*models.Receipt, error) {
	var ft filetype.Type
	switch {
	case in.Content == nil:
		return nil, fieldError("file", "Choose a receipt file to upload.")
	case in.Size > s.maxUploadBytes:
		return nil, fieldError("file", TooLargeMessage(s.maxUploadBytes))
	default:
		var err error
		ft, err = filetype.Detect(in.Filename, in.Content, in.Size)
		if msg := fileProblem(err); msg != "" {
			return nil, fieldError("file", msg)
		} else if err != nil {
			return nil, err
		}
	}

	if _, err := in.Content.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind upload: %w", err)
	}
	// The limit guards against content longer than the declared size.
	obj, err := s.files.Save(ctx, userID, io.LimitReader(in.Content, s.maxUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("store upload: %w", err)
	}
	if obj.Size != in.Size || obj.Size > s.maxUploadBytes {
		s.removeFile(ctx, obj.Key)
		return nil, fieldError("file", "The upload was incomplete. Please try again.")
	}

	r := &models.Receipt{
		UserID:           userID,
		OriginalFilename: filetype.CleanFilename(in.Filename),
		StorageKey:       obj.Key,
		FileType:         ft.Name,
		ContentType:      ft.ContentType,
		SizeBytes:        obj.Size,
		ChecksumSHA256:   obj.SHA256,
	}
	if err := s.receipts.Create(ctx, r); err != nil {
		// Never leave an orphaned file behind.
		s.removeFile(ctx, obj.Key)
		return nil, err
	}
	s.logger.InfoContext(ctx, "receipt uploaded", "user_id", userID, "receipt_id", r.ID,
		"file_type", r.FileType, "size_bytes", r.SizeBytes)
	s.notify()
	return r, nil
}

// TooLargeMessage is the user-facing message for files over the limit.
func TooLargeMessage(maxBytes int64) string {
	return fmt.Sprintf("The file is larger than the %s upload limit.", FormatBytes(maxBytes))
}

func fileProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, filetype.ErrUnsupportedType):
		return "Only JPEG, PNG, WebP and PDF files are supported."
	case errors.Is(err, filetype.ErrEmpty):
		return "The file is empty."
	case errors.Is(err, filetype.ErrContentMismatch):
		return "The file's contents do not match its extension. Upload a real JPEG, PNG, WebP or PDF file."
	case errors.Is(err, filetype.ErrCorrupt):
		return "The file appears to be damaged or incomplete. Try saving or scanning it again."
	case errors.Is(err, filetype.ErrImageTooLarge):
		return fmt.Sprintf("The image is too large (over %d megapixels or %d pixels on a side). Resize it and try again.",
			filetype.MaxImagePixels/1_000_000, filetype.MaxImageDimension)
	}
	return ""
}

func (s *ReceiptService) removeFile(ctx context.Context, key string) {
	// Use a fresh context: cleanup must happen even if the request was cancelled.
	if err := s.files.Delete(context.WithoutCancel(ctx), key); err != nil {
		s.logger.ErrorContext(ctx, "could not remove stored file", "storage_key", key, "err", err)
	}
}

// Get returns the user's receipt or models.ErrNotFound.
func (s *ReceiptService) Get(ctx context.Context, userID, id int64) (*models.Receipt, error) {
	return s.receipts.GetForUser(ctx, userID, id)
}

// ReceiptQuery is a listing request as it arrives from the user.
type ReceiptQuery struct {
	// Status is ignored unless it names a known status.
	Status string
	Query  string
	// Page is 1-based; values out of range are clamped.
	Page int
}

// ReceiptPage is one page of a receipt listing.
type ReceiptPage struct {
	Receipts   []models.Receipt
	Status     models.ReceiptStatus
	Query      string
	Page       int
	TotalPages int
	Total      int
}

// Filtered reports whether a status or search filter is active.
func (p *ReceiptPage) Filtered() bool { return p.Status != "" || p.Query != "" }

// HasPrev reports whether there is a previous page.
func (p *ReceiptPage) HasPrev() bool { return p.Page > 1 }

// HasNext reports whether there is a next page.
func (p *ReceiptPage) HasNext() bool { return p.Page < p.TotalPages }

// PrevPage is the number of the previous page.
func (p *ReceiptPage) PrevPage() int { return p.Page - 1 }

// NextPage is the number of the next page.
func (p *ReceiptPage) NextPage() int { return p.Page + 1 }

// List returns one page of the user's receipts, newest first.
func (s *ReceiptService) List(ctx context.Context, userID int64, q ReceiptQuery) (*ReceiptPage, error) {
	p := &ReceiptPage{Query: truncateRunes(strings.TrimSpace(q.Query), maxQueryRunes), Page: max(q.Page, 1)}
	if st := models.ReceiptStatus(q.Status); st.Valid() {
		p.Status = st
	}
	f := models.ReceiptFilter{Status: p.Status, Query: p.Query, Limit: ReceiptPageSize,
		Offset: (p.Page - 1) * ReceiptPageSize}
	list, total, err := s.receipts.ListForUser(ctx, userID, f)
	if err != nil {
		return nil, err
	}
	p.Total = total
	p.TotalPages = max((total+ReceiptPageSize-1)/ReceiptPageSize, 1)
	if p.Page > p.TotalPages {
		// Past the end (e.g. after deletions): show the last page instead.
		p.Page = p.TotalPages
		f.Offset = (p.Page - 1) * ReceiptPageSize
		if list, total, err = s.receipts.ListForUser(ctx, userID, f); err != nil {
			return nil, err
		}
		p.Total = total
	}
	p.Receipts = list
	return p, nil
}

// Recent returns the user's n most recent receipts.
func (s *ReceiptService) Recent(ctx context.Context, userID int64, n int) ([]models.Receipt, error) {
	list, _, err := s.receipts.ListForUser(ctx, userID, models.ReceiptFilter{Limit: n})
	return list, err
}

// StatusCounts returns how many receipts the user has in each status.
func (s *ReceiptService) StatusCounts(ctx context.Context, userID int64) (map[models.ReceiptStatus]int, error) {
	return s.receipts.CountByStatus(ctx, userID)
}

// Delete removes the receipt's metadata and then its file. The database
// row goes first so no record ever points at a missing file; a file that
// cannot be removed is logged.
func (s *ReceiptService) Delete(ctx context.Context, userID, id int64) error {
	r, err := s.receipts.DeleteForUser(ctx, userID, id)
	if err != nil {
		return err
	}
	s.removeFile(ctx, r.StorageKey)
	s.logger.InfoContext(ctx, "receipt deleted", "user_id", userID, "receipt_id", id)
	return nil
}

// Retry queues a receipt whose processing failed for another attempt. It
// returns models.ErrInvalidState when the receipt has not failed.
func (s *ReceiptService) Retry(ctx context.Context, userID, id int64) error {
	if err := s.receipts.RetryForUser(ctx, userID, id); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "receipt processing retry requested", "user_id", userID, "receipt_id", id)
	s.notify()
	return nil
}

// Text returns the extracted text of the user's receipt, or
// models.ErrNotFound when the receipt does not exist, belongs to someone
// else or has no text yet.
func (s *ReceiptService) Text(ctx context.Context, userID, id int64) (*models.ReceiptText, error) {
	return s.texts.GetForUser(ctx, userID, id)
}

// Open returns the receipt and its file for viewing or download. The
// caller must close the file.
func (s *ReceiptService) Open(ctx context.Context, userID, id int64) (*models.Receipt, storage.File, error) {
	r, err := s.receipts.GetForUser(ctx, userID, id)
	if err != nil {
		return nil, nil, err
	}
	f, err := s.files.Open(ctx, r.StorageKey)
	if errors.Is(err, storage.ErrNotFound) {
		s.logger.ErrorContext(ctx, "stored file missing", "receipt_id", r.ID, "storage_key", r.StorageKey)
		return nil, nil, models.ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return r, f, nil
}

// FormatBytes renders a byte count such as "15 MB" or "312 KB".
func FormatBytes(n int64) string {
	const unit = 1024
	switch {
	case n >= unit*unit:
		mb := float64(n) / (unit * unit)
		if mb == float64(int64(mb)) {
			return fmt.Sprintf("%d MB", int64(mb))
		}
		return fmt.Sprintf("%.1f MB", mb)
	case n >= unit:
		return fmt.Sprintf("%d KB", (n+unit/2)/unit)
	}
	return fmt.Sprintf("%d bytes", n)
}

// truncateRunes shortens s to at most n runes.
func truncateRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
