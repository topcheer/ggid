package httpserver

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

// POST /api/v1/policies/sod/check — check if user's roles violate SoD rules
func (s *HTTPServer) handleSoDCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		UserID string   `json:"user_id"`
		Roles  []string `json:"roles"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// (#501 R288) a garbage user_id silently evaluated as uuid.Nil and
	// returned 200 "no violations", masking the malformed call.
	uid, uerr := uuid.Parse(req.UserID)
	if uerr != nil {
		writeJSONError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}
	// (#616 R40) this check only ever evaluated the package-static sodRules
	// slice while /sod/rules CRUD persists to sod_rules - custom persisted
	// rules never influenced the verdict (fabricated "violated": false for
	// them). The assignment gate (http.go:568) already uses the repo; this
	// handler now does too, falling back to the static baseline only when
	// no repo is wired.
	tenantID := r.Header.Get("X-Tenant-ID")
	if s.sodRepo != nil && tenantID != "" {
		tid, terr := uuid.Parse(tenantID)
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID must be a UUID")
			return
		}
		pgVs, err := s.sodRepo.CheckSoD(r.Context(), tid, uid, req.Roles)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "sod check failed")
			return
		}
		out := make([]map[string]any, 0, len(pgVs))
		for _, v := range pgVs {
			out = append(out, map[string]any{
				"user_id": v.UserID,
				"roles":   []string{v.RoleA, v.RoleB},
				"rule_id": v.RuleID,
				"reason":  v.Reason,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"violations": out,
			"violated":   len(out) > 0,
			"source":     "store",
		})
		return
	}
	violations := service.CheckSoD(context.Background(), uid, req.Roles)
	writeJSON(w, http.StatusOK, map[string]any{
		"violations": violations,
		"violated":   len(violations) > 0,
		"source":     "baseline",
	})
}
