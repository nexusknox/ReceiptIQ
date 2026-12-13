package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"

	"github.com/nexusknox/receiptiq/internal/filetype"
	"github.com/nexusknox/receiptiq/internal/middleware"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/storage"
)

// ReceiptService is the receipt behaviour the handlers need.
type ReceiptService interface {
	Upload(ctx context.Context, userID int64, in service.UploadInput) (*models.Receipt, error)
	Get(ctx context.Context, userID, id int64) (*models.Receipt, error)
	List(ctx context.Context, userID int64, q service.ReceiptQuery) (*service.ReceiptPage, error)
	Recent(ctx context.Context, userID int64, n int) ([]models.Receipt, error)
	StatusCounts(ctx context.Context, userID int64) (map[models.ReceiptStatus]int, error)
	Delete(ctx context.Context, userID, id int64) error
	Open(ctx context.Context, userID, id int64) (*models.Receipt, storage.File, error)
	Retry(ctx context.Context, userID, id int64) error
	Text(ctx context.Context, userID, id int64) (*models.ReceiptText, error)
}

// uploadOverhead allows for the multipart framing and the CSRF field on top
// of the file itself.
const uploadOverhead = 1 << 20

// UploadRequestLimit is the largest request body accepted for an upload of a
// file of at most maxFileBytes. Files slightly over the limit are still read
// and get a message on the form; bigger bodies are cut off while reading.
func UploadRequestLimit(maxFileBytes int64) int64 {
	return maxFileBytes + uploadOverhead
}

// dashboardRecent is how many receipts the dashboard shows.
const dashboardRecent = 5

// pathID parses a positive integer path parameter.
func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func currentUserID(r *http.Request) int64 {
	return middleware.UserFrom(r.Context()).ID
}

// notFoundOrError renders 404 for models.ErrNotFound (including other users'
// records, so their existence is not revealed) and 500 for anything else.
func (h *Handlers) notFoundOrError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, models.ErrNotFound) {
		h.NotFound(w, r)
		return
	}
	h.serverError(w, r, err)
}

// BodyTooLarge renders the response for request bodies over the upload limit.
func (h *Handlers) BodyTooLarge(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusRequestEntityTooLarge, "File too large",
		service.TooLargeMessage(h.MaxUploadBytes)+" Choose a smaller file and try again.")
}

// ListReceipts shows one page of the user's receipts, optionally filtered
// by status or file name.
func (h *Handlers) ListReceipts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	list, err := h.Receipts.List(r.Context(), currentUserID(r), service.ReceiptQuery{
		Status: q.Get("status"),
		Query:  q.Get("q"),
		Page:   page,
	})
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, "Receipts", "receipts")
	p.Data = map[string]any{"Page": list}
	h.Renderer.Render(w, http.StatusOK, "receipts", p)
}

func (h *Handlers) renderUploadForm(w http.ResponseWriter, r *http.Request, status int, errs map[string]string) {
	p := h.page(w, r, "Upload a receipt", "receipts")
	p.Errors = errs
	p.Data = map[string]any{
		"MaxBytes": h.MaxUploadBytes,
		"MaxSize":  service.FormatBytes(h.MaxUploadBytes),
		"Accept":   filetype.AcceptAttr,
	}
	h.Renderer.Render(w, status, "receipt_upload", p)
}

// UploadForm shows the upload page.
func (h *Handlers) UploadForm(w http.ResponseWriter, r *http.Request) {
	h.renderUploadForm(w, r, http.StatusOK, nil)
}

// UploadReceipt handles the multipart upload form.
func (h *Handlers) UploadReceipt(w http.ResponseWriter, r *http.Request) {
	// The CSRF middleware normally parsed the form already (within the same
	// limit); this covers requests that sent the token in a header.
	r.Body = http.MaxBytesReader(w, r.Body, UploadRequestLimit(h.MaxUploadBytes))
	if err := r.ParseMultipartForm(middleware.MultipartMemory); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.BodyTooLarge(w, r)
			return
		}
		h.badRequest(w, r)
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	var in service.UploadInput
	file, header, err := r.FormFile("file")
	switch {
	case err == nil:
		defer file.Close()
		in.Filename, in.Size, in.Content = header.Filename, header.Size, file
	case errors.Is(err, http.ErrMissingFile):
		// Content stays nil; the service reports "choose a file".
	default:
		h.badRequest(w, r)
		return
	}
	if in.Size > h.MaxUploadBytes {
		h.renderUploadForm(w, r, http.StatusRequestEntityTooLarge,
			map[string]string{"file": service.TooLargeMessage(h.MaxUploadBytes)})
		return
	}

	rc, err := h.Receipts.Upload(r.Context(), currentUserID(r), in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		h.renderUploadForm(w, r, http.StatusUnprocessableEntity, ve.Fields)
		return
	}
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	h.flash.set(w, "receipt_uploaded")
	http.Redirect(w, r, "/receipts/"+strconv.FormatInt(rc.ID, 10), http.StatusSeeOther)
}

