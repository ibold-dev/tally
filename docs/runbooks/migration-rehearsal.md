# Migration rehearsal — invoice lines

Measured on the rehearsal database during the take: 500,000 invoices,
2,000,000 invoice lines. Target host: one Postgres, 2 vCPU, 4 GB, no replica.
Deploy window: 15 minutes. The wall times and the worst write come from the
terminal and the traffic log; the lock modes come from `pg_locks`.

## Before

`0002_add_invoice_lines.sql` had five statements: add the column, add the
foreign key, build the index, backfill the total, set `NOT NULL`.

During the draft run:

| What | Result |
|---|---|
| Lock on `invoices` | `ACCESS EXCLUSIVE`, from the `ADD COLUMN`, held to commit |
| Lock on both tables | `SHARE ROW EXCLUSIVE`, from the foreign key |
| Lock on `invoice_lines` | `SHARE`, from the index |
| Wall time | 94.3 s (`time make migrate`, with traffic running) |
| Worst write in the traffic log | 92,107 ms (01:32.107) |
| Longest lock wait | 92.1 s, the same blocked write |
| `0003` | failed: `SQLSTATE 25001`, concurrent index inside a transaction |
| After the failure | `schema_migrations` at `0001, 0002`, half-migrated |

## After

| File | What it does |
|---|---|
| `0002_add_invoice_lines.sql` | column + foreign key `NOT VALID`; no scan, no write lock |
| `0003_ledger_unique.sql` | directive on line 1; ledger unique index and invoice-lines index, both `CONCURRENTLY` |
| `0004_validate_invoice_lines_fk.sql` | `VALIDATE CONSTRAINT`; `SHARE UPDATE EXCLUSIVE`, no write block |
| `tools/backfill_invoice_totals.sql` | batched procedure with a progress table; resumes from the last id |

| What | Result |
|---|---|
| Migration apply, final fresh restore | 17.5 s: `0002` 0.02 s, `0003` 13.1 s, `0004` 4.4 s |
| `0003` index builds | both `CONCURRENTLY`, no write lock |
| Backfill | 100 batches of 5,000; about 3.5 min; restarts resume |
| Worst write in the traffic log | 932 ms |
| `schema_migrations` | `0001`–`0004` |
| Totals mismatched | 0 |

## How to verify

```bash
make scratch
make migrate DATABASE_URL="$SCRATCH_URL"
psql "$SCRATCH_URL" -f tools/backfill_invoice_totals.sql
psql "$SCRATCH_URL" -c "SELECT version FROM schema_migrations ORDER BY 1;"
psql "$SCRATCH_URL" -c "SELECT count(*) FROM invoices i WHERE i.total_cents <> COALESCE((SELECT sum(l.amount_cents) FROM invoice_lines l WHERE l.invoice_id = i.id), 0);"
```

Expect four versions and a count of 0.

## Recovery

A failed `CREATE INDEX CONCURRENTLY` can leave an invalid index. Drop it before
retrying:

```sql
DROP INDEX CONCURRENTLY IF EXISTS invoice_lines_invoice_id_idx;
DROP INDEX CONCURRENTLY IF EXISTS ux_ledger_entries_invoice_account;
```

The backfill is idempotent and resumable: re-run it and it continues from
`backfill_progress.last_id`.

## Caveats

Measured at a quarter of production. On the 2 vCPU / 4 GB host, every duration
is worse. The safety argument is the lock mode, not the laptop number.
