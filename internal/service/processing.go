package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nexusknox/receiptiq/internal/extract"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/ocr"
	"github.com/nexusknox/receiptiq/internal/storage"
)

// ProcessingQueue is the persistence the receipt processor needs. See
// repository.ProcessingRepository for the state machine it implements.
type ProcessingQueue interface {
	ClaimNext(ctx context.Context, now time.Time) (*models.Receipt, error)
	Complete(ctx context.Context, r *models.Receipt, text *models.ReceiptText) error
	Fail(ctx context.Context, r *models.Receipt, message, internalErr string) error
	Requeue(ctx context.Context, r *models.Receipt, message, internalErr string, notBefore time.Time) error
	RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error)
}

// TextExtractor reads the text of a stored receipt; *extract.Extractor in
// production.
type TextExtractor interface {
	Extract(ctx context.Context, fileType string, data []byte) (*extract.Result, error)
}

// ProcessingOptions configure the receipt processor.
type ProcessingOptions struct {
	// Timeout bounds the processing of one receipt.
	Timeout time.Duration
	// MaxRetries is how often a temporary failure is retried
	// automatically before the receipt is marked failed.
	MaxRetries int
	// RetryBackoff is the delay before the first automatic retry; it
	// doubles with every further attempt, up to maxBackoff.
	RetryBackoff time.Duration
	// OCRLanguage is recorded with OCR'd text.
	OCRLanguage string
}

// maxBackoff caps the delay between automatic retries.
const maxBackoff = 15 * time.Minute

// Outcome describes what ProcessNext did.
type Outcome int

const (
	// OutcomeIdle means there was nothing to process.
	OutcomeIdle Outcome = iota
	// OutcomeDone means a receipt was processed, successfully or with a
	// permanent failure recorded on it.
	OutcomeDone
	// OutcomeRetry means a temporary error occurred and the receipt was
	// put back in the queue; callers should back off before continuing.
	OutcomeRetry
)

// Messages stored on receipts. They are shown to the receipt's owner, so
// they never contain internal error details.
const (
	msgTransientRetry = "A temporary problem interrupted processing. It will be retried automatically."
	msgInterrupted    = "Processing was interrupted repeatedly. Use Retry to try again."
	msgTesseract      = "Text recognition (OCR) is unavailable: Tesseract OCR is not installed on the server " +
		"or TESSERACT_PATH is wrong. Install Tesseract (see the README), then use Retry."
	msgLanguage = "Text recognition (OCR) is unavailable: the Tesseract language data for %q is not " +
		"installed. Install the language pack (see the README), then use Retry."
	msgOCRTimeout = "Text recognition took too long and was stopped. Try a smaller or sharper image, then upload it again."
	msgOCRFailed  = "Text recognition failed for this image. Try a clearer photo or scan, then upload it again."
	msgNoTextImg  = "No text could be recognized in this image. Make sure the receipt is in focus, well lit and " +
		"fills most of the photo, then upload it again."
	msgNoTextPDF = "No text was found in this PDF. If it is a scan, its pages may use an image format that cannot " +
		"be read here; try scanning or exporting it as a JPEG or PNG image instead."
	msgBadImage  = "The image could not be read. It may be damaged; try exporting or saving it again."
	msgMalformed = "The file could not be read. It may be damaged or saved in an unusual format; try saving or " +
		"exporting it again and upload the new file."
	msgEncrypted = "The PDF is password-protected. Remove the password, then upload it again."
	msgTooLarge  = "The file's contents are too large to process safely."
	msgMissing   = "The stored file is missing. Delete this receipt and upload it again."
	msgChecksum  = "The stored file does not match the original upload. Delete this receipt and upload it again."
)

