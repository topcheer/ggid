package httpserver

// (#676 R60) console route-drift family: five console pages called route
// shapes the mux never registered, every failure masked by `.catch(()=>null)`
// optimistic UI - dead buttons rendering success. Adapters here make the
// faces REACHABLE: real logic is delegated; faces whose underlying action
// would be a fabricated mutation over stub data answer honest 501s (canon:
// real-path-exists → honest failure, never fabricated success).

import (
	"net/http"
	"strings"
)

// handleAuditRouteTree dispatches the console-shape subtrees.
//
//	GET/POST      /api/v1/audit/anomalies            → 501 honest (#999)
//	POST          /api/v1/audit/anomalies/{id}/{act} → 501 honest
//	DELETE        /api/v1/audit/rules/{id}           → delegate (query-param DELETE)
//	PATCH         /api/v1/audit/rules/{id}           → real enable toggle
//	GET           /api/v1/audit/compliance/reports   → delegate to V2 report
//	GET           /api/v1/audit/compliance/reports/{id}/download → 501 honest
//	POST          /api/v1/audit/pii-scan/run         → delegate to scan
//	GET           /api/v1/audit/pii-scan/results     → 501 honest
//	POST          /api/v1/audit/correlation/analyze  → 501 honest
//	DELETE        /api/v1/audit/correlation/rules/{id} → real delete
func (s *HTTPServer) handleAuditRouteTree(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/")
	switch {
	case rest == "anomalies" && r.Method == http.MethodGet:
		// (#999 R72) previously re-dispatched to the fabricated detector
		// (empty-body POST replay) - the console anomalies page displayed 4
		// hardcoded fake incidents as if real. Honest 501 pointing at the
		// rule-driven engine; the console page degrades to its existing
		// `.catch(() => [])` empty state (anomalyDetect.noAnomalies).
		writeJSONError(w, http.StatusNotImplemented,
			"on-demand anomaly detection is not implemented - rule-driven detection is available via GET /api/v1/audit/anomaly-detection?check=true")
		return
	case strings.HasPrefix(rest, "anomalies/"):
		// dismiss|escalate would mutate nothing real (simulated entries
		// carry no persisted identity) - honest 501 over fabricated 200.
		writeJSONError(w, http.StatusNotImplemented,
			"anomaly triage requires a persisted anomaly store; detection is available via POST /api/v1/audit/anomalies/detect")
		return
	case strings.HasPrefix(rest, "rules/"):
		s.handleAnomalyRuleByID(w, r, strings.TrimPrefix(rest, "rules/"))
		return
	case rest == "compliance/reports":
		s.handleComplianceReportV2(w, r)
		return
	case strings.HasPrefix(rest, "compliance/reports/"):
		writeJSONError(w, http.StatusNotImplemented,
			"report artifacts are generated, not persisted; use GET /api/v1/audit/compliance/reports?type=... to regenerate")
		return
	case rest == "pii-scan/run" && r.Method == http.MethodPost:
		s.handlePIIScan(w, r)
		return
	case rest == "pii-scan/results":
		writeJSONError(w, http.StatusNotImplemented,
			"scan findings are returned in the POST /api/v1/audit/pii-scan/run response; no result store exists")
		return
	case rest == "correlation/analyze":
		writeJSONError(w, http.StatusNotImplemented,
			"ad-hoc correlation analysis is not wired; rules CRUD at /api/v1/audit/correlation/rules")
		return
	case strings.HasPrefix(rest, "correlation/rules/"):
		s.handleCorrelationRuleByID(w, r, strings.TrimPrefix(rest, "correlation/rules/"))
		return
	}
	http.NotFound(w, r)
}

// withMethod clones the request with a different method (and optional tweaks).
func withMethod(r *http.Request, method string, tweak func(*http.Request)) *http.Request {
	rr := r.Clone(r.Context())
	rr.Method = method
	if tweak != nil {
		tweak(rr)
	}
	return rr
}

// handleAnomalyRuleByID: console sends PATCH (toggle) and DELETE with the id
// in the path; the collection handler speaks ?id= + methods. Delegate what
// exists; implement the toggle for real.
func (s *HTTPServer) handleAnomalyRuleByID(w http.ResponseWriter, r *http.Request, idStr string) {
	if idStr == "" {
		writeJSONError(w, http.StatusBadRequest, "rule id required")
		return
	}
	switch r.Method {
	case http.MethodDelete:
		// Rewrite path-id → query id and reuse the collection DELETE
		// (ownership check + DB-first delete live there).
		rr := r.Clone(r.Context())
		q := rr.URL.Query()
		q.Set("id", idStr)
		rr.URL.RawQuery = q.Encode()
		rr.URL.Path = "/api/v1/audit/rules"
		s.handleAnomalyRules(w, rr)
	case http.MethodPatch:
		s.patchAnomalyRule(w, r, idStr)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