// ShowReceipt renders one of the user's receipts.
func (h *Handlers) ShowReceipt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	rc, err := h.Receipts.Get(r.Context(), currentUserID(r), id)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	// Text exists once extraction has succeeded; its absence is normal.
	text, err := h.Receipts.Text(r.Context(), currentUserID(r), id)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, rc.OriginalFilename, "receipts")
	data := map[string]any{"Receipt": rc}
	if text != nil {
		data["Text"] = text
	}
	p.Data = data
	h.Renderer.Render(w, http.StatusOK, "receipt", p)
}

// ReceiptFile serves the original uploaded file. Images are shown inline
// (for the preview) unless ?download=1 is given; PDFs are always downloaded.
// The Content-Type comes from the server-side type check, never from the
// client, and the browser is told not to sniff it or run anything in it.
func (h *Handlers) ReceiptFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	rc, f, err := h.Receipts.Open(r.Context(), currentUserID(r), id)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	defer f.Close()
	ft, ok := filetype.ByName(rc.FileType)
	if !ok {
		h.serverError(w, r, errors.New("receipt has unknown file type "+rc.FileType))
		return
	}

	kind := "inline"
	if !rc.IsImage() || r.URL.Query().Get("download") == "1" {
		kind = "attachment"
	}
	disposition := mime.FormatMediaType(kind, map[string]string{"filename": rc.OriginalFilename})
	if disposition == "" {
		disposition = kind
	}
	hdr := w.Header()
	hdr.Set("Content-Type", ft.ContentType)
	hdr.Set("Content-Disposition", disposition)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
	hdr.Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", rc.CreatedAt, f)
}

// DeleteReceipt removes a receipt and its stored file.
func (h *Handlers) DeleteReceipt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	if err := h.Receipts.Delete(r.Context(), currentUserID(r), id); err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "receipt_deleted")
	http.Redirect(w, r, "/receipts", http.StatusSeeOther)
}

// RetryReceipt queues a receipt whose processing failed for another try.
func (h *Handlers) RetryReceipt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	err := h.Receipts.Retry(r.Context(), currentUserID(r), id)
	switch {
	case err == nil:
		h.flash.set(w, "receipt_retry")
	case errors.Is(err, models.ErrInvalidState):
		h.flash.set(w, "receipt_retry_unavailable")
	default:
		h.notFoundOrError(w, r, err)
		return
	}
	http.Redirect(w, r, "/receipts/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// receiptStatus is the JSON returned by ReceiptStatus.
type receiptStatus struct {
	Status   models.ReceiptStatus `json:"status"`
	Label    string               `json:"label"`
	Message  string               `json:"message"`
	InQueue  bool                 `json:"in_queue"`
	CanRetry bool                 `json:"can_retry"`
}

// ReceiptStatus reports a receipt's processing status as JSON, for the
// detail page to poll while processing runs.
func (h *Handlers) ReceiptStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		jsonError(w, http.StatusNotFound)
		return
	}
	rc, err := h.Receipts.Get(r.Context(), currentUserID(r), id)
	if errors.Is(err, models.ErrNotFound) {
		jsonError(w, http.StatusNotFound)
		return
	}
	if err != nil {
		h.Logger.ErrorContext(r.Context(), "receipt status", "err", err,
			"request_id", middleware.RequestIDFrom(r.Context()))
		jsonError(w, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(receiptStatus{Status: rc.Status, Label: rc.Status.Label(),
		Message: rc.StatusMessage, InQueue: rc.InQueue(), CanRetry: rc.CanRetry()})
}

func jsonError(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(status)})
}
