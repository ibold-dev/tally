package http

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	nethttp "net/http"
	"strings"
)

const maxWebhookBody = 1 << 20 // 1 MiB

// webhookEvent is the shape our provider sends. Anything we do not recognise is
// acknowledged and ignored, so the provider stops retrying it.
type webhookEvent struct {
	Type        string `json:"type"`
	ProviderRef string `json:"provider_ref"`
	Status      string `json:"status"`
}

// providerWebhook handles POST /v1/webhooks/provider.
//
// There is no tenant header on this route: the provider does not know about our
// tenants. The HMAC signature is the authentication, and the attempt is found by
// the provider's own reference.
func (h *handlers) providerWebhook(w nethttp.ResponseWriter, r *nethttp.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", "body could not be read")
		return
	}

	if !h.validSignature(body, r.Header.Get("X-Signature")) {
		writeErr(w, nethttp.StatusUnauthorized, "invalid_signature", "signature did not verify")
		return
	}

	var event webhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", "body must be a JSON object")
		return
	}

	var status string
	switch event.Type {
	case "payment.succeeded":
		status = "succeeded"
	case "payment.failed":
		status = "failed"
	case "payment.pending":
		status = "pending"
	default:
		writeJSON(w, nethttp.StatusOK, map[string]string{"status": "ignored"})
		return
	}

	if strings.TrimSpace(event.ProviderRef) == "" {
		writeErr(w, nethttp.StatusBadRequest, "invalid_provider_ref", "provider_ref is required")
		return
	}

	updated, err := h.store.UpdatePaymentAttemptStatus(r.Context(), event.ProviderRef, status)
	if err != nil {
		h.log.Error("update payment attempt status", "err", err, "provider_ref", event.ProviderRef)
		writeErr(w, nethttp.StatusInternalServerError, "internal_error", "internal error")
		return
	}
	if updated == 0 {
		// Acknowledge anyway: a retry will not make an unknown reference appear,
		// and the log line is what we investigate.
		h.log.Warn("webhook for unknown payment attempt", "provider_ref", event.ProviderRef)
	}

	writeJSON(w, nethttp.StatusOK, map[string]any{"status": "accepted", "updated": updated})
}

// validSignature checks the hex HMAC-SHA256 of the raw body against
// X-Signature, with an optional "sha256=" prefix.
func (h *handlers) validSignature(body []byte, signature string) bool {
	signature = strings.TrimSpace(signature)
	if signature == "" || h.cfg.WebhookSecret == "" {
		return false
	}

	mac := hmac.New(sha256.New, []byte(h.cfg.WebhookSecret))
	mac.Write(body)

	got, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return false
	}

	return hmac.Equal(mac.Sum(nil), got)
}
