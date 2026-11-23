-- 0001_init.sql
--
-- Initial schema for Tally: tenants, plans, customers, subscriptions,
-- invoices, invoice_lines, payment_attempts and the append-only ledger.
--
-- All money is stored as bigint cents. All timestamps are timestamptz. Every
-- tenant-owned table carries tenant_id so a forgotten filter is a missing
-- column rather than a plausible-looking query.

CREATE TABLE tenants (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug       text NOT NULL UNIQUE,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plans (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    code         text NOT NULL,
    amount_cents bigint NOT NULL,
    interval     text NOT NULL CHECK (interval IN ('month', 'year')),
    UNIQUE (tenant_id, code)
);

CREATE TABLE customers (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    email        text NOT NULL,
    external_ref text,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE subscriptions (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            uuid NOT NULL REFERENCES tenants (id),
    customer_id          uuid NOT NULL REFERENCES customers (id),
    plan_id              uuid NOT NULL REFERENCES plans (id),
    status               text NOT NULL CHECK (status IN ('trialing', 'active', 'past_due', 'canceled')),
    current_period_start timestamptz NOT NULL,
    current_period_end   timestamptz NOT NULL
);

CREATE TABLE invoices (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL REFERENCES tenants (id),
    subscription_id uuid REFERENCES subscriptions (id),
    number          text NOT NULL,
    status          text NOT NULL,
    currency        char(3) NOT NULL,
    issued_at       timestamptz NOT NULL,
    due_at          timestamptz NOT NULL,
    UNIQUE (tenant_id, number)
);

-- invoice_lines.invoice_id deliberately has no foreign key here.
--
-- 0001 shipped while lines were still being copied out of the legacy billing
-- system, so the column had to accept rows before the invoice they belong to
-- existed. The FK lands in 0002 once that backfill is done. Until then nothing
-- in the database prevents an orphan line.
CREATE TABLE invoice_lines (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id        uuid NOT NULL,
    description       text NOT NULL,
    quantity          int NOT NULL,
    unit_amount_cents bigint NOT NULL,
    amount_cents      bigint NOT NULL
);

CREATE TABLE payment_attempts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id      uuid NOT NULL REFERENCES invoices (id),
    provider        text NOT NULL,
    provider_ref    text,
    idempotency_key text NOT NULL UNIQUE,
    amount_cents    bigint NOT NULL,
    status          text NOT NULL,
    attempted_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ledger_entries (
    id           bigserial PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    account      text NOT NULL,
    direction    text NOT NULL CHECK (direction IN ('debit', 'credit')),
    amount_cents bigint NOT NULL,
    invoice_id   uuid REFERENCES invoices (id),
    created_at   timestamptz NOT NULL DEFAULT now()
);
