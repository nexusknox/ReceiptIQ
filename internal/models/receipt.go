package models

import "time"

// ReceiptStatus tracks where a receipt is in the processing pipeline.
type ReceiptStatus string

// Receipt statuses. Uploads start as pending. OCR and AI extraction (later
// phases) move a receipt to processing and then awaiting_review or failed;
// the user's confirmation makes it confirmed.
const (
	ReceiptPending        ReceiptStatus = "pending"
	ReceiptProcessing     ReceiptStatus = "processing"
	ReceiptAwaitingReview ReceiptStatus = "awaiting_review"
	ReceiptConfirmed      ReceiptStatus = "confirmed"
	ReceiptFailed         ReceiptStatus = "failed"
)

// ReceiptStatuses lists every status in pipeline order.
var ReceiptStatuses = []ReceiptStatus{
	ReceiptPending, ReceiptProcessing, ReceiptAwaitingReview, ReceiptConfirmed, ReceiptFailed,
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
	StatusMessage    string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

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
