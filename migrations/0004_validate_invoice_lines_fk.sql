-- 0004_validate_invoice_lines_fk.sql
--
-- Validate after the backfill. SHARE UPDATE EXCLUSIVE, not ACCESS EXCLUSIVE:
-- it does not block reads or writes.

ALTER TABLE invoice_lines
    VALIDATE CONSTRAINT invoice_lines_invoice_id_fkey;
