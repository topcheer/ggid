package server

import (
	"net/http"
	"time"
)

// WASMPlugin represents a WebAssembly plugin.
type WASMPlugin struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	Status    string    `json:"status"` // enabled, disabled
	Size      int64     `json:"size_bytes"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
}

// GET /api/v1/plugins — list plugins
// POST /api/v1/plugins/upload — upload plugin
// POST /api/v1/plugins/:name/enable
// POST /api/v1/plugins/:name/disable
// DELETE /api/v1/plugins/:name
func (h *HTTPHandler) handlePluginsRoute(w http.ResponseWriter, r *http.Request) {
	// (#910/#911 R42) plugin lifecycle is code-execution grade: the old
	// body had NO in-service gate and fabricated success on every mutation
	// (201 "enabled" on upload, 200 "enabled"/"disabled" on toggle, 204 on
	// delete) with zero storage. The real WASM runtime (wazero) lives in
	// the gateway middleware, not identity. Platform-admin gate first,
	// then honest 501 for mutations; the GET list stays an honest empty
	// stub (no engine, no rows to lie about).
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	path := r.URL.Path
	if path == "/api/v1/plugins" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"plugins": []WASMPlugin{}, "count": 0})
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "plugin management is not implemented in identity; the WASM runtime (wazero) lives in the gateway")
}
