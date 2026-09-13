package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"net/url"
)

type EventSubscription struct {
	ID          string         `json:"id"`
	Filter      map[string]any `json:"filter"`
	CallbackURL string         `json:"callback_url,omitempty"`
	Delivery    string         `json:"delivery"` // callback, sse
	Active      bool           `json:"active"`
	CreatedAt   time.Time      `json:"created_at"`
}

// POST /api/v1/audit/events/subscribe
// DELETE /api/v1/audit/events/subscribe/{id}
func (s *HTTPServer) handleEventSubscription(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Filter      map[string]any `json:"filter"`
			CallbackURL string         `json:"callback_url"`
			Delivery    string         `json:"delivery"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Delivery == "" {
			req.Delivery = "sse"
		}
		// (#91 R40) SECURITY: delivery is a closed enum - free text used to
		// be stored verbatim.
		if req.Delivery != "sse" && req.Delivery != "callback" {
			writeJSONError(w, http.StatusBadRequest, "delivery must be sse or callback")
			return
		}
		// (#91 R40) SECURITY: callback delivery requires a validated URL -
		// the value is persisted and any future dispatcher would fetch it
		// (SSRF). Reuse the sibling alert-webhook validator (http/https
		// only, loopback/private/link-local blocked, DNS re-checked).
		if req.Delivery == "callback" {
			if req.CallbackURL == "" {
				writeJSONError(w, http.StatusBadRequest, "callback_url required for callback delivery")
				return
			}
			if err := validateWebhookURL(req.CallbackURL); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid callback_url: "+err.Error())
				return
			}
		}
		// (#91 R40) filter is persisted JSONB - cap its size.
		if len(req.Filter) > 32 {
			writeJSONError(w, http.StatusBadRequest, "filter exceeds 32 keys")
			return
		}
		// (#467 R261) the stored URL later drives webhook delivery -
		// require an http(s) scheme and cap its length (empty is fine:
		// sse delivery needs no URL; the callback enum branch above
		// already rejects callback-without-url).
		if req.CallbackURL != "" {
			if u, uerr := url.ParseRequestURI(req.CallbackURL); uerr != nil || (u.Scheme != "http" && u.Scheme != "https") || len(req.CallbackURL) > 2048 {
				writeJSONError(w, http.StatusBadRequest, "callback_url must be a valid http(s) URL (max 2048 chars)")
				return
			}
		}
		sub := &EventSubscription{ID: uuid.New().String(), Filter: req.Filter, CallbackURL: req.CallbackURL, Delivery: req.Delivery, Active: true, CreatedAt: time.Now().UTC()}
		if s.memMapRepo2 != nil {
			s.memMapRepo2.StoreJSON(r.Context(), "audit_event_subscriptions", sub.ID, map[string]any{
				"id":           sub.ID,
				"filter":       sub.Filter,
				"callback_url": sub.CallbackURL,
				"delivery":     sub.Delivery,
				"active":       sub.Active,
				"created_at":   sub.CreatedAt,
				"tenant_id":    r.Header.Get("X-Tenant-ID"),
			})
		}
		writeJSON(w, http.StatusCreated, sub)
		return
	}
	if r.Method == http.MethodDelete {
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/events/subscribe/")
		callerTenant := r.Header.Get("X-Tenant-ID")
		if callerTenant == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		// SECURITY: verify subscription belongs to caller's tenant
		if s.memMapRepo2 != nil {
			rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_event_subscriptions", callerTenant, 1000)
			if err != nil {
				// (#621 R42) error was dropped: DB fault fabricated an empty 200
				// subscriptions list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load subscriptions")
				return
			}
			var found map[string]any
			for _, row := range rows {
				if amGetString(row, "id") == id {
					found = row
					break
				}
			}
			if found == nil {
				writeJSONError(w, http.StatusNotFound, "subscription not found")
				return
			}
			if wtid, ok := found["tenant_id"].(string); !ok || wtid != callerTenant {
				writeJSONError(w, http.StatusNotFound, "subscription not found")
				return
			}
			// (#502 R289) the delete error was discarded and 204 was written
			// unconditionally - a failed unsubscribe kept delivering events.
			if derr := s.memMapRepo2.DeleteJSON(r.Context(), "audit_event_subscriptions", id); derr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to delete subscription")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}
