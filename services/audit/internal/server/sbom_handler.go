package httpserver

import (
	"net/http"
)

// (#53 family, R55) fabricated SBOM removed: handleSBOM used to return five
// hardcoded components (with STALE versions - jwt 5.2.1 vs actual 5.3.1,
// go-redis 9.7.0 vs actual 9.21.0 - while `go list -m all` counts ~150
// modules), an invalid CycloneDX 1.5 serialNumber ("urn:uuid:ggid-sbom-<date>"
// is not an RFC 4122 UUID, so compliance validators reject the BOM) and a
// per-request refreshed timestamp pretending the BOM was generated "today".
// Downstream vulnerability management keyed on this SBOM missed real
// dependency CVEs. Honest 501 until a build-time SBOM generator exists
// (#838 fabricated-reads precedent); no console consumer exists.
func (s *HTTPServer) handleSBOM(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented,
		"SBOM endpoint pending a build-time generator (fabricated BOM removed)")
}

// handleSBOMComponent used to serve per-component lookups over the same
// fabricated list; it 501s for the same reason.
func (s *HTTPServer) handleSBOMComponent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented,
		"SBOM endpoint pending a build-time generator (fabricated BOM removed)")
}
