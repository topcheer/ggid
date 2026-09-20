package httpserver

import (
	"net/http"
)

// POST /api/v1/audit/anomalies/detect
// (#999 R72) HONEST 501: this endpoint previously returned 4 hardcoded
// anomalies ("User logged in at 3:47 AM", "42 permission grants in 10
// minutes", "Exported 15,000 user records", "Tokyo 5 min after London")
// with fabricated event IDs (evt-2026-07-12-0347 etc.) - the request's
// time_window/tenant_id were only echoed back and nothing was analyzed
// (the code comment admitted "Simulated anomaly detection based on
// baseline deviations"). Worse, the console anomalies page consumed this
// fabrication through the GET /api/v1/audit/anomalies route alias
// (route_aliases_r676.go), so the UI displayed these four fake incidents
// as if they were real detections. The REAL engines are separate: rule
// CRUD + evaluation at /api/v1/audit/anomaly-detection (detectAnomalies,
// SQL over audit_anomaly_rules, tenant-filtered) and the alerting
// package's AlertEngine. A real on-demand detect endpoint needs a
// persisted anomaly store + wiring to those engines.
// #984/#990/#993 precedent: fabricated output gets an honest 501, not lies.
func (s *HTTPServer) handleAnomalyDetect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented,
		"on-demand anomaly detection is not implemented — rule-driven detection is available via GET /api/v1/audit/anomaly-detection?check=true")
}
