package http

import (
	"errors"
	"math"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/iboldorg/tally/internal/store"
)

type invoiceLineRequest struct {
	Description     string `json:"description"`
	Quantity        int32  `json:"quantity"`
	UnitAmountCents int64  `json:"unit_amount_cents"`
}

type createInvoiceRequest struct {
	SubscriptionID *string              `json:"subscription_id"`
	Number         string               `json:"number"`
	Currency       string               `json:"currency"`
	IssuedAt       *time.Time           `json:"issued_at"`
	DueAt          time.Time            `json:"due_at"`
	Lines          []invoiceLineRequest `json:"lines"`
}

type invoiceLineJSON struct {
	ID              string `json:"id"`
	Description     string `json:"description"`
	Quantity        int32  `json:"quantity"`
	UnitAmountCents int64  `json:"unit_amount_cents"`
	AmountCents     int64  `json:"amount_cents"`
}

type invoiceJSON struct {
	ID             string            `json:"id"`
	SubscriptionID *string           `json:"subscription_id"`
	Number         string            `json:"number"`
	Status         string            `json:"status"`
	Currency       string            `json:"currency"`
	IssuedAt       time.Time         `json:"issued_at"`
	DueAt          time.Time         `json:"due_at"`
	TotalCents     int64             `json:"total_cents"`
	Lines          []invoiceLineJSON `json:"lines"`
}

func newInvoiceJSON(inv store.Invoice) invoiceJSON {
	out := invoiceJSON{
		ID:         inv.ID.String(),
		Number:     inv.Number,
		Status:     inv.Status,
		Currency:   strings.TrimSpace(inv.Currency),
		IssuedAt:   inv.IssuedAt,
		DueAt:      inv.DueAt,
		TotalCents: inv.TotalCents,
		Lines:      make([]invoiceLineJSON, 0, len(inv.Lines)),
	}
	if inv.SubscriptionID != nil {
		id := inv.SubscriptionID.String()
		out.SubscriptionID = &id
	}
	for _, line := range inv.Lines {
		out.Lines = append(out.Lines, newInvoiceLineJSON(line))
	}
	return out
}

func newInvoiceLineJSON(line store.InvoiceLine) invoiceLineJSON {
	return invoiceLineJSON{
		ID:              line.ID.String(),
		Description:     line.Description,
		Quantity:        line.Quantity,
		UnitAmountCents: line.UnitAmountCents,
		AmountCents:     line.AmountCents,
	}
}

// validateLine checks what can be checked without the database.
//
// amount_cents is never accepted from the client: it is always
// quantity * unit_amount_cents, so a caller cannot hand us a total that does not
// match its own lines (invariant 3).
func validateLine(in invoiceLineRequest) (store.NewInvoiceLine, error) {
	description := strings.TrimSpace(in.Description)
	if description == "" {
		return store.NewInvoiceLine{}, errors.New("description is required")
	}
	if in.Quantity <= 0 {
		return store.NewInvoiceLine{}, errors.New("quantity must be greater than zero")
	}
	if in.UnitAmountCents < 0 {
		return store.NewInvoiceLine{}, errors.New("unit_amount_cents must not be negative")
	}
	if in.UnitAmountCents != 0 && int64(in.Quantity) > math.MaxInt64/in.UnitAmountCents {
		return store.NewInvoiceLine{}, errors.New("line amount overflows int64")
	}

	return store.NewInvoiceLine{
		Description:     description,
		Quantity:        in.Quantity,
		UnitAmountCents: in.UnitAmountCents,
	}, nil
}

// createInvoice handles POST /v1/invoices.
func (h *handlers) createInvoice(w nethttp.ResponseWriter, r *nethttp.Request) {
	var req createInvoiceRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", err.Error())
		return
	}

	number := strings.TrimSpace(req.Number)
	if number == "" {
		writeErr(w, nethttp.StatusBadRequest, "invalid_number", "number is required")
		return
	}

	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if len(currency) != 3 {
		writeErr(w, nethttp.StatusBadRequest, "invalid_currency", "currency must be a three letter code")
		return
	}

	issuedAt := time.Now().UTC()
	if req.IssuedAt != nil {
		issuedAt = req.IssuedAt.UTC()
	}
	if req.DueAt.IsZero() {
		writeErr(w, nethttp.StatusBadRequest, "invalid_due_at", "due_at is required")
		return
	}
	dueAt := req.DueAt.UTC()
	if !dueAt.After(issuedAt) {
		writeErr(w, nethttp.StatusBadRequest, "invalid_due_at", "due_at must be after issued_at")
		return
	}

	var subscriptionID *uuid.UUID
	if req.SubscriptionID != nil && *req.SubscriptionID != "" {
		id, err := uuid.Parse(*req.SubscriptionID)
		if err != nil {
			writeErr(w, nethttp.StatusBadRequest, "invalid_subscription_id", "subscription_id must be a uuid")
			return
		}
		subscriptionID = &id
	}

	lines := make([]store.NewInvoiceLine, 0, len(req.Lines))
	for _, in := range req.Lines {
		line, err := validateLine(in)
		if err != nil {
			writeErr(w, nethttp.StatusBadRequest, "invalid_line", err.Error())
			return
		}
		lines = append(lines, line)
	}

	invoice, err := h.store.CreateInvoice(r.Context(), tenantID(r.Context()), store.NewInvoice{
		SubscriptionID: subscriptionID,
		Number:         number,
		Status:         "draft",
		Currency:       currency,
		IssuedAt:       issuedAt,
		DueAt:          dueAt,
		Lines:          lines,
	})
	if err != nil {
		h.writeStoreError(w, err, "create invoice")
		return
	}

	w.Header().Set("Location", "/v1/invoices/"+invoice.ID.String())
	writeJSON(w, nethttp.StatusCreated, newInvoiceJSON(invoice))
}

