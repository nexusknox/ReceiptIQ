package models

import "time"

// ExtractionMethod records how a receipt's text was obtained.
type ExtractionMethod string

const (
	// MethodPDFText is text read directly from a PDF's text layer.
	MethodPDFText ExtractionMethod = "pdf_text"
	// MethodOCR is text recognized by Tesseract in an image.
	MethodOCR ExtractionMethod = "ocr"
	// MethodMixed is a PDF with both text pages and scanned pages.
	MethodMixed ExtractionMethod = "mixed"
)

// Label is a short human-readable description of the method.
func (m ExtractionMethod) Label() string {
	switch m {
	case MethodPDFText:
		return "PDF text"
	case MethodOCR:
		return "OCR (Tesseract)"
	case MethodMixed:
		return "PDF text and OCR"
	}
	return string(m)
}

// TextPage locates one page of a receipt's text. Start and End are
// character (code point) offsets into ReceiptText.Content.
type TextPage struct {
	Number int              `json:"page"`
	Method ExtractionMethod `json:"method"`
	// Confidence is the mean Tesseract word confidence (0-100) for OCR'd
	// pages, nil otherwise.
	Confidence *float64 `json:"confidence,omitempty"`
	Start      int      `json:"start"`
	End        int      `json:"end"`
}

// ReceiptText is the text extracted from a receipt. It is kept for AI
// extraction, troubleshooting and reprocessing.
type ReceiptText struct {
	ReceiptID int64
	UserID    int64
	Method    ExtractionMethod
	// Content is the normalized text; pages are separated by a blank line.
	Content   string
	CharCount int
	PageCount int
	Pages     []TextPage
	// Confidence is the mean OCR word confidence (0-100) over all OCR'd
	// text, or nil when no OCR was used.
	Confidence *float64
	// OCRLanguage is the Tesseract language used, or "" without OCR.
	OCRLanguage string
	// Notice is a user-facing note about the extraction, e.g. that some
	// pages could not be read.
	Notice     string
	DurationMS int
	CreatedAt  time.Time
}

// LowConfidence is the mean OCR confidence below which extracted text is
// flagged as probably inaccurate.
const LowConfidence = 60

// IsLowConfidence reports whether the OCR'd text is probably inaccurate.
func (t *ReceiptText) IsLowConfidence() bool {
	return t.Confidence != nil && *t.Confidence < LowConfidence
}
