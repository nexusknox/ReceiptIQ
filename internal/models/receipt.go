package models

import "time"

// ReceiptStatus tracks where a receipt is in the processing pipeline.
type ReceiptStatus string

// Receipt statuses. Uploads start as pending. A background worker moves a
// receipt to processing and, once its text is extracted, to text_extracted
// (or to failed). AI extraction (a later phase) moves it on to
// awaiting_review; the user's confirmation makes it confirmed.
const (
	ReceiptPending        ReceiptStatus = "pending"
	ReceiptProcessing     ReceiptStatus = "processing"
	ReceiptTextExtracted  ReceiptStatus = "text_extracted"
	ReceiptAwaitingReview ReceiptStatus = "awaiting_review"
	ReceiptConfirmed      ReceiptStatus = "confirmed"
	ReceiptFailed         ReceiptStatus = "failed"
)

// ReceiptStatuses lists every status in pipeline order.
var ReceiptStatuses = []ReceiptStatus{
	ReceiptPending, ReceiptProcessing, ReceiptTextExtracted, ReceiptAwaitingReview, ReceiptConfirmed, ReceiptFailed,
}

// Valid reports whether s is a known status.
func (s ReceiptStatus) Valid() bool {
	for _, v := range ReceiptStatuses {
		if s == v {
			return true
		}
	}
	return false
}

// Label is a short human-readable description of the status.
func (s ReceiptStatus) Label() string {
	switch s {
	case ReceiptPending:
		return "Uploaded"
	case ReceiptProcessing:
		return "Processing"
	case ReceiptTextExtracted:
		return "Text extracted"
	case ReceiptAwaitingReview:
		return "Awaiting review"
	case ReceiptConfirmed:
		return "Confirmed"
	case ReceiptFailed:
		return "Failed"
	}
	return string(s)
}

// Receipt is an uploaded receipt image or PDF. The file itself is stored on
// disk under StorageKey; OriginalFilename is display metadata only.
type Receipt struct {
	ID               int64
	UserID           int64
	OriginalFilename string
	StorageKey       string
	FileType         string // jpeg | png | webp | pdf
	ContentType      string
	SizeBytes        int64
	ChecksumSHA256   string // lower-case hex
	Status           ReceiptStatus
	// StatusMessage is shown to the owner (why processing failed, or that
	// it will be retried). It never contains internal error details.
	StatusMessage string
	// ProcessingAttempts counts worker claims since the upload or the last
	// manual retry.
	ProcessingAttempts  int
	ProcessingStartedAt *time.Time
	// NextAttemptAt delays the next claim after a temporary failure.
	NextAttemptAt *time.Time
	// ProcessingError describes the last failure for troubleshooting. It
	// is internal and never shown to users.
	ProcessingError string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// InQueue reports whether the receipt is waiting for or undergoing
// processing, so its status is about to change.
func (r *Receipt) InQueue() bool {
	return r.Status == ReceiptPending || r.Status == ReceiptProcessing
}

// CanRetry reports whether the user can queue the receipt for another
// processing attempt.
func (r *Receipt) CanRetry() bool { return r.Status == ReceiptFailed }

// IsImage reports whether the receipt is an image that browsers can show
// inline.
func (r *Receipt) IsImage() bool {
	switch r.FileType {
	case "jpeg", "png", "webp":
		return true
	}
	return false
}

// ReceiptFilter narrows a receipt listing. Zero values mean "no filter".
type ReceiptFilter struct {
	Status ReceiptStatus
	// Query matches original file names, case-insensitively.
	Query  string
	Limit  int
	Offset int
}
