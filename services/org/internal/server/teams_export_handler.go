package httpserver

import (
	"encoding/csv"
	"fmt"
	"github.com/ggid/ggid/services/org/internal/domain"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GET /api/v1/organizations/{id}/teams/export?format=csv
func (s *HTTPServer) handleTeamsExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	orgIDStr := ""
	if len(parts) >= 4 {
		orgIDStr = parts[3]
	}
	orgID, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}
	// (#372 R179) this endpoint used to return HARDCODED demo rows for ANY
	// org id with ZERO ownership gates (the route dispatch returns before
	// the sibling gates). Same treatment as handleMemberExport: gate first,
	// then the real store.
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	// (#694 R67) the service clamps pageSize>200 down to 50 (services.go:274),
	// so the old single List(1,10000) silently exported at most 50 teams.
	// Page at the VALID cap until exhausted, bounded at 5000.
	var teams []*domain.Team
	for page := 1; len(teams) < 5000; page++ {
		pageTeams, _, terr := s.teamSvc.List(r.Context(), orgID, page, 200, s.tenantPtr(r))
		if terr != nil {
			writeServiceError(w, terr)
			return
		}
		teams = append(teams, pageTeams...)
		if len(pageTeams) < 200 {
			break
		}
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=teams-%s.csv", orgID))
		wr := csv.NewWriter(w)
		wr.Write([]string{"team_name", "description", "created_by", "created_at"})
		for _, t := range teams {
			wr.Write([]string{t.Name, t.Description, t.CreatedBy.String(), t.CreatedAt.Format(time.RFC3339)})
		}
		wr.Flush()
		return
	}
	// JSON shape aligned with listTeams (#372): objects, not string arrays.
	result := make([]map[string]any, len(teams))
	for i, t := range teams {
		result[i] = teamToJSON(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"org_id": orgID, "teams": result, "total": len(result)})
}
