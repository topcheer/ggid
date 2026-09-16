package httpserver

import (
	"net/http"
	"strconv"
	"strings"
)

// GET /api/v1/audit/compliance/score-history?framework=soc2&months=6
//
// (#754 R33) the #778 parameter faces (framework normalization, months
// clamp) are kept and pinned by canned_metrics_r502_test.go, but the
// hardcoded history (72/76/88 with "trend: improving") was never computed
// from anything - fabricated compliance scores are worse than absence
// (same canon as the #750/#776 sibling faces). Explicit empty state until
// a real scoring source exists (issue option: "接真repo查询或显式空态").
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
		writeJSONError(w, http.StatusBadRequest, "invalid framework")
		return
	}
	// months is bounded to a sane planning window; the old code accepted
	// -5 and 999999 alike.
	months, _ := strconv.Atoi(r.URL.Query().Get("months"))
	if months <= 0 || months > 36 {
		months = 6
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"framework": framework,
		"months":    months,
		"history":   []map[string]any{},
		"note":      "no compliance scoring source is implemented; history is empty rather than synthesized",
	})
}
