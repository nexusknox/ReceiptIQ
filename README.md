# ReceiptIQ

ReceiptIQ is an AI-assisted receipt and expense manager. You upload a receipt,
ReceiptIQ extracts the merchant, date, amounts and items, and you review and
correct the result before it becomes a confirmed expense record.

This repository currently contains **Phase 1: the foundation**. It covers
accounts, sessions, the database layer and the responsive web shell. Receipt
uploads, OCR and AI extraction come in later phases (see [TODO.md](TODO.md)).

## Stack

- Go (standard library `net/http`, `html/template`, `database/sql`, `log/slog`)
- PostgreSQL (via the `pgx` driver)
- Server-rendered HTML with Bootstrap 5 loaded from a CDN with SRI hashes, plus
  a little vanilla JavaScript
- bcrypt password hashing (`golang.org/x/crypto`)

Everything runs directly on the host. There is no Docker.

## Project layout

```
cmd/server           web server entry point
cmd/migrate          migration command (up | down | status)
internal/config      environment configuration and .env loading
internal/database    connection pool, migration runner, schema check
internal/models      domain types
internal/repository  PostgreSQL data access (parameterized queries only)
internal/service     business logic: registration, login, sessions, account settings
internal/auth        password hashing, session tokens, CSRF token signing
internal/middleware  sessions, CSRF, security headers, logging, recovery
internal/handlers    HTTP handlers and routes
internal/render      template rendering (dates shown in the user's time zone)
internal/jobs        background jobs (expired session cleanup)
internal/validation  input validation helpers
migrations           versioned SQL migrations (embedded in the binaries)
web                  templates and static assets (embedded)
```

## Requirements

- Go 1.25 or newer
- PostgreSQL 14 or newer, installed and running on your machine
- Tesseract OCR is needed from Phase 3; it is not used yet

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
its default value. Phase 1 requires only `DATABASE_URL` and `SESSION_SECRET`.

| Variable | Default | Used from |
|---|---|---|
| `APP_ENV`, `APP_PORT`, `APP_BASE_URL`, `LOG_LEVEL` | development, 8080, http://localhost:8080, info | Phase 1 |
| `DATABASE_URL`, `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS` | required, 25, 5 | Phase 1 |
| `SESSION_SECRET`, `SESSION_COOKIE_NAME`, `SESSION_DURATION`, `SESSION_CLEANUP_INTERVAL` | required, receiptiq_session, 168h, 1h | Phase 1 |
| `RECEIPT_STORAGE_PATH`, `MAX_UPLOAD_SIZE_MB` | ./data/receipts, 15 | Phase 2 |
| `TESSERACT_PATH`, `OCR_LANGUAGE`, `MAX_PROCESSING_RETRIES` | tesseract on PATH, eng, 3 | Phase 3 |
| `OPENAI_API_KEY`, `OPENAI_MODEL` | empty | Phase 4 |

Later-phase settings are already read and validated, but nothing uses them
yet. The OpenAI key is only ever used on the server.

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

## Security notes

- Passwords are hashed with bcrypt (cost 12). Passwords over bcrypt's 72-byte
  limit are rejected rather than silently truncated.
- Session tokens are 256-bit random values, and only their SHA-256 hash is
  stored. Session cookies are `HttpOnly` and `SameSite=Lax`, and `Secure` when
  `APP_ENV=production`.
- Login creates a fresh session and discards any existing one. Changing your
  password signs out all other sessions. Expired sessions are rejected and
  cleaned up by a background job.
- Every POST request is protected by a signed double-submit CSRF token: an
  HMAC of a random cookie, keyed from `SESSION_SECRET`. The CSRF cookie rotates
  on login and logout.
- Responses carry a Content-Security-Policy and other security headers.
- Login failures return a generic message, and their timing does not reveal
  whether an account exists.
