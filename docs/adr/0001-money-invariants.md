# 0001 — Money invariants

- Status: accepted
- Date: 2026-11-23
- Deciders: platform

## Context

Tally bills small SaaS companies. A double charge costs us a customer and a
refund; a missing ledger entry costs us the ability to answer "what did we
charge, and why"; a total that does not match its lines costs us trust in every
number on the dashboard. Multi-tenancy adds a fourth failure mode that is worse
than the other three because it is silent.

The four invariants we hold ourselves to:

1. We never charge twice.
2. We never lose a ledger entry.
3. An invoice total always equals the sum of its lines.
4. A tenant never sees another tenant's data.

Production is one 2 vCPU / 4 GB host with a single Postgres instance. Every
decision below is weighed against that box: we cannot buy our way out of a bad
query plan or a table rewrite with hardware.

## Decision 1 — the ledger is append-only

`ledger_entries` is insert-only. Balances are derived by summing debits and
credits; no row is ever updated to "fix" a balance, and a correction is a new
entry that reverses the old one.

Why: an append-only table is the only version of a ledger where "we never lose an
entry" can be checked after the fact. A mutable balance column has no history, so
a bug that writes the wrong number leaves nothing to reconstruct from. Inserts
also keep the write path short, which matters when the payment callback arrives
while the host is busy.

Consequences:

- Every report is an aggregate. We accept the read cost and index accordingly.
- The unique index from 0003 (`tenant_id, invoice_id, account` where
  `invoice_id is not null`) is what stops a retried payment from posting the same
  pair twice at the database level.
- Known gap: nothing in the schema yet prevents `UPDATE` or `DELETE` on the
  table. Week 4 adds a trigger and revokes the privilege from the application
  role. Until then, "append-only" is a code convention, and the code convention
  is one `UPDATE` away from being a lie.

## Decision 2 — money is `bigint` cents

Every amount is a `bigint` count of minor units: `amount_cents`,
`unit_amount_cents`, `total_cents`. Currency is a separate `char(3)` column. JSON
fields end in `_cents` and carry integers.

Why: floating point cannot represent 0.10, so `0.1 + 0.2 != 0.3` and a sum of a
thousand lines drifts. A `numeric` column would be exact, but it is slower, it
invites per-column precision choices, and it lets a decimal point appear in a
place where nobody expects one. Integers make the unit explicit and the
arithmetic exact.

Consequences:

- Rounding happens once, at the edge where a human or a provider hands us a
  decimal amount, and never again.
- Multiplying `quantity * unit_amount_cents` can overflow `int64`; the API
  rejects lines that would, rather than wrapping.
- Zero-decimal currencies (JPY) and three-decimal ones (BHD) need an exponent
  column that we do not have yet. Everything is currently billed in cents of a
  two-decimal currency.

## Decision 3 — no ORM, hand-written SQL

`pgx` and SQL strings, no query builder, no migration library.

Why: invariant 4 depends on every query carrying `WHERE tenant_id = $1`. An ORM
makes that filter implicit, and an implicit filter is one forgotten scope away
from a cross-tenant read. With hand-written SQL the filter is visible in the
same place as the join, and it can be reviewed. On 2 vCPU, being able to read
`EXPLAIN` output and change the query is also the difference between a page that
loads and a page that times out.

Two tables are scoped indirectly. `invoice_lines` reaches tenancy through
`invoice_id` and `payment_attempts` through its invoice; neither carries a
`tenant_id` column, and neither is ever read by a query that starts from the
child table. That is a deliberate exception to the "every tenant-owned table
carries tenant_id" rule, and it is only safe while the parent lookup keeps the
tenant predicate. If either table ever grows its own read path, it gets the
column.

Consequences:

- Scanning is manual and verbose. Adding a column means touching the struct, the
  `SELECT` list and the `Scan` call in the same commit, which is the point.
- Migrations are hand-written too, so the safety of a schema change is a review
  responsibility. `tools/check_migrations.py` catches the four patterns that
  take a lock; it cannot catch a bad backfill. That is what RFC 0002 is for.
- No automatic relation loading: an invoice and its lines are two queries in one
  function, not a lazy graph that fires N+1 queries in production.

## Rejected alternatives

- **Mutable balance per customer.** Fast reads, no audit trail, and a single bad
  write is unrecoverable. Rejected.
- **`numeric(12,2)` for money.** Exact, but slower and it hides the unit. We
  would rather see `1900` and know it is cents. Rejected.
- **Full event sourcing.** We already have an append-only ledger, which is the
  part that matters. Rebuilding invoices from events adds a projection layer
  nobody has time to operate in a 12-week build. Rejected.
- **ORM with a tenant scope plugin.** The plugin is a good idea until someone
  writes a raw query. Rejected in favour of visible SQL.