// ProcessingService extracts the text of uploaded receipts. It is driven by
// background workers (see package jobs) and never runs in a request.
//
// State machine (receipts.status):
//
//	pending --claim--> processing --success--> text_extracted
//	                              --permanent error--> failed --user retry--> pending
//	                              --temporary error--> pending, after a back-off
//	                                                   (failed once retries are used up)
//	                              --server stopped--> pending (recovered on restart)
type ProcessingService struct {
	queue   ProcessingQueue
	files   storage.Store
	extract TextExtractor
	opts    ProcessingOptions
	logger  *slog.Logger
	now     func() time.Time
}

// NewProcessingService validates the options and returns a processor.
func NewProcessingService(queue ProcessingQueue, files storage.Store, extractor TextExtractor,
	opts ProcessingOptions, logger *slog.Logger, options ...Option) (*ProcessingService, error) {
	if opts.Timeout <= 0 || opts.MaxRetries < 0 {
		return nil, errors.New("processing: timeout must be positive and retries not negative")
	}
	if opts.RetryBackoff <= 0 {
		opts.RetryBackoff = 30 * time.Second
	}
	o := applyOptions(options)
	return &ProcessingService{queue: queue, files: files, extract: extractor, opts: opts,
		logger: logger, now: o.now}, nil
}

// MaxAttempts is the number of runs a receipt gets before a temporary
// problem fails it: the first attempt plus MaxRetries.
func (s *ProcessingService) MaxAttempts() int { return s.opts.MaxRetries + 1 }

// StaleAfter is how long a receipt may stay in 'processing' before it is
// considered abandoned by a stopped server.
func (s *ProcessingService) StaleAfter() time.Duration {
	return 2*s.opts.Timeout + time.Minute
}

// RecoverStale requeues (or fails, when out of attempts) receipts that a
// stopped server left in 'processing'.
func (s *ProcessingService) RecoverStale(ctx context.Context) (int64, error) {
	n, err := s.queue.RecoverStale(ctx, s.now().Add(-s.StaleAfter()), s.MaxAttempts(), msgInterrupted)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "recovered interrupted receipts", "count", n)
	}
	return n, nil
}