// getInvoice handles GET /v1/invoices/{id}.
func (h *handlers) getInvoice(w nethttp.ResponseWriter, r *nethttp.Request) {
	invoiceID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_id", "invoice id must be a uuid")
		return
	}

	invoice, err := h.store.GetInvoice(r.Context(), tenantID(r.Context()), invoiceID)
	if err != nil {
		h.writeStoreError(w, err, "get invoice")
		return
	}

	writeJSON(w, nethttp.StatusOK, newInvoiceJSON(invoice))
}

type addLineResponse struct {
	Line       invoiceLineJSON `json:"line"`
	TotalCents int64           `json:"total_cents"`
}

// addInvoiceLine handles POST /v1/invoices/{id}/lines.
func (h *handlers) addInvoiceLine(w nethttp.ResponseWriter, r *nethttp.Request) {
	invoiceID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_id", "invoice id must be a uuid")
		return
	}

	var req invoiceLineRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", err.Error())
		return
	}

	line, err := validateLine(req)
	if err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_line", err.Error())
		return
	}

	stored, total, err := h.store.AddInvoiceLine(r.Context(), tenantID(r.Context()), invoiceID, line)
	if err != nil {
		h.writeStoreError(w, err, "add invoice line")
		return
	}

	writeJSON(w, nethttp.StatusCreated, addLineResponse{
		Line:       newInvoiceLineJSON(stored),
		TotalCents: total,
	})
}

type paymentAttemptRequest struct {
	InvoiceID   string `json:"invoice_id"`
	Provider    string `json:"provider"`
	ProviderRef string `json:"provider_ref"`
	AmountCents int64  `json:"amount_cents"`
}

// createPaymentAttempt handles POST /v1/payment-attempts.
//
// The Idempotency-Key header is required and stored on the attempt. This is
// where the write path stops being finished: a retry with the same key hits the
// unique index and turns into a 500 instead of a replay of the first response.
func (h *handlers) createPaymentAttempt(w nethttp.ResponseWriter, r *nethttp.Request) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		writeErr(w, nethttp.StatusBadRequest, "idempotency_key_required", "Idempotency-Key header is required")
		return
	}

	var req paymentAttemptRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", err.Error())
		return
	}

	invoiceID, err := uuid.Parse(strings.TrimSpace(req.InvoiceID))
	if err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_invoice_id", "invoice_id must be a uuid")
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		writeErr(w, nethttp.StatusBadRequest, "invalid_provider", "provider is required")
		return
	}
	if req.AmountCents <= 0 {
		writeErr(w, nethttp.StatusBadRequest, "invalid_amount", "amount_cents must be greater than zero")
		return
	}

	attempt, err := h.store.RecordPaymentAttempt(r.Context(), tenantID(r.Context()), store.NewPaymentAttempt{
		InvoiceID:      invoiceID,
		Provider:       provider,
		ProviderRef:    strings.TrimSpace(req.ProviderRef),
		IdempotencyKey: key,
		AmountCents:    req.AmountCents,
		Status:         "pending",
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, nethttp.StatusNotFound, "not_found", "resource not found")
			return
		}
		// TODO: replay the original response instead of failing.
		h.log.Error("record payment attempt", "err", err, "idempotency_key", key)
		writeErr(w, nethttp.StatusInternalServerError, "payment_attempt_failed", "could not record payment attempt")
		return
	}

	writeJSON(w, nethttp.StatusCreated, map[string]any{
		"id":              attempt.ID.String(),
		"invoice_id":      attempt.InvoiceID.String(),
		"status":          attempt.Status,
		"amount_cents":    attempt.AmountCents,
		"attempted_at":    attempt.AttemptedAt,
		"idempotency_key": attempt.IdempotencyKey,
	})
}
