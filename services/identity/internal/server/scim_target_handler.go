package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// SCIMTarget defines an outbound SCIM provisioning target.
type SCIMTarget struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	TenantID   string     `json:"tenant_id"`
	BaseURL    string     `json:"base_url"`
	AuthType   string     `json:"auth_type"` // bearer, basic, oauth
	AuthToken  string     `json:"-"`         // never expose
	Enabled    bool       `json:"enabled"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// SCIMSyncLogEntry records a sync operation.
type SCIMSyncLogEntry struct {
	ID         string    `json:"id"`
	TargetID   string    `json:"target_id"`
	EventType  string    `json:"event_type"`
	ResourceID string    `json:"resource_id"`
	Status     string    `json:"status"`
	SyncedAt   time.Time `json:"synced_at"`
}

// GET /api/v1/scim/targets
// POST /api/v1/scim/targets
// POST /api/v1/scim/sync/:target
// GET /api/v1/scim/sync/log
func (h *HTTPHandler) handleSCIMTargets(w http.ResponseWriter, r *http.Request) {
	// (#266 R108) /api/v1/scim/* is not under the gateway admin prefixes -
	// the in-service gate is the only authorization. Also binds every row
	// to the CALLER's tenant: the old Store trusted the body's tenant_id
	// (planting rows into another tenant's namespace was masked only by the
	// dead-persistence bug this change fixes).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, terr := ggidtenant.FromContext(r.Context())
	if terr != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req SCIMTarget
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Name == "" || req.BaseURL == "" {
			writeJSONError(w, http.StatusBadRequest, "name and base_url required")
			return
		}
		req.ID = uuid.New().String()
		req.Enabled = true
		req.CreatedAt = time.Now().UTC()
		// (#266 R108) overwrite, never trust, the body's tenant_id.
		req.TenantID = tc.TenantID.String()
		if h.identityPolicyMap != nil {
			if err := h.identityPolicyMap.StoreWithTenant(r.Context(), "scim_targets", req.ID, tc.TenantID, map[string]any{
				"name": req.Name, "tenant_id": req.TenantID, "base_url": req.BaseURL,
				"auth_type": req.AuthType, "enabled": req.Enabled,
			}); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist target")
				return
			}
		}
		writeJSON(w, http.StatusCreated, req)
	case http.MethodGet:
		var targets []map[string]any
		if h.identityPolicyMap != nil {
			rows, lerr := h.identityPolicyMap.ListForTenant(r.Context(), "scim_targets", tc.TenantID)
			if lerr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list scim targets")
				return
			}
			targets = rows
		}
		if targets == nil {
			targets = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"targets": targets, "count": len(targets)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) handleSCIMSyncTarget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#266 R108) admin gate on the sync trigger too - sa-155 caught this
	// endpoint missing the gate its sibling endpoints got.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	targetID := strings.TrimPrefix(r.URL.Path, "/api/v1/scim/sync/")
	if targetID == "" {
		writeJSONError(w, http.StatusBadRequest, "target id required")
		return
	}
	// (#266 R108) sync is still simulated (no SCIM client call) - see the
	// #53 fabricated-stub ledger; the log row below now records what the
	// simulation actually did, bound to the caller's tenant.
	now := time.Now().UTC()
	if h.identityPolicyMap != nil {
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "tenant context required")
			return
		}
		logID := uuid.New().String()
		h.identityPolicyMap.StoreWithTenant(r.Context(), "scim_sync_log", logID, tc.TenantID, map[string]any{
			"target_id": targetID, "event_type": "full_sync",
			"status": "completed", "synced_at": now,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "synced", "target_id": targetID,
		"synced_at": now, "users_synced": 0, "groups_synced": 0,
	})
}

func (h *HTTPHandler) handleSCIMSyncLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#266 R108) admin gate + tenant-scoped log (was platform-wide).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, terr := ggidtenant.FromContext(r.Context())
	if terr != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	var log []map[string]any
	if h.identityPolicyMap != nil {
		rows, lerr := h.identityPolicyMap.ListForTenant(r.Context(), "scim_sync_log", tc.TenantID)
		if lerr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list sync log")
			return
		}
		log = rows
	}
	if log == nil {
		log = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"log": log, "count": len(log)})
}
