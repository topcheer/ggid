package httpserver

import (
	"net/http"
	"sync"
)

type QuarantineRequest struct {
	Reason           string   `json:"reason"`
	DurationHours    int      `json:"duration_hours"`
	AffectedEntities []string `json:"affected_entities"`
}

type QuarantineResult struct {
	PolicyID         string   `json:"policy_id"`
	Status           string   `json:"status"`
	Reason           string   `json:"reason"`
	QuarantinedAt    string   `json:"quarantined_at"`
	AutoReenableAt   string   `json:"auto_reenable_at"`
	AffectedEntities []string `json:"affected_entities"`
	RollbackPlan     string   `json:"rollback_plan"`
	DurationHours    int      `json:"duration_hours"`
}

var quarantineStore sync.Map

func (s *HTTPServer) handlePolicyQuarantine(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#838 R52 F3) the endpoint previously fabricated a quarantine
	// success response (status "quarantined", invented rollback plan,
	// affected-entity counts echoed back) while writing an in-process
	// store with zero readers - nothing was ever quarantined. A
	// security-control-shaped API lying about enforcement is the worst
	// stub class: operators believed the hold was live. Honest 501 until a
	// real quarantine path exists.
	writeJSONError(w, http.StatusNotImplemented, "policy quarantine is not implemented: no enforcement path exists; this endpoint previously fabricated success")
	return
}

// lastNth returns the byte index of the nth-to-last "/" in s, or -1 if not found.
// lastNth(path, "/", 1) returns position of last "/".
// lastNth(path, "/", 2) returns position of second-to-last "/".
func lastNth(s, sep string, n int) int {
	count := 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			count++
			if count == n {
				return i
			}
		}
	}
	return -1
}
