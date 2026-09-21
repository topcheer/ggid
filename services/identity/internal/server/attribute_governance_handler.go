package server

import (
	"net/http"
)

// (#1004 R79) fabricated-output family: this handler used to answer 6
// hardcoded "sensitive attributes" (ssn/email/phone/... with invented
// access frequencies, admin@ggid.dev last-accessed stamps, and a made-up
// 94.5% policy-compliance figure) as if a real PII governance engine had
// run — with zero data source, zero gate, zero tenant scoping. Per the
// #999 canon the live route now fails honestly with 501; the fabricated
// SensitiveAttribute/AttributeGovernanceResult types were removed. A real
// implementation needs an attribute-inventory store plus an access-log
// aggregation feed — neither exists yet.
func (h *HTTPHandler) handleAttributeGovernance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSONError(w, http.StatusNotImplemented, "attribute governance analysis is not implemented")
}
