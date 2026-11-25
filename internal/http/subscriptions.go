package http

import (
	nethttp "net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// nextPeriodEnd advances a billing period by one interval.
//
// Known rough edge: AddDate rolls 31 January into 3 March, so a month-end
// customer would be billed for two days too many. Week 4 clamps to the last day
// of the target month. It is called out here because it is exactly the kind of
// quiet bug that breaks invariant 1.
func nextPeriodEnd(start time.Time, interval string) time.Time {
	if interval == "year" {
		return start.AddDate(1, 0, 0)
	}
	return start.AddDate(0, 1, 0)
}

type createSubscriptionRequest struct {
	CustomerID  string     `json:"customer_id"`
	PlanID      string     `json:"plan_id"`
	Status      string     `json:"status"`
	PeriodStart *time.Time `json:"period_start"`
}

// createSubscription is written but not routed yet.
//
// The route lands with the customer and plan endpoints in week 4. Until the
// store side exists this validates the request, logs the period it would have
// created and answers 501 rather than pretending a subscription exists.
func (h *handlers) createSubscription(w nethttp.ResponseWriter, r *nethttp.Request) {
	var req createSubscriptionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_body", err.Error())
		return
	}

	if _, err := uuid.Parse(strings.TrimSpace(req.CustomerID)); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_customer_id", "customer_id must be a uuid")
		return
	}
	if _, err := uuid.Parse(strings.TrimSpace(req.PlanID)); err != nil {
		writeErr(w, nethttp.StatusBadRequest, "invalid_plan_id", "plan_id must be a uuid")
		return
	}

	switch req.Status {
	case "trialing", "active", "past_due", "canceled":
	default:
		writeErr(w, nethttp.StatusBadRequest, "invalid_status",
			"status must be trialing, active, past_due or canceled")
		return
	}

	start := time.Now().UTC()
	if req.PeriodStart != nil {
		start = req.PeriodStart.UTC()
	}

	h.log.Info("subscription create requested but not implemented",
		"customer_id", req.CustomerID,
		"plan_id", req.PlanID,
		"period_start", start,
		"period_end", nextPeriodEnd(start, "month"),
	)

	writeErr(w, nethttp.StatusNotImplemented, "not_implemented", "subscription writes land in week 4")
}
