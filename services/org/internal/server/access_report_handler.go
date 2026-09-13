package httpserver

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// GET /api/v1/organizations/{id}/access-report?format=csv|json
// (#576 R27) was: answered any org UUID with five hardcoded demo users
// (fixed timestamps, fabricated risk flags) before any gate. Now:
// requireTenant + checkOrgOwnership + uuid.Parse first, honest empty
// report (no real store), and Content-Disposition built from the PARSED
// uuid (was: raw path segment interpolated into the header).
func (s *HTTPServer) handleAccessReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Gate first: parse + ownership before anything else.
	orgUID, err := uuid.Parse(pathSegment(r, 3))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid organization id")
		return
	}
	if !s.checkOrgOwnership(w, r, orgUID) {
		return
	}

	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}

	// No backing store exists for the access report; serve an honest
	// empty report instead of demo rows (#576, #53 exemplar).
	type AccessEntry struct {
		UserID      string `json:"user_id"`
		Username    string `json:"username"`
		Email       string `json:"email"`
		Roles       string `json:"roles"`
		LastLogin   string `json:"last_login"`
		AccessLevel string `json:"access_level"`
		RiskFlag    string `json:"risk_flag"`
	}
	entries := []AccessEntry{}

	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=access-report-%s.csv", orgUID.String()))
		writer := csv.NewWriter(w)
		writer.Write([]string{"user_id", "username", "email", "roles", "last_login", "access_level", "risk_flag"})
		for _, e := range entries {
			writer.Write([]string{e.UserID, e.Username, e.Email, e.Roles, e.LastLogin, e.AccessLevel, e.RiskFlag})
		}
		writer.Flush()
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"org_id":        orgUID.String(),
		"generated_at":  time.Now().UTC().Format(time.RFC3339),
		"total_users":   len(entries),
		"flagged_users": 0,
		"entries":       entries,
	})
}
