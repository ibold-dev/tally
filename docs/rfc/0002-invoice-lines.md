# RFC 0002 — invoice lines, foreign key and total backfill

- Status: draft, needs review
- Author: platform
- Reviewers: anyone who will be on call Friday
- Deadline: backfill must be done before Friday

## Summary

`migrations/0002_add_invoice_lines.sql` adds the foreign key 0001 deferred,
denormalises `invoices.total_cents`, and backfills it from `invoice_lines`. The
file as written will work on a laptop and is not safe on production. This is the
review brief: what we are trying to do, why the draft is wrong, and what to ship
instead.

## Constraints

1. One host: 2 vCPU, 4 GB RAM, one Postgres instance with the API on the same
   box. There is no replica to fail over to and no maintenance window where
   nobody notices.
2. No checkout downtime. Creating an invoice, adding a line and recording a
   payment all have to keep working while this runs.
3. A 15-minute deploy window. If the migration is still running at minute 15, we
   abort, and an aborted migration in this runner means the transaction rolls
   back and we try again tomorrow.
4. The backfill must be finished before Friday.

## What the draft does

```sql
ALTER TABLE invoices ADD COLUMN total_cents bigint NOT NULL DEFAULT 0;
ALTER TABLE invoice_lines ADD CONSTRAINT invoice_lines_invoice_id_fkey
  FOREIGN KEY (invoice_id) REFERENCES invoices(id);
CREATE INDEX invoice_lines_invoice_id_idx ON invoice_lines (invoice_id);
UPDATE invoices i SET total_cents = COALESCE(
  (SELECT SUM(l.amount_cents) FROM invoice_lines l WHERE l.invoice_id = i.id), 0);
ALTER TABLE invoices ALTER COLUMN total_cents SET NOT NULL;
```

The header says "safe, non-blocking, online". Three of the five statements are
not.

## Problems

1. **The foreign key validates under `ACCESS EXCLUSIVE`.** Adding a FK without
   `NOT VALID` makes Postgres scan every existing row of `invoice_lines` — 8M of
   them — while holding a lock that blocks reads and writes on both tables. That
   is a checkout outage, not a few seconds. `NOT VALID` defers the scan to a
   separate `VALIDATE CONSTRAINT`, which takes `SHARE UPDATE EXCLUSIVE` and lets
   traffic through.
2. **The backfill is one statement in one transaction.** It reads 8M lines and
   rewrites 2M invoices in a single transaction. That produces one enormous WAL
   burst on a 4 GB box, holds row locks on every invoice for the duration, and
   bloats the table because every row is versioned. There is no way to pause it,
   resume it, or see how far it got.
3. **The index build blocks writes.** `CREATE INDEX` without `CONCURRENTLY` takes
   a `SHARE` lock on `invoice_lines`: reads continue, inserts do not. Adding a
   line during the build waits, and the API request times out.
4. **There is no ordering between the backfill and new writes.** A line inserted
   after the `UPDATE` starts but before it commits can be missed or counted
   twice, depending on the snapshot. `total_cents` can end up wrong, which is
   exactly invariant 3.
5. **`SET NOT NULL` is redundant.** The column was created `NOT NULL DEFAULT 0`
   three statements earlier. Harmless, but it signals that nobody read the file
   end to end.

## Options

**A. Ship the draft as-is.** Fastest to write, fails constraints 2 and 3.
Rejected.

**B. Split into expand / backfill / validate.** Recommended.

1. Expand, in one short transaction:
   - `ADD COLUMN total_cents bigint NOT NULL DEFAULT 0` (metadata-only on PG 11+).
   - `ADD CONSTRAINT ... FOREIGN KEY ... NOT VALID` — no scan.
   - `CREATE INDEX CONCURRENTLY` in its own migration file, run outside a
     transaction (this is also the 0003 problem: the runner has to learn to do
     this).
2. Backfill in batches of 10k invoices, each batch its own transaction, keyed by
   `id` so it is resumable and can be paused between batches. Log progress. Run
   it from a job, not from the deploy.
3. `VALIDATE CONSTRAINT` once the backfill is done, then add the trigger or the
   write-path invariant that keeps `total_cents` correct going forward.
4. Only after both: the deploy that starts reading `total_cents` instead of
   summing lines.

**C. Shadow column with dual writes.** Correct and zero-downtime, but it needs a
deploy that writes both totals, a backfill, then a second deploy that reads the
new column. Three deploys inside a 15-minute window on one host, with a Friday
deadline. Too much sequencing for the time we have. Rejected for this week; it
is the right shape if we ever need to change the total's definition.

## Recommended rollout

| Step | What | Window | Abort if |
| --- | --- | --- | --- |
| 1 | expand migration (column, FK `NOT VALID`) | < 1s | anything blocks |
| 2 | `CREATE INDEX CONCURRENTLY` out of band | 2–4 min | index invalid |
| 3 | batched backfill job, 10k/batch | 10–20 min | a batch fails twice |
| 4 | `VALIDATE CONSTRAINT` | < 1 min | lock wait > 30s |
| 5 | deploy that reads `total_cents` | normal deploy | — |

Step 3 is the only one that can overrun the 15-minute window, which is why it
runs as its own job rather than inside the deploy. If it overruns, it pauses; the
API keeps working because nothing reads `total_cents` yet.

## Open questions

1. Do we trust `invoice_lines.amount_cents` to already equal
   `quantity * unit_amount_cents`? If not, the backfill should compute it, and
   that is a data-quality conversation before the backfill, not after.
2. What is the acceptable staleness for `total_cents` during step 3? Today the
   API recomputes on line insert, so a total can be correct for new invoices and
   stale for old ones until the batch reaches them.
3. Who owns the batched backfill job? It needs a place to run, a way to resume,
   and an alert if it stalls.
4. Does the ledger unique index in 0003 belong in this RFC? It touches the same
   deploy window and it cannot run under the current runner.

## Review asks

- Confirm the FK must be `NOT VALID` (I believe it must).
- Confirm batching by `id` range is acceptable versus `ctid`-based chunking.
- Confirm we are willing to ship step 5 separately, after the backfill is
  verified, rather than in the same deploy.
