// Package extract turns stored receipt files into normalized text.
//
// Images are read with OCR. PDFs are read from their text layer; pages
// with too little selectable text (scans) fall back to OCR of the images
// embedded in the page. Every parser treats its input as untrusted:
// decompressed sizes are bounded, and panics inside the third-party PDF
// parser are turned into errors.
package extract

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/ocr"
)

// Limits bound the work done for one receipt. Zero values use defaults.
type Limits struct {
	// MaxPages caps the PDF pages read.
	MaxPages int
	// MaxOCRPages caps the scanned PDF pages sent to OCR.
	MaxOCRPages int
	// MaxChars caps the normalized text kept.
	MaxChars int
	// MinPageChars: a PDF page with fewer letters and digits in its text
	// layer is treated as scanned and OCR'd.
	MinPageChars int
}

// Defaults for Limits. Receipts and invoices are short; the limits leave
// room for multi-page invoices while bounding the cost of odd uploads.
const (
	DefaultMaxPages     = 20
	DefaultMaxOCRPages  = 10
	DefaultMaxChars     = 100_000
	DefaultMinPageChars = 20
)

func (l Limits) withDefaults() Limits {
	if l.MaxPages <= 0 {
		l.MaxPages = DefaultMaxPages
	}
	if l.MaxOCRPages <= 0 {
		l.MaxOCRPages = DefaultMaxOCRPages
	}
	if l.MaxChars <= 0 {
		l.MaxChars = DefaultMaxChars
	}
	if l.MinPageChars <= 0 {
		l.MinPageChars = DefaultMinPageChars
	}
	return l
}

// Page is the text of one page (an image counts as one page).
type Page struct {
	Number int
	Method models.ExtractionMethod
	Text   string
	// Confidence is the mean OCR word confidence for OCR'd pages.
	Confidence *float64
	// Words is the number of OCR'd words (0 for PDF text).
	Words int
}

// Result is the extracted text of a receipt.
type Result struct {
	// Pages with text, in order; never empty.
	Pages []Page
	// PageCount is the number of pages in the source (1 for images).
	PageCount int
	// Truncated reports that pages or text beyond the limits were dropped.
	Truncated bool
	// UnreadablePages counts scanned pages whose text could not be
	// recovered (unsupported image encoding, OCR budget exhausted or an
	// OCR failure).
	UnreadablePages int
	// OCRError is the first OCR failure on a page that was skipped, such
	// as ocr.ErrNotInstalled when a PDF mixes text and scanned pages.
	OCRError error
}

// Errors describing why a receipt could not be read. They are safe to map
// to user-facing messages. OCR failures are reported with the ocr
// package's errors.
var (
	ErrUnsupported = errors.New("unsupported file type")
	ErrNoText      = errors.New("no text found")
	ErrMalformed   = errors.New("file is damaged or not in the expected format")
	ErrEncrypted   = errors.New("file is encrypted")
	ErrTooLarge    = errors.New("file content exceeds processing limits")
)

// Extractor reads receipt text with a PDF parser and an OCR engine.
type Extractor struct {
	ocr ocr.Engine
	lim Limits
}

// New returns an Extractor. engine may be nil, in which case images and
// scanned pages fail with ocr.ErrNotInstalled.
func New(engine ocr.Engine, lim Limits) *Extractor {
	return &Extractor{ocr: engine, lim: lim.withDefaults()}
}

// Extract reads the text of a receipt of the given file type ("jpeg",
// "png", "webp" or "pdf").
func (e *Extractor) Extract(ctx context.Context, fileType string, data []byte) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		res *Result
		err error
	)
	switch fileType {
	case "jpeg", "png", "webp":
		res, err = e.extractImage(ctx, data)
	case "pdf":
		res, err = e.extractPDF(ctx, data)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupported, fileType)
	}
	if err != nil {
		return nil, err
	}
	if len(res.Pages) == 0 {
		if res.OCRError != nil {
			return nil, res.OCRError
		}
		return nil, ErrNoText
	}
	e.truncate(res)
	return res, nil
}

func (e *Extractor) recognize(ctx context.Context, img []byte) (*ocr.Result, error) {
	if e.ocr == nil {
		return nil, ocr.ErrNotInstalled
	}
	return e.ocr.Recognize(ctx, img)
}

