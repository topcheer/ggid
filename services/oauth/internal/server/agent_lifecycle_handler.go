package server

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// (#330 R143) Agent lifecycle view. This was a fabricated-data stub:
// hardcoded 'service-agent-<id>' names, fixed timestamps, invented
// behavioral alerts (ba-001 'unusual_scope_request', ba-002
// 'off_hours_activity') and a fictional RequestRate24h of 4820 for ANY
// agent id - admins saw fiction presented as governance telemetry. Per
// the 'fabricated API -> honest 501' precedent it now fails honestly
// until a real data source is wired.
func handleAgentLifecycle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Path shape: /api/v1/oauth/agents/{agentID}/<sub> - after Split,
	// parts[0]="" then api,v1,oauth,agents,agentID,sub - the agent id is
	// parts[5]. (The old stub read parts[4], the literal "agents", for
	// EVERY call - every response was labeled with agent id "agents".)
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 6 || parts[5] == "" {
		writeJSONError(w, r, http.StatusBadRequest, "missing agent id")
		return
	}
	if _, err := uuid.Parse(parts[5]); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid agent id (must be UUID)")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"agent lifecycle tracking is not implemented; this endpoint previously returned fabricated demo data")
}
