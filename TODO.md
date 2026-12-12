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

## Phase 3: OCR and text extraction (waiting for approval)

- [ ] Tesseract OCR for images, PDF text extraction, OCR fallback for scanned PDFs
- [ ] OCR result storage, processing error handling and retries
- [ ] Background worker that picks up pending receipts

## Later phases

- [ ] OpenAI structured extraction, validation and categorization
- [ ] Review and correction, transaction confirmation and management
- [ ] Search, filters and Chart.js analytics
- [ ] Budgets
- [ ] Natural-language expense assistant with a validated query layer
- [ ] Deployment: systemd, Nginx, HTTPS, backups

## Known limitations

- No password reset or email verification yet (no email support is specified so far).
- No rate limiting on login and registration yet.
- The time zone field accepts any IANA zone name but only suggests common ones.
- Uploaded receipts stay in the Uploaded (pending) status until OCR arrives in Phase 3.
- One file per upload; bulk upload is a Phase 9 idea.
- PDFs are not previewed in the page (download only), and images have no thumbnails in the list.
- HEIC/HEIF photos (common on iPhones) are not accepted; users must export them as JPEG.
- Duplicate uploads are allowed; the stored SHA-256 makes duplicate detection possible later.
- No per-user storage quota or upload rate limit yet.
- Files whose database record is deleted while the file cannot be removed are only logged, not retried.
