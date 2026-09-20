package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// resourceCache is a read-through cache for resource allow lists (hot path).
var resourceCache sync.Map // clientID → map[string]bool

// SetAllowedResources configures allowed resources for a client.
// (#939 R52) ctx threaded - the PG leg used to pass nil (pgx panics).
func SetAllowedResources(ctx context.Context, clientID string, resources []string) {
	m := make(map[string]bool)
	for _, r := range resources {
		m[r] = true
	}
	resourceCache.Store(clientID, m)
	if mapRepoVar != nil {
		mapRepoVar.Store(ctx, "oauth_resource_allow", clientID, map[string]any{"resources": resources})
	}
}

// isResourceAllowed checks if a resource is allowed for a client.
func isResourceAllowed(ctx context.Context, clientID, resource string) bool {
	if v, ok := resourceCache.Load(clientID); ok {
		return v.(map[string]bool)[resource]
	}
	// Cache miss — try PG.
	if mapRepoVar != nil {
		if row, _ := mapRepoVar.Get(ctx, "oauth_resource_allow", clientID); row != nil {
			if resources, ok := row["resources"].([]any); ok {
				m := make(map[string]bool)
				for _, r := range resources {
					m[fmt.Sprintf("%v", r)] = true
				}
				resourceCache.Store(clientID, m)
				return m[resource]
			}
		}
	}
	return true // allow by default if no config
}

// POST /api/v1/oauth/resource-indicator — RFC 8707 resource indicator validation.
func handleResourceIndicator(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ClientID string `json:"client_id"`
		Resource string `json:"resource"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
		return
	}
	if req.ClientID == "" || req.Resource == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "client_id and resource are required"})
		return
	}
	allowed := isResourceAllowed(r.Context(), req.ClientID, req.Resource)
	writeJSON(w, http.StatusOK, map[string]any{"client_id": req.ClientID, "resource": req.Resource, "allowed": allowed})
}

// POST /api/v1/oauth/resource-allowed — configure allowed resources for a client.
func handleResourceAllowed(w http.ResponseWriter, r *http.Request) {
	// (R482 sa-50 F2) previously ANY authenticated caller could overwrite
	// the allowlist of ANY client_id (no gate, no ownership check, no
	// bounds) - sibling handlers (redirect_uri_validation_config) are
	// admin-gated; the gateway has no admin prefix for this route either.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ClientID  string   `json:"client_id"`
		Resources []string `json:"resources"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.ClientID == "" {
		writeJSONError(w, r, http.StatusBadRequest, "client_id is required")
		return
	}
	// (R482) bounds: the table + in-memory resourceCache are append-only
	// otherwise; every URI is linear-scanned on each token issuance once
	// isResourceAllowed is wired into the grant path.
	if len(req.Resources) > 100 {
		writeJSONError(w, r, http.StatusBadRequest, "resources allows at most 100 entries")
		return
	}
	for _, res := range req.Resources {
		if len(res) == 0 || len(res) > 512 {
			writeJSONError(w, r, http.StatusBadRequest, "resource entries must be 1-512 chars")
			return
		}
	}
	SetAllowedResources(r.Context(), req.ClientID, req.Resources)
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "client_id": req.ClientID, "resources": req.Resources, "updated_at": time.Now().UTC()})
}
