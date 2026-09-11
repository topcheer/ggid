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
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		UserID string   `json:"user_id"`
		Roles  []string `json:"roles"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// (#501 R288) a garbage user_id silently evaluated as uuid.Nil and
	// returned 200 "no violations", masking the malformed call.
	uid, uerr := uuid.Parse(req.UserID)
	if uerr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid user_id is required"})
		return
	}
	violations := service.CheckSoD(context.Background(), uid, req.Roles)
	writeJSON(w, http.StatusOK, map[string]any{
		"violations": violations,
		"violated":   len(violations) > 0,
	})
}
