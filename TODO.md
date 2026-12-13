# TODO

## Phase 1: Foundation (done)

- [x] Go project structure, `cmd/server` and `cmd/migrate` entry points
- [x] Environment configuration with validation and `.env` support
- [x] PostgreSQL connection pool and versioned migration runner
- [x] Users and sessions schema, including a display time zone per user
- [x] Registration, login and logout with secure server-side sessions
- [x] CSRF protection on all state-changing requests
- [x] Input validation
- [x] Responsive layout: landing, register, login, dashboard, settings, error pages
- [x] Settings: display name, time zone and password change
- [x] Expired session cleanup job
- [x] Unit, handler and PostgreSQL integration tests

## Phase 2: Receipt upload and management (done)

- [x] Upload JPEG, PNG, WebP and PDF receipts with a configurable size limit
- [x] File validation by content (magic bytes), extension agreement, image header and dimension checks
- [x] Local filesystem storage with random per-user storage keys and path traversal protection
- [x] Receipt metadata in PostgreSQL (file name, type, size, SHA-256, status)
- [x] Paginated receipt list with status filter and file name search; dashboard summary
- [x] Receipt details with inline image preview and original file download
- [x] Receipt deletion (record and stored file), owner-only access everywhere (404 for others)
- [x] Processing status model: uploaded (pending), processing, awaiting review, confirmed, failed
- [x] Friendly "file too large" handling; CSRF protection for multipart uploads
- [x] Unit, handler and PostgreSQL integration tests

## Phase 3: OCR and text extraction (done)

- [x] Tesseract runner: no shell, per-run timeout, bounded output, stderr kept for logs, missing binary and language data detected
- [x] Image preparation in Go: EXIF orientation, grayscale, scaling; rotated retries for weak OCR results
- [x] PDF text layer extraction with size limits and parser panic recovery
- [x] OCR fallback for scanned PDF pages via embedded JPEG and Flate images (with PNG predictors)
- [x] `receipt_texts` storage: text, method, per-page ranges, OCR confidence, language, notice, timing
- [x] New `text_extracted` status; processing queue with SKIP LOCKED claims, attempts, back-off, stale run recovery
- [x] Permanent vs temporary failures with user-facing messages; `MAX_PROCESSING_RETRIES`; Retry button
- [x] Background workers woken on upload and retry; status polling on the receipt page
- [x] Server starts without Tesseract (warning logged); text PDFs still work, images fail with an actionable message
- [x] Unit tests (fake Tesseract helper process, hand-built PDFs), handler and PostgreSQL integration tests; optional real-Tesseract test

## Phase 4: AI-assisted receipt extraction (waiting for approval)

- [ ] OpenAI structured extraction from the stored text (receipts in `text_extracted`), validation and categorization

## Later phases

- [ ] Review and correction, transaction confirmation and management
- [ ] Search, filters and Chart.js analytics
- [ ] Budgets
- [ ] Natural-language expense assistant with a validated query layer
- [ ] Deployment: systemd, Nginx, HTTPS, backups

## Known limitations

- No password reset or email verification yet (no email support is specified so far).
- No rate limiting on login and registration yet.
- The time zone field accepts any IANA zone name but only suggests common ones.
- Receipts stop at Text extracted until AI extraction arrives in Phase 4.
- OCR quality depends on the photo; there is no deskewing or binarization beyond what Tesseract does itself, and rotation is only retried for weak results.
- Scanned PDF pages stored as CCITT fax, JBIG2 or JPEG 2000 images, inline images and vector-outlined text cannot be read (no pure-Go rasterizer); such pages are reported as unreadable.
- Encrypted PDFs that open without a password: the text layer is read, but their embedded images are not OCR'd.
- Receipts that were extracted cannot be reprocessed from the UI yet (Retry is for failed receipts); reprocessing is a Phase 9 idea.
- OCR runs on the web server host; there is no separate worker process or cross-server queue beyond PostgreSQL row locks.
- Very large images (up to 80 megapixels) are decoded in memory before being scaled down; keep `PROCESSING_WORKERS` modest on small servers.
- One file per upload; bulk upload is a Phase 9 idea.
- PDFs are not previewed in the page (download only), and images have no thumbnails in the list.
- HEIC/HEIF photos (common on iPhones) are not accepted; users must export them as JPEG.
- Duplicate uploads are allowed; the stored SHA-256 makes duplicate detection possible later.
- No per-user storage quota or upload rate limit yet.
- Files whose database record is deleted while the file cannot be removed are only logged, not retried.
