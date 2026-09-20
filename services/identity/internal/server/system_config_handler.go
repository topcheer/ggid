package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// --- System Configuration ---

// handleSystemConfig handles GET/PUT /api/v1/system/config
// Reads or writes key-value system configuration from sys_config table.
// SECURITY: requires admin privileges — system config is tenant-wide.
func (h *HTTPHandler) handleSystemConfig(w http.ResponseWriter, r *http.Request) {
	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database not available"})
		return
	}

	// SECURITY: only admins can read or write system config.
	// X-Scopes is gateway-derived (stripped from client, set from verified JWT).
	// Never trust X-Is-Admin - it's a client-controllable header.
	// (#463 R260) delegate to the sb* canonical family (system:config is
	// the dedicated read vocabulary for this endpoint).
	scopes := r.Header.Get("X-Scopes")
	isAdmin := sbHasPlatformAdminScope(scopes) || sbScopeListed(scopes, "system:config")
	if !isAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin privileges required"})
		return
	}

	// SECURITY: require tenant context.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant context required"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.systemConfigGet(w, r)
	case http.MethodPut:
		h.systemConfigPut(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (h *HTTPHandler) systemConfigGet(w http.ResponseWriter, r *http.Request) {
	// SECURITY: system config contains sensitive global settings — restrict to platform:admin.
	// Use exact scope matching (comma-separated) to prevent substring bypass like "notplatform:admin".
	// (#463 R260) delegate to the sb* canonical family.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform:admin scope required"})
		return
	}
	// Fetch all config keys
	rows, err := h.svc.Pool().Query(r.Context(), `
		SELECT key, value::text, updated_at, COALESCE(updated_by::text, '')
		FROM sys_config ORDER BY key`)
	if err != nil {
		slog.Error("system config: query error", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query config"})
		return
	}
	defer rows.Close()

	config := map[string]any{}
	for rows.Next() {
		var key, valueStr, updatedBy string
		var updatedAt time.Time
		if err := rows.Scan(&key, &valueStr, &updatedAt, &updatedBy); err != nil {
			// (#863 R64) silent skip dropped config keys from a 200 response.
			slog.Error("system config: scan error", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "failed to load system config")
			return
		}
		var value any
		_ = json.Unmarshal([]byte(valueStr), &value)
		config[key] = map[string]any{
			"value":      value,
			"updated_at": updatedAt,
			"updated_by": updatedBy,
		}
	}
	if err := rows.Err(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load system config") // (#172 R69)
		return
	}

	writeJSON(w, http.StatusOK, config)
}

func (h *HTTPHandler) systemConfigPut(w http.ResponseWriter, r *http.Request) {
	// SECURITY: PUT requires platform:admin (GET allows tenant:admin)
	// (#463 R260) delegate to the sb* canonical family.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform:admin scope required"})
		return
	}
	var req map[string]any
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}

	updatedByStr := r.Header.Get("X-User-ID")
	var updatedBy *uuid.UUID
	if uid, err := uuid.Parse(updatedByStr); err == nil {
		updatedBy = &uid
	}

	// (#473 R265) Upsert semantics kept honest: a failed key fails the PUT
	// (upserts are idempotent, retry-safe). (#986 R68) One UNNEST round-trip
	// for the whole PUT instead of N serial Execs — and the single statement
	// is atomic, so a late failure leaves no partially-applied key set.
	keys := make([]string, 0, len(req))
	values := make([]string, 0, len(req))
	for key, value := range req {
		valueJSON, err := json.Marshal(value)
		if err != nil {
			slog.Error("system config: marshal error", "key", key, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "failed to persist key "+key)
			return
		}
		keys = append(keys, key)
		values = append(values, string(valueJSON))
	}
	var err error
	if updatedBy != nil {
		_, err = h.svc.Pool().Exec(r.Context(), `
			INSERT INTO sys_config (key, value, updated_by)
			SELECT k, v, $1 FROM UNNEST($2::text[], $3::jsonb[]) AS t(k, v)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW(), updated_by = EXCLUDED.updated_by`,
			*updatedBy, keys, values)
	} else {
		_, err = h.svc.Pool().Exec(r.Context(), `
			INSERT INTO sys_config (key, value)
			SELECT k, v FROM UNNEST($1::text[], $2::jsonb[]) AS t(k, v)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
			keys, values)
	}
	if err != nil {
		slog.Error("system config: upsert error", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to persist config")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "keys": getMapKeys(req)})
}

func getMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// GetWebAuthnConfig reads WebAuthn RP configuration from sys_config.
// Returns rp_id, rp_origins, rp_display_name with fallback to env vars.
// Used by auth service to dynamically configure WebAuthn without restart.
func GetWebAuthnConfig(pool QueryRower) (rpID string, rpOrigins []string, rpDisplayName string) {
	// Defaults
	rpDisplayName = "GGID"

	if pool == nil {
		return
	}

	var valueJSON string
	err := pool.QueryRow(`
		SELECT value::text FROM sys_config WHERE key = 'webauthn_config'`).Scan(&valueJSON)
	if err != nil {
		return // use defaults
	}

	var cfg struct {
		RPID          string   `json:"rp_id"`
		RPOrigins     []string `json:"rp_origins"`
		RPDisplayName string   `json:"rp_display_name"`
	}
	if err := json.Unmarshal([]byte(valueJSON), &cfg); err != nil {
		return
	}

	if cfg.RPID != "" {
		rpID = cfg.RPID
	}
	if len(cfg.RPOrigins) > 0 {
		rpOrigins = cfg.RPOrigins
	}
	if cfg.RPDisplayName != "" {
		rpDisplayName = cfg.RPDisplayName
	}
	return
}

// QueryRower is a minimal interface for DB query (pool or single connection).
type QueryRower interface {
	QueryRow(query string, args ...any) interface {
		Scan(dest ...any) error
	}
}
