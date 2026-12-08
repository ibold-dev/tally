-- tools/backfill_invoice_totals.sql
--
-- Batched, resumable backfill for invoices.total_cents.
-- Run with: psql "$DATABASE_URL" -f tools/backfill_invoice_totals.sql
-- Each batch commits and records the last id, so a restart resumes.

CREATE TABLE IF NOT EXISTS backfill_progress (
                                                 name text PRIMARY KEY,
                                                 last_id uuid NOT NULL
);

INSERT INTO backfill_progress (name, last_id)
VALUES ('invoice_totals', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

CREATE OR REPLACE PROCEDURE backfill_invoice_totals(batch_size int DEFAULT 5000)
    LANGUAGE plpgsql AS $$
DECLARE
    last uuid;
    new_last uuid;
    n int;
BEGIN
    SELECT last_id INTO last FROM backfill_progress WHERE name = 'invoice_totals';
    LOOP
        WITH picked AS (
            SELECT id FROM invoices WHERE id > last ORDER BY id LIMIT batch_size
        ), updated AS (
            UPDATE invoices i
                SET total_cents = COALESCE((
                                               SELECT sum(l.amount_cents) FROM invoice_lines l WHERE l.invoice_id = i.id
                                           ), 0)
                FROM picked p WHERE i.id = p.id
                RETURNING i.id
        )
        SELECT count(*), max(id::text)::uuid INTO n, new_last FROM updated;
        EXIT WHEN n = 0;
        last := new_last;
        UPDATE backfill_progress SET last_id = last WHERE name = 'invoice_totals';
        COMMIT;
        RAISE NOTICE 'batched % through %', n, last;
    END LOOP;
END;
$$;

CALL backfill_invoice_totals();
