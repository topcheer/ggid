package server

import (
	"net/http"
)

// GET /api/v1/oauth/scope-delegation?token=X
func handleScopeDelegation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token required"})
		return
	}
	// (#664 R56) 501 honest failure per the #330 canon: this face previously
	// returned a hardcoded fabricated delegation chain for ANY non-empty
	// token (misleading security-audit surfaces) plus echoed the caller's
	// first 8 token characters. No real delegation store exists behind it.
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error":  "not_implemented",
		"reason": "scope delegation chain retrieval is not implemented",
	})
}
