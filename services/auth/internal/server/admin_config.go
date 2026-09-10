package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/ggid/ggid/pkg/sysconfig"
)

// handleAdminConfig handles GET/PUT for system configuration.
// GET  /api/v1/admin/config          — list all config keys
// PUT  /api/v1/admin/config/{key}    — update a config key
// POST /api/v1/admin/config/{key}/reset — reset a key to default
func (h *Handler) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	// (#410 R211) config writes are admin territory: auth.max_attempts,
	// session_timeout_minutes, gateway.rate_limit_tokens are tenant-wide
	// security baselines - the ungated PUT/reset let any authenticated
	// user weaken them (4th instance of the #409 family; identity's
	// system_config_handler gates the same sys_config table).
	if r.Method != http.MethodGet && !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID := tenantIDFromRequest(r)

	// GET — list all
	if r.Method == http.MethodGet {
		keys := h.sysconfigStore.GetAll(tenantID)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"config": keys,
			"total":  len(keys),
		})
		return
	}

	// PUT — update single key
	if r.Method == http.MethodPut {
		key := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/config/")
		key = strings.TrimSuffix(key, "/")
		if key == "" || key == "/api/v1/admin/config" {
			writeError(w, http.StatusBadRequest, "config key required in path")
			return
		}

		var body struct {
			Value string `json:"value"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if body.Value == "" {
			writeError(w, http.StatusBadRequest, "value is required")
			return
		}

		if err := h.sysconfigStore.Set(r.Context(), tenantID, key, body.Value); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update config")
			return
		}

		// Return updated config
		cfg := h.sysconfigStore.Get(tenantID)
		keys := sysconfig.AllKeys(cfg)
		for _, k := range keys {
			if k.Key == key {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"message": "config updated",
					"key":     k,
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": "config updated", "key": key})
		return
	}

	// POST — reset to default
	if r.Method == http.MethodPost {
		key := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/config/")
		key = strings.TrimSuffix(key, "/reset")
		if key == "" {
			writeError(w, http.StatusBadRequest, "config key required")
			return
		}

		if err := h.sysconfigStore.Reset(r.Context(), tenantID, key); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to reset config")
			return
		}

		writeJSON(w, http.StatusOK, map[string]string{
			"message": "config reset to default",
			"key":     key,
		})
		return
	}

	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// tenantIDFromRequest extracts the tenant ID from the X-Tenant-ID header
// or GGID_TENANT_ID env. No hardcoded fallback — callers must handle empty.
func tenantIDFromRequest(r *http.Request) string {
	tenantID := r.Header.Get("X-Tenant-ID")
	if tenantID != "" {
		return tenantID
	}
	return os.Getenv("GGID_TENANT_ID")
}
