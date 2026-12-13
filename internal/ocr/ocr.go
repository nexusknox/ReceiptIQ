// Package ocr recognizes text in receipt images with Tesseract OCR.
//
// Tesseract is an external program installed on the host. It is run as a
// child process (never through a shell) with a timeout, bounded output and
// a single image written to a private temporary file. Images are decoded
// and normalized in Go first (see Prepare), so Tesseract always receives a
// plain grayscale PNG regardless of the uploaded format.
package ocr

import (
	"context"
	"errors"
)

// Engine recognizes the text in an encoded image (JPEG, PNG or WebP).
type Engine interface {
	Recognize(ctx context.Context, image []byte) (*Result, error)
}

// Result is the text recognized in one image.
type Result struct {
	// Text is the recognized text, one line per detected text line and a
	// blank line between text blocks. It is not normalized further.
	Text string
	// Confidence is the mean word confidence reported by Tesseract, from 0
	// to 100. It is 0 when no words were found.
	Confidence float64
	// Words is the number of recognized words.
	Words int
	// Rotation is the clockwise rotation in degrees (0, 90, 180 or 270)
	// applied before recognition, beyond the EXIF orientation.
	Rotation int
}

// Errors describing why recognition failed. Callers map them to messages
// for users; the wrapped details are meant for logs only.
var (
	// ErrNotInstalled means the tesseract executable could not be found.
	ErrNotInstalled = errors.New("tesseract is not installed")
	// ErrLanguageMissing means the language data for the configured
	// OCR language is not installed.
	ErrLanguageMissing = errors.New("tesseract language data is not installed")
	// ErrTimeout means a single Tesseract run took too long.
	ErrTimeout = errors.New("tesseract timed out")
	// ErrFailed means Tesseract exited with an error or produced output
	// that could not be understood.
	ErrFailed = errors.New("tesseract failed")
	// ErrOutputTooLarge means Tesseract produced more output than allowed.
	ErrOutputTooLarge = errors.New("tesseract output too large")
	// ErrImage means the image could not be decoded or is too large.
	ErrImage = errors.New("image could not be read")
)
