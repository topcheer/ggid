package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// (#330 R143) Agent consent governance API. This was a fabricated-data
// stub: GET returned hardcoded demo consent requests/history for ANY agent
// id (admins saw fictional authorization data), and POST wrote verbatim
// scopes into a process-global write-only sync.Map with an
// attacker-controlled triple key (path agentID unvalidated, body fields
// unchecked) - no reader ever existed (git log -S), so it was pure
// unbounded memory growth. Per the 'fabricated API -> honest 501'
// precedent, both arms now fail honestly until the real consent store
// (pgConsentStore -> consent_records, wired for /oauth/authorize's remembered
// consent; agent consent is a different record type) is wired for agents.
func handleAgentConsent(w http.ResponseWriter, r *http.Request) {
	// Path shape: /api/v1/oauth/agents/{agentID}/consent - after Split
	// the agent id is parts[5]. (The old stub read parts[4], the literal
	// "agents", for EVERY call.)
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 6 || parts[5] == "" {
		writeJSONError(w, r, http.StatusBadRequest, "missing agent id")
		return
	}
	if _, err := uuid.Parse(parts[5]); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid agent id (must be UUID)")
		return
	}

	switch r.Method {
	case http.MethodGet:
		writeJSONError(w, r, http.StatusNotImplemented,
			"agent consent tracking is not implemented; this endpoint previously returned fabricated demo data")
	case http.MethodPost:
		var req struct {
			Action    string   `json:"action"`
			RequestID string   `json:"request_id"`
			UserID    string   `json:"user_id"`
			Scopes    []string `json:"scopes"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
		writeJSONError(w, r, http.StatusNotImplemented,
			"agent consent recording is not implemented; the previous implementation stored entries that nothing ever read")
	default:
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
