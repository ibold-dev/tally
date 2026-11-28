# RFC 0002 — invoice lines, foreign key and total backfill

- Status: draft, needs review
- Author: platform
- Reviewers: anyone who will be on call Friday
- Deadline: backfill must be done before Friday

## Summary

`migrations/0002_add_invoice_lines.sql` closes the foreign key that 0001
deferred, denormalises `invoices.total_cents` so the invoice list does not
recompute a sum per row, and backfills that total from `invoice_lines`.

The file is written and needs review before it runs against a database that has
real rows in it. This document records the constraints the review has to satisfy
and the questions we need answered. It deliberately does not propose a solution.

## Constraints

1. **One host.** 2 vCPU, 4 GB RAM, one Postgres instance, the API on the same
   box. There is no replica to fail over to and no maintenance window where
   nobody notices.
2. **No checkout downtime.** Creating an invoice, adding a line and recording a
   payment all have to keep working while this runs.
3. **A 15-minute deploy window.** If the migration is still running at minute
   15 we abort. An aborted migration in this runner means the transaction rolls
   back and we try again tomorrow.
4. **The backfill must be finished before Friday.**
5. **The runner is ours.** `internal/migrations` is hand-written and small. If
   it cannot express a step this migration needs, that is in scope for this
   review rather than a reason to work around it.

## Volume

Production-shaped data today: 50 tenants, 200k customers, 2M invoices and 8M
invoice lines over 18 months. `tools/seed.sql` builds the same shape locally.

## Review asks

1. Is this file safe to run against a table with 8M rows while checkout is live?
2. What is the correct order for the steps, and which of them belong in the
   deploy at all?
3. Invariant 3 says an invoice total always equals the sum of its lines. What
   keeps that true for writes that land while the backfill is running?
