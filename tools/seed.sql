-- tools/seed.sql
--
-- Development dataset for Tally. Requires the migrations to be applied first
-- (it writes invoices.total_cents, which 0002 adds):
--
--   make migrate
--   make seed
--
-- Volume: 50 tenants, 200k customers, 200k subscriptions, 2M invoices and 8M
-- invoice lines spread over 18 months. On a 2 vCPU box this takes a while and a
-- few GB; it is meant to have the same shape as production, not to be quick.
--
-- Everything is deterministic: ids are derived with md5, and setseed makes the
-- status/timestamp spread reproducible. Run it against an empty database; a
-- second run will collide on the primary keys, which is the intended guard.

\set tenant_count 50
\set customer_count 200000
\set invoice_count 2000000
\set lines_per_invoice 4
\set batch_size 100000

\timing on

-- psql does not interpolate :variables inside dollar-quoted blocks, so the
-- numbers are handed to the DO blocks through session settings instead.
SELECT set_config('seed.tenants', :'tenant_count', false),
       set_config('seed.customers', :'customer_count', false),
       set_config('seed.invoices', :'invoice_count', false),
       set_config('seed.lines_per_invoice', :'lines_per_invoice', false),
       set_config('seed.batch_size', :'batch_size', false);

SELECT setseed(0.42);

-- ---------------------------------------------------------------------------
-- Tenants and plans: small, one statement each.
-- ---------------------------------------------------------------------------

INSERT INTO tenants (id, slug, name, created_at)
SELECT md5('tenant:' || n)::uuid,
       'tenant-' || lpad(n::text, 3, '0'),
       'Tenant ' || n,
       now() - make_interval(days => 540 - n)
FROM generate_series(1, :tenant_count) AS n;

INSERT INTO plans (id, tenant_id, code, amount_cents, interval)
SELECT md5('plan:' || t || ':' || k)::uuid,
       md5('tenant:' || t)::uuid,
       (ARRAY['starter', 'growth', 'scale'])[k],
       (ARRAY[1900, 4900, 14900])[k],
       'month'
FROM generate_series(1, :tenant_count) AS t
CROSS JOIN generate_series(1, 3) AS k;

-- ---------------------------------------------------------------------------
-- Customers, 100k at a time.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    v_tenants bigint := current_setting('seed.tenants')::bigint;
    v_total   bigint := current_setting('seed.customers')::bigint;
    v_batch   bigint := current_setting('seed.batch_size')::bigint;
    v_lo      bigint := 1;
    v_hi      bigint;
BEGIN
    WHILE v_lo <= v_total LOOP
        v_hi := least(v_lo + v_batch - 1, v_total);

        INSERT INTO customers (id, tenant_id, email, external_ref, created_at)
        SELECT md5('customer:' || n)::uuid,
               md5('tenant:' || (1 + ((n - 1) % v_tenants)))::uuid,
               'customer' || n || '@example.test',
               'ext_' || n,
               now() - make_interval(days => ((n * 7) % 540)::int)
        FROM generate_series(v_lo, v_hi) AS n;

        RAISE NOTICE 'customers %..%', v_lo, v_hi;
        v_lo := v_hi + 1;
    END LOOP;
END $$;

-- ---------------------------------------------------------------------------
-- Subscriptions: one per customer, statuses weighted like a real book.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    v_tenants bigint := current_setting('seed.tenants')::bigint;
    v_total   bigint := current_setting('seed.customers')::bigint;
    v_batch   bigint := current_setting('seed.batch_size')::bigint;
    v_lo      bigint := 1;
    v_hi      bigint;
BEGIN
    WHILE v_lo <= v_total LOOP
        v_hi := least(v_lo + v_batch - 1, v_total);

        INSERT INTO subscriptions (id, tenant_id, customer_id, plan_id, status,
                                   current_period_start, current_period_end)
        SELECT md5('subscription:' || n)::uuid,
               md5('tenant:' || (1 + ((n - 1) % v_tenants)))::uuid,
               md5('customer:' || n)::uuid,
               md5('plan:' || (1 + ((n - 1) % v_tenants)) || ':' || (1 + ((n - 1) % 3)))::uuid,
               CASE
                   WHEN n % 100 < 4  THEN 'trialing'
                   WHEN n % 100 < 80 THEN 'active'
                   WHEN n % 100 < 93 THEN 'past_due'
                   ELSE 'canceled'
               END,
               now() - make_interval(days => ((n * 3) % 540)::int),
               now() - make_interval(days => ((n * 3) % 540)::int) + interval '1 month'
        FROM generate_series(v_lo, v_hi) AS n;

        RAISE NOTICE 'subscriptions %..%', v_lo, v_hi;
        v_lo := v_hi + 1;
    END LOOP;
