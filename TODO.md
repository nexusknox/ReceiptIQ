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

## Phase 2: Receipt upload and management (waiting for approval)

- [ ] Upload JPEG, PNG, WebP and PDF receipts with a configurable size limit
- [ ] File validation by content, unique storage names, path traversal protection
- [ ] Receipt metadata, listing, details and deletion (owner-only access)
- [ ] Processing status

## Later phases

- [ ] Tesseract OCR, PDF text extraction, OCR fallback for scanned PDFs, retries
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
