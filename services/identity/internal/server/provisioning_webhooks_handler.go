package server

import (
	"encoding/json"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// provisioningWebhook configures outbound webhooks for IdP provisioning callbacks.
type provisioningWebhook struct {
	ID        string   `json:"id"`
	TenantID  string   `json:"tenant_id"`
	URL       string   `json:"url"`
	Events    []string `json:"events"`           // user.created, user.updated, user.deactivated, user.deleted
	Secret    string   `json:"secret,omitempty"` // plaintext, returned exactly once on create
	Active    bool     `json:"active"`
	CreatedAt string   `json:"created_at"`
}

// POST   /api/v1/users/provisioning-webhooks — create a webhook
// GET    /api/v1/users/provisioning-webhooks — list webhooks
// DELETE /api/v1/users/provisioning-webhooks?id=X — delete a webhook
//
// (#53 batch-3 part-2) Wired to the webhook_endpoints table (migration 050 +
// 065 tenant column). The R24/R25 501 honest-failure guard is gone: writes
// now persist. Wire changes vs the pre-501 stub, declared deliberately:
//   - secret is SERVER-GENERATED (client-supplied secret is ignored) and only
//     its SHA-256 hash is stored — plaintext returns exactly once in the 201
//     (mirrors audit-webhooks #195 R76);
//   - tenant comes from the JWT context, not a client header.
func (h *HTTPHandler) handleProvisioningWebhooks(w http.ResponseWriter, r *http.Request) {
	// SECURITY: tenant from gateway-verified JWT context, not client header.
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		writeJSONError(w, http.StatusUnauthorized, "authentication and tenant context required")
		return
	}
	tenantID := tc.TenantID
	// (#448 R236 sa-99) webhook config is admin surface: a registered
	// callback receives user-event payloads (PII channel) and DELETE removes
	// ops integrations - mutations require admin scope (GET stays readable).
	isAdmin := sbHasAdminScope(r.Header.Get("X-Scopes"))

	switch r.Method {
	case http.MethodPost:
		if !isAdmin {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			URL    string   `json:"url"`
			Events []string `json:"events"`
			Secret string   `json:"secret"` // ignored: server-generated (see header comment)
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.URL == "" {
			writeJSONError(w, http.StatusBadRequest, "url is required")
			return
		}
		// SSRF gate (same policy as audit webhooks).
		if err := validateAuditWebhookURL(req.URL); err != nil {
			// (#447 R235 sa-96) curated message - do not forward raw internal
			// error text onto the wire.
			writeJSONError(w, http.StatusBadRequest, "invalid webhook URL")
			return
		}
		if len(req.Events) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many events (max 32)")
			return
		}
		for _, ev := range req.Events {
			if len(ev) > 64 {
				writeJSONError(w, http.StatusBadRequest, "event names must be at most 64 characters")
				return
			}
		}
		if len(req.Events) == 0 {
			req.Events = []string{"user.created", "user.updated", "user.deactivated"}
		}

		validEvents := map[string]bool{
			"user.created": true, "user.updated": true, "user.deactivated": true,
			"user.deleted": true, "user.reactivated": true, "user.role_changed": true,
			// (#53 R234 sa-93 P2) console settings/webhooks page and
			// docs/webhook-guide.md offer user.suspended - rejecting it with
			// 400 broke the documented contract.
			"user.suspended": true,
		}
		for _, e := range req.Events {
			if !validEvents[e] {
				writeJSONError(w, http.StatusBadRequest, "unsupported event type: "+e)
				return
			}
		}

		// (#280 doctrine) request-level validation above; infra readiness
		// second - a missing store is an honest 503, not a fake success.
		if !h.provisioningWebhookStoreReady() {
			writeJSONError(w, http.StatusServiceUnavailable, "provisioning webhook store unavailable")
			return
		}

		rec := &provisioningWebhookRecord{
			TenantID: tenantID,
			URL:      req.URL,
			Events:   req.Events,
			Enabled:  true,
		}
		secret, err := h.provisioningWebhookRepo.Create(r.Context(), rec)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to persist webhook")
			return
		}

		writeJSON(w, http.StatusCreated, &provisioningWebhook{
			ID:        rec.ID,
			TenantID:  tenantID.String(),
			URL:       rec.URL,
			Events:    rec.Events,
			Secret:    secret,
			Active:    true,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		})

	case http.MethodGet:
		if !h.provisioningWebhookStoreReady() {
			writeJSONError(w, http.StatusServiceUnavailable, "provisioning webhook store unavailable")
			return
		}
		recs, err := h.provisioningWebhookRepo.List(r.Context(), tenantID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list webhooks")
			return
		}
		result := make([]*provisioningWebhook, 0, len(recs))
		for _, rec := range recs {
			result = append(result, &provisioningWebhook{
				ID:        rec.ID,
				TenantID:  tenantID.String(),
				URL:       rec.URL,
				Events:    rec.Events,
				Active:    rec.Enabled,
				CreatedAt: rec.CreatedAt.UTC().Format(time.RFC3339),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"webhooks": result,
			"total":    len(result),
		})

	case http.MethodDelete:
		if !isAdmin {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id query parameter is required")
			return
		}
		if _, err := uuid.Parse(id); err != nil {
			writeJSONError(w, http.StatusBadRequest, "id must be a UUID")
			return
		}
		if !h.provisioningWebhookStoreReady() {
			writeJSONError(w, http.StatusServiceUnavailable, "provisioning webhook store unavailable")
			return
		}
		found, err := h.provisioningWebhookRepo.Delete(r.Context(), id, tenantID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to delete webhook")
			return
		}
		if !found {
			writeJSONError(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted": true,
			"id":      id,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// provisioningWebhookStoreReady reports whether the persisted webhook store
// is wired to a live pool.
func (h *HTTPHandler) provisioningWebhookStoreReady() bool {
	return h.provisioningWebhookRepo != nil && h.provisioningWebhookRepo.pool != nil
}
