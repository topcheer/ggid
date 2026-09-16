package httpserver

import (
	"net/http"
)

// GET /api/v1/audit/siem/metrics?from=X&to=Y
//
// (#776 R502) this endpoint used to return hard-coded canned numbers
// (forwarded: 42871, splunk/elasticsearch destinations...) with zero real
// sources behind them - the SIEMForwarder keeps no forwarding counters and
// no metrics table exists. Operators tuned retention/alerting off numbers
// that were never measured. Until a real source is wired (forwarder
// counters or a metrics table), answer honestly with 501.
func (s *HTTPServer) handleSIEMMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "SIEM metrics collection is not implemented; no forwarding statistics are available")
}
