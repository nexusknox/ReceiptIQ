-- Phase 3: OCR and text extraction.

-- ---------------------------------------------------------------------------
-- receipts: processing queue bookkeeping
-- The receipts table doubles as the processing queue. Workers claim pending
-- rows with FOR UPDATE SKIP LOCKED. Successful text extraction moves a
-- receipt to text_extracted, where AI extraction (Phase 4) will pick it up
-- and move it on to awaiting_review.
-- ---------------------------------------------------------------------------
ALTER TABLE receipts DROP CONSTRAINT receipts_status_check;
ALTER TABLE receipts
    ADD CONSTRAINT receipts_status_check CHECK (status IN
        ('pending', 'processing', 'text_extracted', 'awaiting_review', 'confirmed', 'failed')),
    -- Claims since the last upload or manual retry. Temporary failures are
    -- retried until MAX_PROCESSING_RETRIES is used up.
    ADD COLUMN processing_attempts   INT NOT NULL DEFAULT 0,
    -- When the current run started; used to recover receipts left in
    -- 'processing' by a stopped server.
    ADD COLUMN processing_started_at TIMESTAMPTZ,
    -- Back-off: a requeued receipt is not claimed again before this time.
    ADD COLUMN next_attempt_at       TIMESTAMPTZ,
    -- Internal description of the last failure, for troubleshooting. Never
    -- shown to users (status_message holds the user-facing text).
    ADD COLUMN processing_error      TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT receipts_attempts_check CHECK (processing_attempts >= 0),
    ADD CONSTRAINT receipts_error_check    CHECK (length(processing_error) <= 2000);

DROP INDEX receipts_queue_idx;
CREATE INDEX receipts_queue_idx ON receipts (created_at, id) WHERE status = 'pending';
CREATE INDEX receipts_processing_idx ON receipts (processing_started_at) WHERE status = 'processing';

-- Lets tables that copy user_id for owner-scoped queries reference a
-- receipt and its owner together, so the copy can never disagree.
ALTER TABLE receipts ADD CONSTRAINT receipts_id_user_key UNIQUE (id, user_id);

-- ---------------------------------------------------------------------------
-- receipt_texts
-- The text extracted from a receipt, kept for AI extraction, debugging and
-- reprocessing. One row per receipt; reprocessing replaces it.
-- ---------------------------------------------------------------------------
CREATE TABLE receipt_texts (
    receipt_id   BIGINT      PRIMARY KEY,
    user_id      BIGINT      NOT NULL,
    -- pdf_text: selectable PDF text; ocr: Tesseract; mixed: both (a PDF
    -- with some scanned pages).
    method       TEXT        NOT NULL,
    -- Normalized text of all pages, pages separated by a blank line.
    content      TEXT        NOT NULL,
    char_count   INT         NOT NULL,
    page_count   INT         NOT NULL,
    -- Per page: number, method, OCR confidence and the page's [start, end)
    -- character offsets in content.
    pages        JSONB       NOT NULL DEFAULT '[]',
    -- Mean Tesseract word confidence (0-100) over OCR'd text; NULL when no
    -- OCR was used.
    confidence   NUMERIC(5,2),
    ocr_language TEXT        NOT NULL DEFAULT '',
    -- A user-facing note such as "some pages could not be read".
    notice       TEXT        NOT NULL DEFAULT '',
    duration_ms  INT         NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),

    FOREIGN KEY (receipt_id, user_id) REFERENCES receipts (id, user_id) ON DELETE CASCADE,
    CONSTRAINT receipt_texts_method_check     CHECK (method IN ('pdf_text', 'ocr', 'mixed')),
    CONSTRAINT receipt_texts_content_check    CHECK (length(content) > 0),
    CONSTRAINT receipt_texts_chars_check      CHECK (char_count > 0),
    CONSTRAINT receipt_texts_pages_check      CHECK (page_count >= 1),
    CONSTRAINT receipt_texts_pages_json_check CHECK (jsonb_typeof(pages) = 'array'),
    CONSTRAINT receipt_texts_confidence_check CHECK (confidence IS NULL OR confidence BETWEEN 0 AND 100),
    CONSTRAINT receipt_texts_notice_check     CHECK (length(notice) <= 1000),
    CONSTRAINT receipt_texts_duration_check   CHECK (duration_ms >= 0)
);

CREATE INDEX receipt_texts_user_idx ON receipt_texts (user_id);
