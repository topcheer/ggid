package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

type ComplianceGap struct {
	ID              string     `json:"id"`
	Framework       string     `json:"framework"`
	ControlID       string     `json:"control_id"`
	GapDescription  string     `json:"gap_description"`
	RemediationPlan string     `json:"remediation_plan"`
	Owner           string     `json:"owner"`
	DueDate         *time.Time `json:"due_date,omitempty"`
	Status          string     `json:"status"` // open, in_progress, resolved, remediated, accepted_risk (#636)
}

var (
	gapMu sync.RWMutex
	gaps  = []ComplianceGap{
		{ID: "gap-001", Framework: "soc2", ControlID: "CC6.5", GapDescription: "Data at rest encryption not enabled for all databases", RemediationPlan: "Enable AES-256 on all PostgreSQL instances", Owner: "devops", Status: "in_progress"},
		{ID: "gap-002", Framework: "soc2", ControlID: "CC8.1", GapDescription: "Change management lacks formal approval workflow", RemediationPlan: "Implement GitOps approval gates", Owner: "engineering", Status: "open"},
		{ID: "gap-003", Framework: "gdpr", ControlID: "Art.17", GapDescription: "Right to erasure automation incomplete", RemediationPlan: "Complete GDPR forget endpoint integration", Owner: "backend", Status: "resolved"},
	}
)

// GET /api/v1/audit/compliance/gaps?framework=soc2
// POST /api/v1/audit/compliance/gaps/{id}/update
func (s *HTTPServer) handleComplianceGaps(w http.ResponseWriter, r *http.Request) {
	// (#672 R59) the #635 canon: sibling config faces in this service gate
	// with platformAdminScope (compliance_config, alert_evaluation_config)
	// while this face had ZERO gate - and the gaps list is a GLOBAL single
	// table (no tenant dimension), so any caller reaching the route could
	// read cross-tenant gap detail AND mutate any gap's status.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method == http.MethodGet {
		framework := r.URL.Query().Get("framework")
		gapMu.RLock()
		result := []ComplianceGap{}
		for _, g := range gaps {
			if framework != "" && g.Framework != framework {
				continue
			}
			result = append(result, g)
		}
		gapMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"gaps": result, "count": len(result)})
		return
	}

	// (#636 R47) the console update flow PATCHes /gaps/{id} - the handler
	// only answered POST, so every console status change 405'd. PATCH now
	// takes the same update path as the legacy POST .../gaps/{id}/update.
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		// Update gap status
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		gapID := ""
		// (#636 R47) parts[4] was always the literal "gaps" segment for
		// every registered shape - gapID was the constant "gaps", the
		// match loop never hit, and unknown ids answered a silent no-op
		// 200 "updated". The gap id lives at index 5.
		if len(parts) >= 6 {
			gapID = parts[5]
		}
		if gapID == "" {
			writeJSONError(w, http.StatusBadRequest, "gap id required")
			return
		}
		var req struct {
			Status string `json:"status"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#490 R279) status was free-text while the documented vocab is
		// open|in_progress|resolved - a typo'd value stored a state no
		// consumer branch ever matches (stuck-record semantics).
		// (#636 R47) the console union (compliance-gaps/page.tsx:16)
		// also offers remediated + accepted_risk - closing the set
		// without them rejected every console dropdown value (#633
		// erasure lesson).
		switch req.Status {
		case "open", "in_progress", "resolved", "remediated", "accepted_risk":
		default:
			writeJSONError(w, http.StatusBadRequest, "status must be open|in_progress|resolved|remediated|accepted_risk")
			return
		}
		gapMu.Lock()
		found := false
		for i := range gaps {
			if gaps[i].ID == gapID {
				gaps[i].Status = req.Status
				found = true
				break
			}
		}
		gapMu.Unlock()
		if !found {
			// (#636 R47) fabricated success on unknown ids is the #622
			// family: honest 404.
			writeJSONError(w, http.StatusNotFound, "gap not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "gap_id": gapID, "new_status": req.Status})
		return
	}

	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}
