package httpserver

import (
	"net/http"
)

// POST /api/v1/audit/compliance/evidence/{id}/auto-tag
// (#999 R72) HONEST 501: this endpoint previously returned 4 hardcoded
// tags (soc2 CC6.1 0.92 / CC7.1 0.78 / iso27001 A.9 0.85 / gdpr Art32
// 0.71) with a fabricated tagged_at "auto-analysis" - the code comment
// admitted "Simulate content analysis... In production, this would use
// NLP/ML": the evidence content was never read and the evidence ID was
// never even checked for existence. The written evidenceTagStore had zero
// readers (write-only), so the tags influenced nothing but the response.
// A real implementation needs content analysis + a persisted, read-back
// tag store. #984/#990/#993 precedent: fabricated compliance output gets
// an honest 501, not lies.
//
// The #165 R66 tenant gate is kept ahead of the 501 so the malformed/
// tenant-less leg stays a 400 (r66_evidence_bola_test.go contract).
func (s *HTTPServer) handleEvidenceAutoTag(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	_ = tenantID

	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	writeJSONError(w, http.StatusNotImplemented,
		"evidence auto-tagging is not implemented — requires a content-analysis pipeline and a persisted tag store")
}
