package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Ledger accounts used by the payment path. Constants so a typo cannot quietly
// create a new account and unbalance every report.
const (
	AccountCash               = "cash"
	AccountAccountsReceivable = "accounts_receivable"
)

// PaymentAttempt is one attempt to charge one invoice.
type PaymentAttempt struct {
	ID             uuid.UUID
	InvoiceID      uuid.UUID
	Provider       string
	ProviderRef    string
	IdempotencyKey string
	AmountCents    int64
	Status         string
	AttemptedAt    time.Time
}

// NewPaymentAttempt is the caller-supplied part of an attempt.
type NewPaymentAttempt struct {
	InvoiceID      uuid.UUID
	Provider       string
	ProviderRef    string
	IdempotencyKey string
	AmountCents    int64
	Status         string
}

// RecordPaymentAttempt stores the attempt and the ledger pair it implies.
//
// Both writes share one transaction: if the ledger insert fails the attempt is
// rolled back, so we never record a charge we cannot account for. Duplicate
// idempotency keys and duplicate ledger pairs surface here as ordinary errors;
// the HTTP layer does not replay the original response yet.
func (s *Store) RecordPaymentAttempt(ctx context.Context, tenantID uuid.UUID, in NewPaymentAttempt) (PaymentAttempt, error) {
	attempt := PaymentAttempt{
		InvoiceID:      in.InvoiceID,
		Provider:       in.Provider,
		ProviderRef:    in.ProviderRef,
		IdempotencyKey: in.IdempotencyKey,
		AmountCents:    in.AmountCents,
		Status:         in.Status,
	}

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var invoiceID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM invoices WHERE id = $1 AND tenant_id = $2`,
			in.InvoiceID, tenantID).Scan(&invoiceID); err != nil {
			return err
		}

		if err := tx.QueryRow(ctx, `
            INSERT INTO payment_attempts (invoice_id, provider, provider_ref, idempotency_key, amount_cents, status)
            VALUES ($1, $2, $3, $4, $5, $6)
            RETURNING id, attempted_at`,
			in.InvoiceID, in.Provider, in.ProviderRef, in.IdempotencyKey, in.AmountCents, in.Status,
		).Scan(&attempt.ID, &attempt.AttemptedAt); err != nil {
			return err
		}

		_, err := tx.Exec(ctx, `
            INSERT INTO ledger_entries (tenant_id, account, direction, amount_cents, invoice_id)
            VALUES ($1, $2, 'debit', $3, $4),
                   ($1, $5, 'credit', $3, $4)`,
			tenantID, AccountCash, in.AmountCents, in.InvoiceID, AccountAccountsReceivable)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PaymentAttempt{}, ErrNotFound
	}
	if err != nil {
		return PaymentAttempt{}, err
	}

	return attempt, nil
}

// UpdatePaymentAttemptStatus applies a provider callback. It is scoped by
// provider_ref only, because the callback carries no tenant: the provider's
// reference is expected to be globally unique, which nothing in the schema
// enforces yet.
func (s *Store) UpdatePaymentAttemptStatus(ctx context.Context, providerRef, status string) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE payment_attempts SET status = $2 WHERE provider_ref = $1`, providerRef, status)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
