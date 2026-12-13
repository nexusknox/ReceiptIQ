# ReceiptIQ

ReceiptIQ is an AI-assisted receipt and expense manager. You upload a receipt,
ReceiptIQ extracts the merchant, date, amounts and items, and you review and
correct the result before it becomes a confirmed expense record.

This repository currently contains **Phase 1 (foundation)**, **Phase 2
(receipt upload and management)** and **Phase 3 (OCR and text extraction)**:
accounts, sessions, the database layer, the responsive web shell,
uploading, listing, viewing and deleting receipt files, and background
extraction of each receipt's text with Tesseract OCR and a PDF text reader.
AI extraction comes in later phases (see [TODO.md](TODO.md)).

## Stack

- Go (standard library `net/http`, `html/template`, `database/sql`, `log/slog`)
- PostgreSQL (via the `pgx` driver)
- Server-rendered HTML with Bootstrap 5 loaded from a CDN with SRI hashes, plus
  a little vanilla JavaScript
- bcrypt password hashing (`golang.org/x/crypto`)
- Tesseract OCR, run as an external program; pure-Go PDF reading
  (`github.com/ledongthuc/pdf`) and image decoding (`golang.org/x/image`)

Everything runs directly on the host. There is no Docker.

## Project layout

```
cmd/server           web server entry point
cmd/migrate          migration command (up | down | status)
internal/config      environment configuration and .env loading
internal/database    connection pool, migration runner, schema check
internal/models      domain types
internal/repository  PostgreSQL data access (parameterized queries only)
internal/service     business logic: registration, login, sessions, account settings, receipts, processing
internal/storage     local filesystem storage for uploaded receipt files
internal/ocr         Tesseract runner and image preparation for OCR
internal/extract     receipt text extraction: OCR for images, PDF text layer, OCR fallback for scans
internal/filetype    receipt file type detection by content, file name cleaning
internal/auth        password hashing, session tokens, CSRF token signing
internal/middleware  sessions, CSRF, security headers, logging, recovery
internal/handlers    HTTP handlers and routes
internal/render      template rendering (dates shown in the user's time zone)
internal/jobs        background jobs (session cleanup, receipt processing workers, stale run recovery)
internal/validation  input validation helpers
migrations           versioned SQL migrations (embedded in the binaries)
web                  templates and static assets (embedded)
```

## Requirements

