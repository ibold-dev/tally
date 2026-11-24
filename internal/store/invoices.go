package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// InvoiceLine is one row of invoice_lines. amount_cents is always
// quantity * unit_amount_cents; it is stored rather than computed so a line
// keeps its historical price when the unit amount changes.
type InvoiceLine struct {
	ID              uuid.UUID
	InvoiceID       uuid.UUID
	Description     string
	Quantity        int32
	UnitAmountCents int64
	AmountCents     int64
}

// Invoice is an invoice with its lines and its denormalised total.
type Invoice struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	SubscriptionID *uuid.UUID
	Number         string
	Status         string
	Currency       string
	IssuedAt       time.Time
	DueAt          time.Time
	TotalCents     int64
	Lines          []InvoiceLine
}

// NewInvoiceLine is a line as the caller supplies it: no id, no amount, because
// the amount is derived.
type NewInvoiceLine struct {
	Description     string
	Quantity        int32
	UnitAmountCents int64
}

// NewInvoice is an invoice as the caller supplies it.
type NewInvoice struct {
	SubscriptionID *uuid.UUID
	Number         string
	Status         string
	Currency       string
	IssuedAt       time.Time
	DueAt          time.Time
	Lines          []NewInvoiceLine
}

// CreateInvoice writes the invoice, its lines and the denormalised total in one
// transaction.
//
// total_cents is derived here rather than by a trigger so the write path stays
// one round trip. That means invariant 3 is enforced by this function plus the
// 0002 backfill, not by the schema — a direct UPDATE of invoice_lines can still
// put the total out of step.
func (s *Store) CreateInvoice(ctx context.Context, tenantID uuid.UUID, in NewInvoice) (Invoice, error) {
	inv := Invoice{
		TenantID:       tenantID,
		SubscriptionID: in.SubscriptionID,
		Number:         in.Number,
		Status:         in.Status,
		Currency:       in.Currency,
		IssuedAt:       in.IssuedAt,
		DueAt:          in.DueAt,
	}

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
            INSERT INTO invoices (tenant_id, subscription_id, number, status, currency, issued_at, due_at)
            VALUES ($1, $2, $3, $4, $5, $6, $7)
            RETURNING id`,
			tenantID, in.SubscriptionID, in.Number, in.Status, in.Currency, in.IssuedAt, in.DueAt,
		).Scan(&inv.ID)
		if err != nil {
			return err
		}

		var total int64
		for _, line := range in.Lines {
			stored, err := insertLine(ctx, tx, inv.ID, line)
			if err != nil {
				return err
			}
			inv.Lines = append(inv.Lines, stored)
			total += stored.AmountCents
		}

		if total != 0 {
			if _, err := tx.Exec(ctx, `UPDATE invoices SET total_cents = $2 WHERE id = $1`, inv.ID, total); err != nil {
				return err
			}
		}
		inv.TotalCents = total

		return nil
	})
	if err != nil {
		return Invoice{}, err
	}

	return inv, nil
}

// GetInvoice loads one invoice for one tenant. The tenant predicate is in the
// same statement as the id lookup on purpose: there is no code path that reads
// an invoice without it.
func (s *Store) GetInvoice(ctx context.Context, tenantID, invoiceID uuid.UUID) (Invoice, error) {
	var inv Invoice

	err := s.pool.QueryRow(ctx, `
        SELECT id, tenant_id, subscription_id, number, status, currency, issued_at, due_at, total_cents
        FROM invoices
        WHERE id = $1 AND tenant_id = $2`,
		invoiceID, tenantID,
	).Scan(&inv.ID, &inv.TenantID, &inv.SubscriptionID, &inv.Number, &inv.Status, &inv.Currency,
		&inv.IssuedAt, &inv.DueAt, &inv.TotalCents)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invoice{}, ErrNotFound
	}
	if err != nil {
		return Invoice{}, err
	}

	// Lines come back in id order because invoice_lines has no position column.
	// That is fine while every invoice is created in one request, and wrong the
	// moment the UI lets someone reorder them; a position column lands with that.
	rows, err := s.pool.Query(ctx, `
        SELECT id, invoice_id, description, quantity, unit_amount_cents, amount_cents
        FROM invoice_lines
        WHERE invoice_id = $1
        ORDER BY id`, inv.ID)
	if err != nil {
		return Invoice{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var line InvoiceLine
		if err := rows.Scan(&line.ID, &line.InvoiceID, &line.Description, &line.Quantity,
			&line.UnitAmountCents, &line.AmountCents); err != nil {
			return Invoice{}, err
		}
		inv.Lines = append(inv.Lines, line)
	}
	if err := rows.Err(); err != nil {
		return Invoice{}, err
	}

	return inv, nil
}

// AddInvoiceLine appends a line and moves the invoice total by exactly the
// amount of that line, under a row lock on the invoice.
//
// The lock is what keeps two concurrent line inserts from both reading the same
// total; it also doubles as the tenant check, because a row we do not own never
// comes back from the SELECT.
func (s *Store) AddInvoiceLine(ctx context.Context, tenantID, invoiceID uuid.UUID, in NewInvoiceLine) (InvoiceLine, int64, error) {
	var (
		line  InvoiceLine
		total int64
	)

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var locked uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM invoices WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
			invoiceID, tenantID).Scan(&locked)
		if err != nil {
			return err
		}

		line, err = insertLine(ctx, tx, invoiceID, in)
		if err != nil {
			return err
		}

		return tx.QueryRow(ctx,
			`UPDATE invoices SET total_cents = total_cents + $2 WHERE id = $1 RETURNING total_cents`,
			invoiceID, line.AmountCents,
		).Scan(&total)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return InvoiceLine{}, 0, ErrNotFound
	}
	if err != nil {
		return InvoiceLine{}, 0, err
	}

	return line, total, nil
}

func insertLine(ctx context.Context, tx pgx.Tx, invoiceID uuid.UUID, in NewInvoiceLine) (InvoiceLine, error) {
	line := InvoiceLine{
		InvoiceID:       invoiceID,
		Description:     in.Description,
		Quantity:        in.Quantity,
		UnitAmountCents: in.UnitAmountCents,
		AmountCents:     int64(in.Quantity) * in.UnitAmountCents,
	}

	err := tx.QueryRow(ctx, `
        INSERT INTO invoice_lines (invoice_id, description, quantity, unit_amount_cents, amount_cents)
        VALUES ($1, $2, $3, $4, $5)
        RETURNING id`,
		line.InvoiceID, line.Description, line.Quantity, line.UnitAmountCents, line.AmountCents,
	).Scan(&line.ID)
	if err != nil {
		return InvoiceLine{}, err
	}

	return line, nil
}
