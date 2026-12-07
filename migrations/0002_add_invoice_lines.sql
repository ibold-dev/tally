-- 0002_add_invoice_lines.sql
--
-- Expand only. The column and the foreign key; nothing that scans or writes
-- the whole table inside the deploy.
--
-- NOT VALID adds the constraint without checking the existing rows; 0004
-- validates it after the backfill has filled the new column.

ALTER TABLE invoices
    ADD COLUMN total_cents bigint NOT NULL DEFAULT 0;

ALTER TABLE invoice_lines
    ADD CONSTRAINT invoice_lines_invoice_id_fkey
        FOREIGN KEY (invoice_id) REFERENCES invoices(id) NOT VALID;
