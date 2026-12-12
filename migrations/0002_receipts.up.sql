-- Phase 2: uploaded receipt files and their processing status.

-- ---------------------------------------------------------------------------
-- receipts
-- File contents live on the local filesystem under RECEIPT_STORAGE_PATH.
-- storage_key is a server-generated relative path ("<user id>/<random hex>");
-- the client's file name is kept only as display metadata.
-- ---------------------------------------------------------------------------
CREATE TABLE receipts (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id           BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    original_filename TEXT        NOT NULL,
    storage_key       TEXT        NOT NULL,
    file_type         TEXT        NOT NULL,
    content_type      TEXT        NOT NULL,
    size_bytes        BIGINT      NOT NULL,
    checksum_sha256   TEXT        NOT NULL,
    -- Processing lifecycle. Uploads start as pending; OCR and extraction
    -- (later phases) move a receipt through processing to awaiting_review,
    -- and the user's confirmation makes it confirmed. failed records why in
    -- status_message.
    status            TEXT        NOT NULL DEFAULT 'pending',
    status_message    TEXT        NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT receipts_filename_check  CHECK (length(original_filename) BETWEEN 1 AND 255),
    CONSTRAINT receipts_storage_check   CHECK (storage_key ~ '^[1-9][0-9]*/[0-9a-f]{32}$'),
    CONSTRAINT receipts_file_type_check CHECK (file_type IN ('jpeg', 'png', 'webp', 'pdf')),
    CONSTRAINT receipts_size_check      CHECK (size_bytes > 0),
    CONSTRAINT receipts_checksum_check  CHECK (checksum_sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT receipts_status_check    CHECK (status IN ('pending', 'processing', 'awaiting_review', 'confirmed', 'failed')),
    CONSTRAINT receipts_message_check   CHECK (length(status_message) <= 1000)
);

CREATE UNIQUE INDEX receipts_storage_key_key ON receipts (storage_key);
-- Listing a user's receipts newest first, optionally filtered by status.
CREATE INDEX receipts_user_created_idx ON receipts (user_id, created_at DESC, id DESC);
CREATE INDEX receipts_user_status_idx ON receipts (user_id, status, created_at DESC);
-- Small partial index for the processing queue introduced with OCR.
CREATE INDEX receipts_queue_idx ON receipts (created_at) WHERE status IN ('pending', 'processing');

CREATE TRIGGER receipts_set_updated_at
    BEFORE UPDATE ON receipts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