// backoff is the delay before the next attempt after the given attempt
// failed temporarily.
func (s *ProcessingService) backoff(attempt int) time.Duration {
	d := s.opts.RetryBackoff
	for i := 1; i < attempt && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

// processingError is a failure with a message for the receipt's owner.
type processingError struct {
	message   string
	permanent bool
	err       error
}

func (e *processingError) Error() string { return e.message + ": " + fmt.Sprint(e.err) }
func (e *processingError) Unwrap() error { return e.err }

func permanent(err error, message string) error {
	return &processingError{message: message, permanent: true, err: err}
}

// ProcessNext claims the oldest ready receipt and extracts its text. It
// returns an error only when the queue itself cannot be used.
func (s *ProcessingService) ProcessNext(ctx context.Context) (Outcome, error) {
	r, err := s.queue.ClaimNext(ctx, s.now())
	if errors.Is(err, models.ErrNotFound) {
		return OutcomeIdle, nil
	}
	if err != nil {
		return OutcomeIdle, fmt.Errorf("claim receipt: %w", err)
	}
	log := s.logger.With("receipt_id", r.ID, "user_id", r.UserID, "file_type", r.FileType, "attempt", r.ProcessingAttempts)
	start := time.Now()

	runCtx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	text, perr := s.process(runCtx, r)
	cancel()

	// Record the outcome even if ctx was cancelled (shutdown) or the run
	// timed out.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancelSave()

	if perr == nil {
		text.DurationMS = int(time.Since(start).Milliseconds())
		err := s.queue.Complete(saveCtx, r, text)
		if errors.Is(err, models.ErrNotFound) {
			log.InfoContext(ctx, "receipt changed during processing; result discarded")
			return OutcomeDone, nil
		}
		if err == nil {
			attrs := []any{"method", text.Method, "pages", text.PageCount, "chars", text.CharCount,
				"duration_ms", text.DurationMS}
			if text.Confidence != nil {
				attrs = append(attrs, "ocr_confidence", fmt.Sprintf("%.1f", *text.Confidence))
			}
			log.InfoContext(ctx, "receipt text extracted", attrs...)
			return OutcomeDone, nil
		}
		perr = err // database trouble: treat as temporary below
	}

	var pe *processingError
	switch {
	case ctx.Err() != nil:
		// Shutting down: put the receipt back for the next start, without
		// a delay and without using up an attempt's message.
		log.InfoContext(ctx, "processing interrupted by shutdown; requeued")
		return OutcomeRetry, s.record(saveCtx, r, s.queue.Requeue(saveCtx, r, "", "interrupted by shutdown", s.now()))
	case errors.As(perr, &pe) && pe.permanent:
		log.WarnContext(ctx, "receipt processing failed", "reason", pe.message, "err", pe.err)
		return OutcomeDone, s.record(saveCtx, r, s.queue.Fail(saveCtx, r, pe.message, perr.Error()))
	case r.ProcessingAttempts < s.MaxAttempts():
		delay := s.backoff(r.ProcessingAttempts)
		log.WarnContext(ctx, "temporary processing error; will retry", "err", perr, "retry_in", delay.String())
		return OutcomeRetry, s.record(saveCtx, r,
			s.queue.Requeue(saveCtx, r, msgTransientRetry, perr.Error(), s.now().Add(delay)))
	default:
		log.ErrorContext(ctx, "receipt processing failed after retries", "err", perr)
		msg := fmt.Sprintf("Processing failed %d times because of a temporary problem. Use Retry to try again later.",
			r.ProcessingAttempts)
		return OutcomeDone, s.record(saveCtx, r, s.queue.Fail(saveCtx, r, msg, perr.Error()))
	}
}

// record reports a failed status update, ignoring receipts that were
// deleted or retried meanwhile.
func (s *ProcessingService) record(ctx context.Context, r *models.Receipt, err error) error {
	if err == nil || errors.Is(err, models.ErrNotFound) {
		return nil
	}
	return fmt.Errorf("update receipt %d status: %w", r.ID, err)
}

// process reads, verifies and extracts one receipt.
func (s *ProcessingService) process(ctx context.Context, r *models.Receipt) (*models.ReceiptText, error) {
	data, err := s.readFile(ctx, r)
	if err != nil {
		return nil, err
	}
	res, err := s.runExtract(ctx, r.FileType, data)
	if err != nil {
		return nil, s.classify(ctx, r.FileType, err)
	}
	return s.buildText(res), nil
}

// readFile loads the stored file and checks it against the size and
// checksum recorded at upload.
func (s *ProcessingService) readFile(ctx context.Context, r *models.Receipt) ([]byte, error) {
	f, err := s.files.Open(ctx, r.StorageKey)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrInvalidKey) {
		return nil, permanent(err, msgMissing)
	}
	if err != nil {
		return nil, fmt.Errorf("open stored file: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	data, err := io.ReadAll(io.TeeReader(io.LimitReader(f, r.SizeBytes+1), h))
	if err != nil {
		return nil, fmt.Errorf("read stored file: %w", err)
	}
	if int64(len(data)) != r.SizeBytes || hex.EncodeToString(h.Sum(nil)) != r.ChecksumSHA256 {
		return nil, permanent(errors.New("checksum mismatch"), msgChecksum)
	}
	return data, nil
}

// runExtract runs the extractor in its own goroutine so that a parser that
// ignores cancellation cannot hold the worker past the timeout. Panics are
// converted to errors.
func (s *ProcessingService) runExtract(ctx context.Context, fileType string, data []byte) (*extract.Result, error) {
	type result struct {
		res *extract.Result
		err error
	}
	ch := make(chan result, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				ch <- result{err: fmt.Errorf("%w: panic: %v", extract.ErrMalformed, v)}
			}
		}()
		res, err := s.extract.Extract(ctx, fileType, data)
		ch <- result{res, err}
	}()
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// classify turns an extraction error into a permanent failure with a
// message, or leaves it as a temporary error to be retried.
func (s *ProcessingService) classify(ctx context.Context, fileType string, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded:
		return permanent(err, fmt.Sprintf("Processing took longer than %s and was stopped. "+
			"Try a smaller or clearer file.", s.opts.Timeout))
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, ocr.ErrNotInstalled):
		return permanent(err, msgTesseract)
	case errors.Is(err, ocr.ErrLanguageMissing):
		return permanent(err, fmt.Sprintf(msgLanguage, s.opts.OCRLanguage))
	case errors.Is(err, ocr.ErrTimeout):
		return permanent(err, msgOCRTimeout)
	case errors.Is(err, ocr.ErrFailed), errors.Is(err, ocr.ErrOutputTooLarge):
		return permanent(err, msgOCRFailed)
	case errors.Is(err, ocr.ErrImage):
		return permanent(err, msgBadImage)
	case errors.Is(err, extract.ErrNoText):
		if fileType == "pdf" {
			return permanent(err, msgNoTextPDF)
		}
		return permanent(err, msgNoTextImg)
	case errors.Is(err, extract.ErrEncrypted):
		return permanent(err, msgEncrypted)
	case errors.Is(err, extract.ErrTooLarge):
		return permanent(err, msgTooLarge)
	case errors.Is(err, extract.ErrMalformed):
		return permanent(err, msgMalformed)
	case errors.Is(err, extract.ErrUnsupported):
		return permanent(err, "This file type cannot be processed.")
	}
	// Anything else (temporary files, starting Tesseract) may be a passing
	// problem: retry with back-off, within the retry budget.
	return err
}

