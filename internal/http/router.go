// Package http is the JSON API: validation, tenant extraction and status codes.
// Every query lives in internal/store.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/iboldorg/tally/internal/config"
	"github.com/iboldorg/tally/internal/store"
)

// handlers carries the three things every endpoint needs and nothing else.
type handlers struct {
	store *store.Store
	log   *slog.Logger
	cfg   config.Config
}

// NewRouter wires the API.
//
// Routes that touch tenant data sit behind requireTenant. The provider webhook
// does not, because a callback from the payment provider carries no tenant
// identity of its own — its HMAC signature is the authentication.
func NewRouter(st *store.Store, log *slog.Logger, cfg config.Config) nethttp.Handler {
	h := &handlers{store: st, log: log, cfg: cfg}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(requestLogger(log))
	r.Use(middleware.Recoverer)

	r.Get("/healthz", healthz)
	r.Get("/readyz", h.readyz)

	r.Route("/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(requireTenant)

			r.Post("/invoices", h.createInvoice)
			r.Get("/invoices/{id}", h.getInvoice)
			r.Post("/invoices/{id}/lines", h.addInvoiceLine)
			r.Post("/payment-attempts", h.createPaymentAttempt)
		})

		// Outside the tenant group on purpose: see the doc comment above.
		r.Post("/webhooks/provider", h.providerWebhook)
	})

	return r
}

// healthz is liveness only: if the process can answer, it is alive. It never
// touches a dependency, so a Postgres blip cannot cause a container restart.
func healthz(w nethttp.ResponseWriter, _ *nethttp.Request) {
	writeJSON(w, nethttp.StatusOK, map[string]string{"status": "ok"})
}

// readyz is the deploy gate: both dependencies must answer within 2 seconds.
func (h *handlers) readyz(w nethttp.ResponseWriter, r *nethttp.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := h.store.Ready(ctx); err != nil {
		h.log.Warn("readiness check failed", "err", err)
		writeErr(w, nethttp.StatusServiceUnavailable, "not_ready", "a dependency is unavailable")
		return
	}

	writeJSON(w, nethttp.StatusOK, map[string]string{"status": "ready"})
}

func requestLogger(log *slog.Logger) func(nethttp.Handler) nethttp.Handler {
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w, status: nethttp.StatusOK}

			next.ServeHTTP(sw, r)

			log.Info("request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", sw.status,
				"bytes", sw.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
				"request_id", middleware.GetReqID(r.Context()),
			)
		})
	}
}

type statusWriter struct {
	nethttp.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

type tenantCtxKey struct{}

// requireTenant resolves the caller's tenant from X-Tenant-ID.
//
// This is a stand-in for real authentication, not authentication. It exists so
// that every tenant-scoped handler has a tenant to pass to the store; replacing
// it with API keys later changes this middleware and nothing else.
func requireTenant(next nethttp.Handler) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		raw := strings.TrimSpace(r.Header.Get("X-Tenant-ID"))
		if raw == "" {
			writeErr(w, nethttp.StatusBadRequest, "tenant_required", "X-Tenant-ID header is required")
			return
		}

		tenantID, err := uuid.Parse(raw)
		if err != nil || tenantID == uuid.Nil {
			writeErr(w, nethttp.StatusBadRequest, "tenant_invalid", "X-Tenant-ID must be a uuid")
			return
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tenantCtxKey{}, tenantID)))
	})
}

// tenantID returns the tenant resolved by requireTenant. Handlers only run
// behind that middleware, so a zero uuid here is a programming error, not a
// request we can recover from.
func tenantID(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(tenantCtxKey{}).(uuid.UUID)
	return id
}

// writeStoreError turns a store error into a response. Missing and
// not-yours are the same 404 on purpose.
func (h *handlers) writeStoreError(w nethttp.ResponseWriter, err error, action string) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, nethttp.StatusNotFound, "not_found", "resource not found")
		return
	}

	h.log.Error(action, "err", err)
	writeErr(w, nethttp.StatusInternalServerError, "internal_error", "internal error")
}

func writeJSON(w nethttp.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		// Only reachable if a response type stops being marshalable, which is a
		// bug in this package rather than in the request.
		nethttp.Error(w, `{"error":{"code":"internal_error","message":"response could not be encoded"}}`,
			nethttp.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeErr(w nethttp.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

// decodeJSON reads exactly one JSON object, rejects unknown fields and caps the
// body at 1 MiB.
func decodeJSON(w nethttp.ResponseWriter, r *nethttp.Request, dst any) error {
	r.Body = nethttp.MaxBytesReader(w, r.Body, 1<<20)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("body must contain a single JSON object")
	}

	return nil
}
