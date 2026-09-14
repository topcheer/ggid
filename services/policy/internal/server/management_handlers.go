package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// GET /api/v1/policies/permissions/tree?node_id=X
func (s *HTTPServer) handlePermissionTree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tree":    []any{},
		"message": "permission inheritance tree — use service.PermissionTree for queries",
	})
}

// --- Rate limit per-tenant config ---
type tenantRateLimit struct {
	mu     sync.RWMutex
	config map[string]any
}

var globalRateLimits = &tenantRateLimit{config: map[string]any{
	"default_rpm":   100,
	"default_burst": 20,
	"per_tenant":    map[string]any{},
}}

func (s *HTTPServer) handleRateLimits(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		globalRateLimits.mu.RLock()
		// (#648 R51) the R47 "snapshot" aliased the live map, not a copy:
		// encoding it post-release raced a concurrent PUT writing the same
		// map - concurrent map iteration and map write = process-fatal.
		// Copy under the lock (the PUT response path already did).
		snapshot := make(map[string]any, len(globalRateLimits.config))
		for k, v := range globalRateLimits.config {
			snapshot[k] = v
		}
		globalRateLimits.mu.RUnlock()
		writeJSON(w, http.StatusOK, snapshot)
	case http.MethodPut:
		// (#606 R36) gates first: this was the ONLY ungated mutation in
		// the policy mux after #600 (hasAdminScopeAny + tenant header,
		// same double gate canon).
		if !hasAdminScopeAny(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required") // (#634 R46) typed envelope
			return
		}
		if r.Header.Get("X-Tenant-ID") == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required") // (#634 R46) typed envelope
			return
		}
		var req map[string]any
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		// (#606 R36) #603 third twin: this endpoint had NO floor, NO
		// ceiling - any key/value pair persisted (negative or 1e9 rpm =
		// limiter disabled). Allowlist known keys; clamp numeric values.
		allowed := map[string]bool{"default_rpm": true, "default_burst": true, "per_tenant": true}
		for k := range req {
			if !allowed[k] {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown rate limit key: " + k})
				return
			}
		}
		if v, ok := req["default_rpm"].(float64); ok {
			if v <= 0 {
				v = 100
			}
			if v > 100000 {
				v = 100000
			}
			req["default_rpm"] = v
		}
		if v, ok := req["default_burst"].(float64); ok {
			if v <= 0 {
				v = 20
			}
			if v > 10000 {
				v = 10000
			}
			req["default_burst"] = v
		}
		globalRateLimits.mu.Lock()
		for k, v := range req {
			globalRateLimits.config[k] = v
		}
		out := make(map[string]any, len(globalRateLimits.config))
		for k, v := range globalRateLimits.config {
			out[k] = v
		}
		globalRateLimits.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "config": out})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

var _ = uuid.Nil
var _ = time.Now
