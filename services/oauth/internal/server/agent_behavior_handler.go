package server

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// (#330 R143) Agent behavior analysis. This was a fabricated-data stub:
// invented baseline/current profiles, a fictional DeviationScore of 0.78
// with fabricated critical alerts (aa-001..aa-004) and
// SuspendRecommended=true for ANY agent id - an admin acting on this
// 'telemetry' would suspend agents based on fiction. Per the 'fabricated
// API -> honest 501' precedent it now fails honestly until a real
// analytics source is wired.
func handleAgentBehavior(w http.ResponseWriter, r *http.Request) {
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
		"agent behavior analysis is not implemented; this endpoint previously returned fabricated demo data")
}