END $$;

-- ---------------------------------------------------------------------------
-- Invoices: 18 months of history, mostly paid, a long tail of everything else.
-- total_cents stays 0 here and is filled in by the backfill block below.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    v_tenants  bigint := current_setting('seed.tenants')::bigint;
    v_customers bigint := current_setting('seed.customers')::bigint;
    v_total    bigint := current_setting('seed.invoices')::bigint;
    v_batch    bigint := current_setting('seed.batch_size')::bigint;
    v_lo       bigint := 1;
    v_hi       bigint;
BEGIN
    WHILE v_lo <= v_total LOOP
        v_hi := least(v_lo + v_batch - 1, v_total);

        INSERT INTO invoices (id, tenant_id, subscription_id, number, status,
                              currency, issued_at, due_at)
        SELECT md5('invoice:' || n)::uuid,
               md5('tenant:' || (1 + ((n - 1) % v_tenants)))::uuid,
               md5('subscription:' || (1 + ((n - 1) % v_customers)))::uuid,
               'INV-' || lpad(n::text, 8, '0'),
               CASE
                   WHEN n % 100 < 58 THEN 'paid'
                   WHEN n % 100 < 78 THEN 'open'
                   WHEN n % 100 < 88 THEN 'past_due'
                   WHEN n % 100 < 95 THEN 'void'
                   ELSE 'draft'
               END,
               'USD',
               now() - make_interval(days => ((n * 13) % 540)::int),
               now() - make_interval(days => ((n * 13) % 540)::int) + interval '14 days'
        FROM generate_series(v_lo, v_hi) AS n;

        RAISE NOTICE 'invoices %..%', v_lo, v_hi;
        v_lo := v_hi + 1;
    END LOOP;
END $$;

-- ---------------------------------------------------------------------------
-- Invoice lines: four per invoice, so 100k invoices per statement is 400k rows.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    v_invoices bigint := current_setting('seed.invoices')::bigint;
    v_lines    bigint := current_setting('seed.lines_per_invoice')::bigint;
    v_batch    bigint := current_setting('seed.batch_size')::bigint;
    v_lo       bigint := 1;
    v_hi       bigint;
BEGIN
    WHILE v_lo <= v_invoices LOOP
        v_hi := least(v_lo + v_batch - 1, v_invoices);

        INSERT INTO invoice_lines (id, invoice_id, description, quantity,
                                   unit_amount_cents, amount_cents)
        SELECT md5('line:' || n || ':' || k)::uuid,
               md5('invoice:' || n)::uuid,
               (ARRAY['Seats', 'API calls', 'Support retainer', 'Storage'])[k::int],
               1 + ((n + k) % 4),
               (100 + ((n * 37 + k * 11) % 900)) * 100,
               (1 + ((n + k) % 4)) * (100 + ((n * 37 + k * 11) % 900)) * 100
        FROM generate_series(v_lo, v_hi) AS n
        CROSS JOIN generate_series(1, v_lines) AS k;

        RAISE NOTICE 'invoice_lines %..%', v_lo, v_hi;
        v_lo := v_hi + 1;
    END LOOP;
END $$;

-- ---------------------------------------------------------------------------
-- Backfill total_cents, in the same shape as 0002: derive the invoice total
-- from its lines, 100k invoices at a time.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    v_total bigint := current_setting('seed.invoices')::bigint;
    v_batch bigint := current_setting('seed.batch_size')::bigint;
    v_lo    bigint := 1;
    v_hi    bigint;
BEGIN
    WHILE v_lo <= v_total LOOP
        v_hi := least(v_lo + v_batch - 1, v_total);

        UPDATE invoices i
        SET total_cents = COALESCE((
            SELECT sum(l.amount_cents) FROM invoice_lines l WHERE l.invoice_id = i.id
        ), 0)
        WHERE i.id IN (
            SELECT md5('invoice:' || n)::uuid FROM generate_series(v_lo, v_hi) AS n
        );

        RAISE NOTICE 'totals %..%', v_lo, v_hi;
        v_lo := v_hi + 1;
    END LOOP;
END $$;

ANALYZE tenants, plans, customers, subscriptions, invoices, invoice_lines,
        payment_attempts, ledger_entries;

SELECT
    (SELECT count(*) FROM tenants)         AS tenants,
    (SELECT count(*) FROM customers)       AS customers,
    (SELECT count(*) FROM subscriptions)   AS subscriptions,
    (SELECT count(*) FROM invoices)        AS invoices,
    (SELECT count(*) FROM invoice_lines)   AS invoice_lines,
    (SELECT sum(total_cents) FROM invoices) AS invoice_cents;
