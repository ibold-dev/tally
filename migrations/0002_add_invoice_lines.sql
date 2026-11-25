-- 0002_add_invoice_lines.sql
--
-- Safe, non-blocking, online migration.
--
-- Adds the foreign key that 0001 deliberately deferred, denormalises the
-- invoice total onto invoices for the invoice list view, and backfills that
-- total from the lines. Every statement is additive, nothing is dropped, and
-- the runner wraps the whole file in one transaction, so a partial apply cannot
-- happen.
--
-- Estimated runtime on production: a few seconds.

ALTER TABLE invoices ADD COLUMN total_cents bigint NOT NULL DEFAULT 0;

ALTER TABLE invoice_lines ADD CONSTRAINT invoice_lines_invoice_id_fkey
  FOREIGN KEY (invoice_id) REFERENCES invoices(id);

CREATE INDEX invoice_lines_invoice_id_idx ON invoice_lines (invoice_id);

UPDATE invoices i SET total_cents = COALESCE(
  (SELECT SUM(l.amount_cents) FROM invoice_lines l WHERE l.invoice_id = i.id), 0);

ALTER TABLE invoices ALTER COLUMN total_cents SET NOT NULL;