// buildText assembles the stored text from the extracted pages: pages are
// joined with a blank line, and each page's character range is recorded.
func (s *ProcessingService) buildText(res *extract.Result) *models.ReceiptText {
	t := &models.ReceiptText{PageCount: max(res.PageCount, 1)}
	var b strings.Builder
	var hasText, hasOCR bool
	var words int
	var confSum float64
	pos := 0
	for i, p := range res.Pages {
		if i > 0 {
			b.WriteString("\n\n")
			pos += 2
		}
		b.WriteString(p.Text)
		n := utf8.RuneCountInString(p.Text)
		t.Pages = append(t.Pages, models.TextPage{Number: p.Number, Method: p.Method,
			Confidence: p.Confidence, Start: pos, End: pos + n})
		pos += n
		switch p.Method {
		case models.MethodOCR:
			hasOCR = true
			if p.Confidence != nil {
				w := max(p.Words, 1)
				words += w
				confSum += *p.Confidence * float64(w)
			}
		default:
			hasText = true
		}
	}
	t.Content = b.String()
	t.CharCount = pos
	switch {
	case hasOCR && hasText:
		t.Method = models.MethodMixed
	case hasOCR:
		t.Method = models.MethodOCR
	default:
		t.Method = models.MethodPDFText
	}
	if hasOCR {
		t.OCRLanguage = s.opts.OCRLanguage
		if words > 0 {
			conf := confSum / float64(words)
			t.Confidence = &conf
		}
	}
	t.Notice = notice(res)
	return t
}

// notice explains partial extractions to the user.
func notice(res *extract.Result) string {
	var parts []string
	if n := res.UnreadablePages; n > 0 {
		what := "1 scanned page could not be read"
		if n > 1 {
			what = fmt.Sprintf("%d scanned pages could not be read", n)
		}
		switch {
		case errors.Is(res.OCRError, ocr.ErrNotInstalled):
			what += " because Tesseract OCR is not installed on the server (install it, then upload the receipt again)"
		case errors.Is(res.OCRError, ocr.ErrLanguageMissing):
			what += " because the OCR language data is not installed"
		}
		parts = append(parts, what+".")
	}
	if res.Truncated {
		parts = append(parts, "This document is long: only its first part was read.")
	}
	return strings.Join(parts, " ")
}
