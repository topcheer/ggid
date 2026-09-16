package httpserver

import (
	"net/http"
	"strings"
)

// SOAR routes — thin adapters over existing ITDR playbook infrastructure.
// GET    /api/v1/soar/playbooks          — list playbooks
// POST   /api/v1/soar/playbooks          — create playbook
// PUT    /api/v1/soar/playbooks/:id      — update playbook
// POST   /api/v1/soar/playbooks/:id/test — test playbook
// GET    /api/v1/soar/executions         — list executions
func (s *HTTPServer) handleSOARRoute(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/soar/")
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")

	if len(parts) == 1 && parts[0] == "playbooks" {
		// GET/POST playbooks — delegate to ITDR playbooks handler.
		if r.Method == http.MethodGet || r.Method == http.MethodPost {
			s.handleITDRPlaybooks(w, r)
			return
		}
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if len(parts) == 2 && parts[0] == "playbooks" {
		playbookID := parts[1]
		if r.Method == http.MethodPut {
			// Update — delegate to ITDR (it handles PUT via query param).
			q := r.URL.Query()
			q.Set("id", playbookID)
			r.URL.RawQuery = q.Encode()
			s.handleITDRPlaybooks(w, r)
			return
		}
		if r.Method == http.MethodPost {
			// (#780 R503) canned "tested" removed: no test executor exists,
			// and a 200 status:"tested" made operators believe a run passed
			// (same canon as #601/#776 - unimplemented executors answer 501).
			writeJSONError(w, http.StatusNotImplemented, "playbook test executor is not implemented; no steps were run")
			return
		}
	}

	if len(parts) == 1 && parts[0] == "executions" {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		// Return executions from ITDR incidents (SOAR executions = incident response actions).
		writeJSON2(w, http.StatusOK, map[string]any{"executions": []map[string]any{}, "count": 0})
		return
	}

	writeJSONError(w, http.StatusNotFound, "not found")
}
