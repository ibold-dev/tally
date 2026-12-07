-- migrate:no-transaction
-- 0003_ledger_unique.sql
--
-- Also builds the invoice-lines index that 0002 used to create inside the
-- deploy. Both are CONCURRENTLY, so both must run outside a transaction.
--
-- At most one debit and one credit per invoice, per account.
--
-- This is the database half of invariant 1: even if the application layer loses
-- an idempotency key, a retried payment cannot post the same ledger pair twice.
-- The predicate keeps the index off rows that are not tied to an invoice.
--
-- CONCURRENTLY so the ledger stays writable while the index builds; the ledger
-- is on the payment path and takes writes all day.

CREATE UNIQUE INDEX CONCURRENTLY ux_ledger_entries_invoice_account
    ON ledger_entries (tenant_id, invoice_id, account) WHERE invoice_id IS NOT NULL;

CREATE INDEX CONCURRENTLY invoice_lines_invoice_id_idx
    ON invoice_lines (invoice_id);
