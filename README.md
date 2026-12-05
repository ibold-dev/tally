# Tally

Multi-tenant subscription billing API for small SaaS companies. Go 1.24,
Postgres 17, Redis 7, one binary, hand-written SQL.

Tally is not a payment processor. It owns the boring, load-bearing half of
billing: customers, subscriptions, invoices, invoice lines, payment attempts and
the ledger those attempts write to. The provider (Stripe, Adyen, whoever) moves
the money; Tally remembers what we are owed and what we already charged.

## Invariants

1. We never charge twice.
2. We never lose a ledger entry.
3. An invoice total always equals the sum of its lines.
4. A tenant never sees another tenant's data.

These are not aspirations. Each one has a mechanism behind it and a known gap
where the mechanism is not finished yet — see
[docs/adr/0001-money-invariants.md](docs/adr/0001-money-invariants.md).

## Layout

```
cmd/api/              HTTP server, graceful shutdown
cmd/migrate/          migration job; never serves HTTP
internal/config/      environment parsing and validation
internal/http/        router, invoices, subscriptions, webhooks
internal/store/       every SQL statement in the service
internal/migrations/  ordered, advisory-locked migration runner
migrations/           0001 init, 0002 invoice lines, 0003 ledger unique
tools/                migration checker, development seed
docs/                 ADRs, runbooks, RFCs
```

## Getting started

Requires Go 1.24+, Docker, and `psql` if you want to seed.

```sh
make up        # postgres:17 and redis:7-alpine
make migrate   # applies migrations/*.sql in order
make seed      # optional: 500k invoices / 2M lines, a few minutes
make api       # listens on :8080
```

The API identifies the tenant with an `X-Tenant-ID` header. This is a stand-in
for authentication, not authentication — replacing it with API keys later
changes one middleware and nothing else.

```sh
TENANT=$(uuidgen)

curl -s localhost:8080/healthz
curl -s localhost:8080/readyz

curl -s -X POST localhost:8080/v1/invoices \
  -H "X-Tenant-ID: $TENANT" \
  -H 'Content-Type: application/json' \
  -d '{
        "number": "INV-1001",
        "currency": "USD",
        "due_at": "2026-12-12T00:00:00Z",
        "lines": [
          {"description": "Seats", "quantity": 3, "unit_amount_cents": 1900}
        ]
      }'
```

Money is always `bigint` cents in the database and `*_cents` integers on the
wire. There is no float anywhere in this repository and there is not going to
be one.

## Development

```sh
make test    # go test ./...
make lint    # go vet ./...
make check   # static checks over migrations/
make images  # docker build -t tally-api:dev .
```

`make check` is the guardrail that keeps a migration from taking the 2 vCPU host
down: it rejects `ALTER COLUMN ... TYPE`, `ADD COLUMN ... NOT NULL` without a
default, non-concurrent `CREATE INDEX`, and `DROP`/`TRUNCATE`.

## Status

Week 3. Invoice totals backfill outstanding.

Also open, in rough priority order: 0002 has not been applied to production, 0003
cannot run under the current runner, idempotent replay is not implemented,
there is no row-level security, and subscriptions are not routable yet. The
[rfc](docs/rfc/0002-invoice-lines.md) and [deploy runbook](docs/runbooks/deploy.md)
carry the details.

## License

MIT. See [LICENSE](LICENSE).
