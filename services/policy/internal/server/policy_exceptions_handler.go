package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type AuditTrailEntry struct {
	Action    string `json:"action"`
	Actor     string `json:"actor"`
	Timestamp string `json:"timestamp"`
	Detail    string `json:"detail"`
}

type PolicyException struct {
	ExceptionID       string            `json:"exception_id"`
	PolicyID          string            `json:"policy_id"`
	ExceptionReason   string            `json:"exception_reason"`
	GrantedTo         string            `json:"granted_to"`
	ExpiresAt         string            `json:"expires_at"`
	Approver          string            `json:"approver"`
	RiskOverrideLevel string            `json:"risk_override_level"`
	AuditTrail        []AuditTrailEntry `json:"audit_trail"`
	CreatedAt         string            `json:"created_at"`
}

type ExceptionRequest struct {
	PolicyID          string `json:"policy_id"`
	ExceptionReason   string `json:"exception_reason"`
	GrantedTo         string `json:"granted_to"`
	ExpiresAt         string `json:"expires_at"`
	Approver          string `json:"approver"`
	RiskOverrideLevel string `json:"risk_override_level"`
}

var exceptionStore sync.Map

func (s *HTTPServer) handlePolicyExceptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var req ExceptionRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.PolicyID == "" {
			req.PolicyID = "unknown"
		}
		if req.ExceptionReason == "" {
			req.ExceptionReason = "temporary access"
		}
		if req.RiskOverrideLevel == "" {
			req.RiskOverrideLevel = "medium"
		}
		// (#551 C5 R32) an exception is a security-control exemption; the
		// level was accepted verbatim with no allowlist.
		switch req.RiskOverrideLevel {
		case "low", "medium", "high", "critical":
		default:
			writeJSONError(w, http.StatusBadRequest, "risk_override_level must be low|medium|high|critical")
			return
		}
		if req.ExpiresAt == "" {
			req.ExpiresAt = time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
		}
		// (#551 C5 R32) ExpiresAt was persisted VERBATIM with zero parsing:
		// "1999-01-01" or garbage left the exemption's expiry semantics
		// undefined (permanent exception or consumer-side silent failure).
		expT, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "expires_at must be RFC3339")
			return
		}
		now0 := time.Now().UTC()
		if !expT.After(now0) {
			writeJSONError(w, http.StatusBadRequest, "expires_at must be in the future")
			return
		}
		// #528 canon horizon: 1..3650 days.
		if expT.After(now0.Add(3650 * 24 * time.Hour)) {
			writeJSONError(w, http.StatusBadRequest, "expires_at horizon capped at 3650 days")
			return
		}
		now := time.Now().UTC()
		exc := PolicyException{
			ExceptionID:       fmt.Sprintf("exc-%d", now.UnixNano()%100000),
			PolicyID:          req.PolicyID,
			ExceptionReason:   req.ExceptionReason,
			GrantedTo:         req.GrantedTo,
			ExpiresAt:         req.ExpiresAt,
			Approver:          req.Approver,
			RiskOverrideLevel: req.RiskOverrideLevel,
			AuditTrail: []AuditTrailEntry{
				{Action: "created", Actor: req.Approver, Timestamp: now.Format(time.RFC3339), Detail: "Exception granted"},
			},
			CreatedAt: now.Format(time.RFC3339),
		}
		exceptionStore.Store(exc.ExceptionID, exc)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(exc)
	case http.MethodGet:
		// (#828 R49) nil slice marshals as null - count:0 next to
		// exceptions:null is self-contradictory and breaks JS .map() clients.
		items := make([]PolicyException, 0)
		exceptionStore.Range(func(_, v any) bool {
			items = append(items, v.(PolicyException))
			return true
		})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"exceptions": items, "count": len(items)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