func (e *Extractor) extractImage(ctx context.Context, data []byte) (*Result, error) {
	r, err := e.recognize(ctx, data)
	if err != nil {
		return nil, err
	}
	res := &Result{PageCount: 1}
	if text := Normalize(r.Text); text != "" {
		conf := r.Confidence
		res.Pages = []Page{{Number: 1, Method: models.MethodOCR, Text: text, Confidence: &conf, Words: r.Words}}
	}
	return res, nil
}

func (e *Extractor) extractPDF(ctx context.Context, data []byte) (*Result, error) {
	doc, err := openPDF(data)
	if err != nil {
		return nil, err
	}
	res := &Result{PageCount: doc.numPages()}
	last := res.PageCount
	if last > e.lim.MaxPages {
		last, res.Truncated = e.lim.MaxPages, true
	}

	var total int64
	failed, ocrPages := 0, 0
	ocrUnavailable := false
	for i := 1; i <= last; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, err := doc.page(i)
		if err != nil {
			failed++
			continue
		}
		n, err := pageContentSize(p, maxPageContentBytes)
		total += n
		if errors.Is(err, ErrTooLarge) || total > maxTotalContentBytes {
			return nil, fmt.Errorf("%w: page %d content", ErrTooLarge, i)
		}
		text := ""
		if err == nil {
			if raw, err := pageText(p); err == nil {
				text = Normalize(raw)
			}
		}
		if meaningfulChars(text) >= e.lim.MinPageChars {
			res.Pages = append(res.Pages, Page{Number: i, Method: models.MethodPDFText, Text: text})
			continue
		}

		// Little or no text layer: a scanned page.
		var page *Page
		switch {
		case ocrUnavailable:
		case ocrPages >= e.lim.MaxOCRPages:
			res.Truncated = true
		default:
			ocrPages++
			page, err = e.ocrPage(ctx, doc, p, i)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				if res.OCRError == nil {
					res.OCRError = err
				}
				// Without Tesseract (or its language data) no other page
				// can be read either; skip OCR for the rest.
				ocrUnavailable = errors.Is(err, ocr.ErrNotInstalled) || errors.Is(err, ocr.ErrLanguageMissing)
			}
		}
		switch {
		case page != nil:
			res.Pages = append(res.Pages, *page)
		case text != "":
			// Keep the little text there is (e.g. a scan with a printed
			// header) rather than nothing.
			res.Pages = append(res.Pages, Page{Number: i, Method: models.MethodPDFText, Text: text})
		default:
			res.UnreadablePages++
		}
	}
	if failed == last {
		return nil, fmt.Errorf("%w: no readable pages", ErrMalformed)
	}
	return res, nil
}

// ocrPage OCRs the images embedded in a scanned page. It returns nil and
// no error when the page has no usable images or no text was recognized.
func (e *Extractor) ocrPage(ctx context.Context, doc *pdfDoc, p pdf.Page, number int) (*Page, error) {
	imgs, err := doc.pageImages(p)
	if err != nil || len(imgs) == 0 {
		return nil, err
	}
	var texts []string
	var words int
	var confSum float64
	var firstErr error
	for _, img := range imgs {
		data, err := doc.encodedImage(img)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		r, err := e.recognize(ctx, data)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, ocr.ErrNotInstalled) || errors.Is(err, ocr.ErrLanguageMissing) {
				return nil, err
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if t := Normalize(r.Text); t != "" {
			texts = append(texts, t)
			words += r.Words
			confSum += r.Confidence * float64(r.Words)
		}
	}
	if len(texts) == 0 {
		if errors.Is(firstErr, errUnsupportedImage) {
			// Not an OCR failure: the page simply cannot be read here.
			return nil, nil
		}
		return nil, firstErr
	}
	page := &Page{Number: number, Method: models.MethodOCR, Text: strings.Join(texts, "\n\n"), Words: words}
	if words > 0 {
		conf := confSum / float64(words)
		page.Confidence = &conf
	}
	return page, nil
}

// truncate applies MaxChars across pages.
func (e *Extractor) truncate(res *Result) {
	remaining := e.lim.MaxChars
	for i := range res.Pages {
		n := utf8.RuneCountInString(res.Pages[i].Text)
		if n <= remaining {
			remaining -= n
			continue
		}
		res.Truncated = true
		res.Pages[i].Text = strings.TrimSpace(truncateRunes(res.Pages[i].Text, remaining))
		keep := i
		if res.Pages[i].Text != "" {
			keep++
		}
		res.Pages = res.Pages[:keep]
		return
	}
}

// meaningfulChars counts letters and digits.
func meaningfulChars(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

// truncateRunes returns the first n runes of s.
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
