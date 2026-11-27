# Deploy runbook

One host, one Postgres, one Redis, one API container. The deploy is three steps
in a fixed order, and the order is the whole runbook.

## Order

1. **Migration job.** Run `tally-migrate up` to completion. It must exit 0.
2. **Containers.** Roll the API image. Nothing else changes.
3. **Health gate.** Poll `/readyz` until it returns 200, or abort.

Migrations run before the new code so that the new code never sees a schema it
does not expect. The old code must keep working against the new schema during the
window between step 1 and step 2 — that is why migrations are additive
(expand/contract), and why a destructive change is two deploys, not one.

```sh
# 1. migrate
DATABASE_URL="$DATABASE_URL" tally-migrate up --dir ./migrations --database-url "$DATABASE_URL"

# 2. roll the api container
docker compose up -d --no-deps api

# 3. health gate (60s)
for i in $(seq 1 30); do
  if curl -fsS localhost:8080/readyz >/dev/null; then
    echo "ready"
    exit 0
  fi
  sleep 2
done
echo "health gate failed" >&2
exit 1
```

`/healthz` is liveness only and always returns 200 while the process is up. The
gate uses `/readyz` because it pings Postgres and Redis; a container that is
alive but cannot reach its database is not a successful deploy.

## Rollback

**A container rollback leaves the migration in place.** Migrations are
forward-only: there is no `down`. Rolling the image back to the previous tag is
safe only if the migration was additive, which is the rule. If a migration was
not additive, the rollback path is a new forward migration, not a revert.

```sh
docker compose up -d --no-deps api   # with the previous image tag
```

Before rolling back, check whether the migration actually committed: a failed
`tally-migrate up` leaves the failing file's transaction rolled back and no row
in `schema_migrations`, so the schema is unchanged and the old image is still
consistent.

## Known issues (week 3)

1. **0002 has not been applied to production.** It adds `invoices.total_cents`,
   the `invoice_lines` foreign key and the backfill. Until it runs, invoice
   totals are outstanding. See [RFC 0002](../rfc/0002-invoice-lines.md) before
   running it — the current file will lock `invoices` for the length of the
   backfill.
2. **0003 cannot run under the current runner.** The file uses
   `CREATE INDEX CONCURRENTLY`, and the runner wraps every file in
   `Begin`/`Commit`; Postgres rejects a concurrent index build inside a
   transaction. `tally-migrate up` will fail at 0003 with
   `CREATE INDEX CONCURRENTLY cannot run inside a transaction block`.
   Workarounds: run 0003 by hand with `psql` (outside a transaction), or change
   the runner to apply files that contain `CONCURRENTLY` without a transaction.
   Neither is done yet. Do not "fix" it by dropping `CONCURRENTLY`: the ledger is
   on the payment path and the index build would block writes.
3. **The migration job holds an advisory lock for its whole run.** A stuck job
   blocks the next deploy. `SELECT * FROM pg_locks WHERE locktype = 'advisory'`
   tells you whether something is still holding it; killing the connection
   releases it.
4. **No `lock_timeout`.** A migration that queues behind a long transaction will
   wait, and every query behind it waits too. If the deploy window is tight, run
   the migration when the API is quiet.

## Post-deploy checks

```sh
curl -fsS localhost:8080/healthz
curl -fsS localhost:8080/readyz
psql "$DATABASE_URL" -c "SELECT version, applied_at FROM schema_migrations ORDER BY version"
```

The last query is the fastest way to confirm what is actually live, as opposed to
what the repository says should be live.
