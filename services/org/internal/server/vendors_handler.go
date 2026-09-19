package httpserver

import (
	"net/http"
)

func (s *HTTPServer) handleVendors(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#909 R42) the old body returned a hardcoded five-vendor ledger
	// (AWS/Datadog/Stripe/Slack/ZoomInfo) with fabricated SOC2/PCI
	// compliance states and expiry counts - GRC consumers read fiction
	// as third-party risk posture. No vendor store exists anywhere in
	// the org service (no repo, no migration); honest 501 until one does.
	writeJSONError(w, http.StatusNotImplemented, "vendor risk ledger is not implemented: no vendor store exists")
}
