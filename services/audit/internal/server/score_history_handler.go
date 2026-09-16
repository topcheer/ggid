package httpserver

import (
	"net/http"
	"strconv"
	"strings"
)

// GET /api/v1/audit/compliance/score-history?framework=soc2&months=6
func (s *HTTPServer) handleScoreHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#778 R502) mirror compliance_mapping_handler.go:95 - the framework
	// key is normalized (TrimSpace+lower+32 cap) there; this sibling face
	// echoed arbitrary 1KB strings back and never matched "SOC2 "/"soc2 ".
	framework := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("framework")))
	if framework == "" {
		framework = "soc2"
	}
	if len(framework) > 32 {
		writeJSONError(w, http.StatusBadRequest, "framework too long")
		return
	}
	// months is bounded to a sane planning window; the old code accepted
	// -5 and 999999 alike.
	months, _ := strconv.Atoi(r.URL.Query().Get("months"))
	if months <= 0 || months > 36 {
		months = 6
	}
	history := []map[string]any{
		{"month": "2026-02", "score": 72, "covered": 5, "partial": 2, "gap": 0},
		{"month": "2026-03", "score": 76, "covered": 6, "partial": 1, "gap": 0},
		{"month": "2026-04", "score": 79, "covered": 6, "partial": 1, "gap": 0},
		{"month": "2026-05", "score": 83, "covered": 7, "partial": 0, "gap": 0},
		{"month": "2026-06", "score": 85, "covered": 7, "partial": 0, "gap": 0},
		{"month": "2026-07", "score": 88, "covered": 7, "partial": 0, "gap": 0},
	}
	writeJSON(w, http.StatusOK, map[string]any{"framework": framework, "months": months, "history": history, "trend": "improving", "current_score": 88, "previous_score": 85})
}
