package httpserver

import (
	"net/http"
)

// POST /api/v1/audit/compliance/evidence/verify-integrity
// (#990 R69) HONEST 501: this endpoint previously fabricated compliance
// integrity verdicts from a hardcoded 3-record demo store (ev-001
// soc2_audit.pdf etc., zero writers repo-wide) — empty-body requests got a
// computed integrity_score over fake data, and every REAL evidence ID fell
// into the not_found branch and was counted as a mismatch (tampering
// incident). Neither real-storage candidate is wireable today: the
// evidence_integrity PG table (migration 024) has zero production callers
// and no tenant_id column, and evidenceAttachmentStore is in-memory with a
// client-supplied Checksum — no server-side hashing pipeline exists. A real
// implementation needs hash-on-upload + persistence + tenant isolation.
// #984 precedent: fabricated compliance output gets an honest 501, not lies.
func (s *HTTPServer) handleEvidenceVerifyIntegrity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	writeJSONError(w, http.StatusNotImplemented, "evidence integrity verification is not implemented — requires server-side attachment hashing pipeline")
}