- Go 1.25 or newer
- PostgreSQL 14 or newer, installed and running on your machine
- Tesseract OCR 4 or newer (5.x recommended) with the language data for
  `OCR_LANGUAGE`; see [Installing Tesseract](#installing-tesseract). The
  server also starts without it: text PDFs are still processed, and image
  receipts fail with a message asking to install Tesseract and retry.

## Setup

1. Create a database user and database:

   ```sh
   psql -U postgres -c "CREATE ROLE receiptiq LOGIN PASSWORD 'receiptiq'"
   psql -U postgres -c "CREATE DATABASE receiptiq OWNER receiptiq"
   ```

2. Create your local configuration:

   ```sh
   cp .env.example .env
   ```

   Edit `.env`:
   - Set `DATABASE_URL`, for example
     `postgres://receiptiq:receiptiq@localhost:5432/receiptiq?sslmode=disable`.
   - Set `SESSION_SECRET` to a random value of at least 32 characters, for
     example the output of `openssl rand -hex 32`. The server refuses the
     placeholder value.

   Real environment variables always take precedence over `.env`.

3. Apply the migrations:

   ```sh
   go run ./cmd/migrate up
   ```

4. Start the server:

   ```sh
   go run ./cmd/server
   ```

   Open http://localhost:8080. The server refuses to start while migrations are
   pending.

## Migrations

```sh
go run ./cmd/migrate status   # list migrations and when they were applied
go run ./cmd/migrate up       # apply all pending migrations
go run ./cmd/migrate down     # roll back the most recent migration
```

Migrations are plain SQL files in `migrations/` named `NNNN_name.up.sql` and
`NNNN_name.down.sql`. Each runs in its own transaction. Applied migrations are
checksummed, so editing one after it has run is reported as an error. A
PostgreSQL advisory lock prevents two migration runs at the same time.

## Configuration

All settings are environment variables. `.env.example` lists every one with
its default value. Only `DATABASE_URL` and `SESSION_SECRET` are required.

| Variable | Default | Used from |
|---|---|---|
| `APP_ENV`, `APP_PORT`, `APP_BASE_URL`, `LOG_LEVEL` | development, 8080, http://localhost:8080, info | Phase 1 |
| `DATABASE_URL`, `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS` | required, 25, 5 | Phase 1 |
| `SESSION_SECRET`, `SESSION_COOKIE_NAME`, `SESSION_DURATION`, `SESSION_CLEANUP_INTERVAL` | required, receiptiq_session, 168h, 1h | Phase 1 |
| `RECEIPT_STORAGE_PATH`, `MAX_UPLOAD_SIZE_MB` | ./data/receipts, 15 | Phase 2 |
| `TESSERACT_PATH`, `OCR_LANGUAGE`, `OCR_TIMEOUT` | tesseract on PATH, eng, 1m | Phase 3 |
| `MAX_PROCESSING_RETRIES`, `PROCESSING_WORKERS`, `PROCESSING_TIMEOUT`, `PROCESSING_POLL_INTERVAL` | 3, 2, 5m, 10s | Phase 3 |
| `OPENAI_API_KEY`, `OPENAI_MODEL` | empty | Phase 4 |

Later-phase settings are already read and validated, but nothing uses them
yet. The OpenAI key is only ever used on the server.

## Receipts

Signed-in users can upload receipts under **Receipts**:

- Supported files: JPEG, PNG and WebP images and PDF documents, up to
  `MAX_UPLOAD_SIZE_MB` (15 MB by default). One file per upload.
- The type is decided from the file's content (magic bytes), not from the
  name or the browser's Content-Type. A file name extension, if present, must
  be a supported one and agree with the content. Images must have a readable
  header and at most 80 megapixels (20,000 pixels per side).
- Files are stored under `RECEIPT_STORAGE_PATH` as
  `<user id>/<32 random hex characters>`. The client's file name is only kept
  (cleaned) as display metadata and never used as a path; storage keys are
  validated before every file access, so path traversal is not possible. A
  SHA-256 checksum is recorded for each file.
- The receipt list is paginated (20 per page) and can be filtered by status
  and searched by file name. The dashboard shows recent receipts and a count
  per status.
- The detail page previews images inline. PDFs are offered as a download.
  Files are served with the type determined at upload, `nosniff`, a
  sandboxing Content-Security-Policy and `Cache-Control: private, no-store`.
- Deleting a receipt removes its database record and the stored file.
- Every receipt query is scoped to the signed-in user. Another user's receipt
  returns 404, exactly like one that does not exist.

Receipt statuses: **Uploaded** (`pending`, waiting for processing),
**Processing**, **Text extracted** (`text_extracted`), **Awaiting review**,
**Confirmed** and **Failed**. Phase 3 moves uploads through Processing to
Text extracted or Failed; AI extraction (Phase 4) will move receipts on from
Text extracted to Awaiting review.

Uploads larger than the limit are rejected with a "file too large" message
(HTTP 413). The server's read timeout is two minutes to allow large uploads on
slow connections; behind Nginx, set `client_max_body_size` a little above
`MAX_UPLOAD_SIZE_MB`.

Back up `RECEIPT_STORAGE_PATH` together with the database: the database holds
only metadata, the original files live on disk.

## Text extraction (OCR)

Every upload is queued for text extraction, which runs in background
workers inside the server process (`PROCESSING_WORKERS`, default 2), never in
the web request. New uploads and retries wake the workers at once; idle
workers also check the queue every `PROCESSING_POLL_INTERVAL`.

- **Images** (JPEG, PNG, WebP) are prepared in Go and read with Tesseract.
  Preparation applies the photo's EXIF orientation, converts to grayscale on
  a white background, scales small images up (Tesseract wants text roughly
  20-30 pixels high) and very large ones down, and hands Tesseract a PNG, so
  OCR does not depend on Tesseract's own WebP/JPEG support. Tesseract runs
  with page segmentation mode 4 (a single column of text of variable sizes),
  which suits receipts. If the result is weak (fewer than 3 words or a mean
  confidence below 50%), the image is also tried rotated by 90, 270 and 180
  degrees and the best result is kept, which handles sideways photos.
- **PDFs** are read from their text layer. A page with fewer than 20
  letters or digits is treated as scanned: the images embedded in it (JPEG,
  or Flate-compressed gray/RGB/CMYK/1-bit pixels, including PNG predictors)
  are extracted and OCR'd. Pages may mix both methods.
- Tesseract is run as a separate program with an argument list (no shell),
  a per-run timeout (`OCR_TIMEOUT`), bounded output, one thread per run and
  the image in a private temporary file that is removed afterwards. Its error
  output goes to the server log only.
- The extracted text is normalized (Unicode NFC, whitespace cleaned up) and
  stored in the `receipt_texts` table together with the method (`pdf_text`,
  `ocr` or `mixed`), per-page character ranges, Tesseract's mean word
  confidence, the OCR language, a note about unreadable pages and the time
  taken. It is shown on the receipt page (escaped), with a warning when the
  OCR confidence is below 60%.
- The receipt page polls `/receipts/{id}/status` (JSON) while a receipt is
  queued or processing and reloads when the status changes.

### Failures and retries

- Problems that will not go away by themselves (Tesseract or its language
  data missing, unreadable or damaged files, password-protected PDFs, no text
  found, OCR timeouts) fail the receipt at once with a message that says what
  to do. The technical details are logged and kept in an internal
  `processing_error` column, never shown to users.
- Temporary problems (database errors, Tesseract failing to start) are retried
  automatically up to `MAX_PROCESSING_RETRIES` times with an exponential
  back-off (30 s, 1 min, 2 min, ... up to 15 min); after that the receipt
  fails.
- Failed receipts have a **Retry** button, which queues them again with a
  fresh retry budget. For example, after installing Tesseract, Retry the
  receipts that failed for lack of it (no restart needed if it was installed
  at `TESSERACT_PATH` or in the default location).
- `PROCESSING_TIMEOUT` bounds the whole processing of one receipt. Receipts
  left in Processing by a stopped server are put back in the queue at the next
  start (or failed if they keep being interrupted).
- Deleting or retrying a receipt while it is being processed is safe: the
  stale result is discarded.

### Limits

- PDFs: the first 20 pages are read, and at most 10 scanned pages are OCR'd;
  per page, up to 2 embedded images at least 200 pixels on each side.
- Up to 100,000 characters of text are kept per receipt.
- Scanned PDF pages stored as CCITT fax, JBIG2 or JPEG 2000 images (common
  for black-and-white office scanners), inline images and text drawn as
  vector outlines cannot be read; such pages are reported as unreadable.
  Exporting the scan as JPEG/PNG or a PDF with JPEG images works.

## Installing Tesseract

Install Tesseract on the host (no Docker). ReceiptIQ looks for it at
`TESSERACT_PATH`, then on `PATH`, then in the usual install location
(`C:\Program Files\Tesseract-OCR\tesseract.exe` on Windows;
`/usr/bin`, `/usr/local/bin` or `/opt/homebrew/bin` elsewhere). The server logs
at startup whether Tesseract was found, its version, and any missing language
data.

**Windows.** Install the 64-bit build from the
[UB Mannheim installer](https://github.com/UB-Mannheim/tesseract/wiki), or
with `winget install UB-Mannheim.TesseractOCR`. During installation, open
*Additional language data* to add languages beyond English. Then either add
`C:\Program Files\Tesseract-OCR` to `PATH` or set:

```env
TESSERACT_PATH=C:\Program Files\Tesseract-OCR\tesseract.exe
```

**macOS.** `brew install tesseract` (English and a few others);
`brew install tesseract-lang` adds all other languages.

**Debian/Ubuntu.** `sudo apt install tesseract-ocr` (includes English);
add languages with packages such as `tesseract-ocr-swa` (Swahili) or
`tesseract-ocr-fra`. Fedora/RHEL: `sudo dnf install tesseract
tesseract-langpack-eng`.

**Languages.** `OCR_LANGUAGE` takes Tesseract language codes joined with
`+`, e.g. `eng+swa`; every listed language must be installed. Check with
`tesseract --list-langs`. Language data can also be downloaded from
[tessdata](https://github.com/tesseract-ocr/tessdata) (or `tessdata_best` /
`tessdata_fast`) into Tesseract's `tessdata` folder.

Check the installation with `tesseract --version`.

## Time zones

Each user has a display time zone. At registration the browser's zone is
detected automatically (UTC if it cannot be detected), and users can change
it under **Settings**. Timestamps are stored in UTC and converted only for
display. The IANA time zone database is embedded in the binary, so this also
works on Windows.

## Tests

```sh
go test ./...
```

The repository and migration integration tests need a real PostgreSQL
database. The test helper drops and recreates the `public` schema, so the
tests refuse to run unless the database name contains `test`:

```sh
psql -U postgres -c "CREATE DATABASE receiptiq_test OWNER receiptiq"
RECEIPTIQ_TEST_DATABASE_URL="postgres://receiptiq:receiptiq@localhost:5432/receiptiq_test?sslmode=disable" \
  go test -p 1 ./...
```

These tests are skipped when the variable is unset.

The OCR tests do not need Tesseract: they run the test binary itself as a
fake `tesseract` to exercise arguments, exit codes, timeouts and output
limits. One optional test runs real OCR on a rendered receipt image; enable
it when Tesseract is installed:

```sh
RECEIPTIQ_TESSERACT_TEST=1 go test -run RealTesseract -v ./internal/ocr
```

## Security notes

- Passwords are hashed with bcrypt (cost 12). Passwords over bcrypt's 72-byte
  limit are rejected rather than silently truncated.
- Session tokens are 256-bit random values, and only their SHA-256 hash is
  stored. Session cookies are `HttpOnly` and `SameSite=Lax`, and `Secure` when
  `APP_ENV=production`.
- Login creates a fresh session and discards any existing one. Changing your
  password signs out all other sessions. Expired sessions are rejected and
  cleaned up by a background job.
- Uploaded files are validated by content, stored under random names outside
  the web root, and served only to their owner with a server-determined
  Content-Type, `X-Content-Type-Options: nosniff` and a sandboxing CSP.
- Every POST request is protected by a signed double-submit CSRF token: an
  HMAC of a random cookie, keyed from `SESSION_SECRET`. The CSRF cookie rotates
  on login and logout. Multipart upload bodies are size-limited while the
  token is read, and temporary upload files are removed after each request.
- Responses carry a Content-Security-Policy and other security headers.
- Uploaded files are treated as untrusted during extraction: image sizes are
  checked before decoding, PDF content and image streams are decompressed
  only up to fixed limits, panics in the PDF parser are contained, and
  Tesseract runs without a shell, with a timeout and bounded output.
- Login failures return a generic message, and their timing does not reveal
  whether an account exists.
