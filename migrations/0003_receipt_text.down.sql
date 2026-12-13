DROP TABLE IF EXISTS receipt_texts;
ALTER TABLE receipts DROP CONSTRAINT IF EXISTS receipts_id_user_key;

DROP INDEX IF EXISTS receipts_processing_idx;
DROP INDEX IF EXISTS receipts_queue_idx;
CREATE INDEX receipts_queue_idx ON receipts (created_at) WHERE status IN ('pending', 'processing');

-- Receipts whose text was extracted go back to the queue.
UPDATE receipts SET status = 'pending' WHERE status = 'text_extracted';
ALTER TABLE receipts
    DROP CONSTRAINT receipts_status_check,
    DROP COLUMN processing_error,
    DROP COLUMN next_attempt_at,
    DROP COLUMN processing_started_at,
    DROP COLUMN processing_attempts;
ALTER TABLE receipts
    ADD CONSTRAINT receipts_status_check CHECK (status IN ('pending', 'processing', 'awaiting_review', 'confirmed', 'failed'));
