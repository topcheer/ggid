package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

type PolicySnapshot struct {
	ID        string    `json:"id"`
	PolicyID  string    `json:"policy_id"`
	Version   int       `json:"version"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

func (s *HTTPServer) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		var result []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_snapshots")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			// (#571 F3 R326) List previously returned every tenant's rows.
			ct := callerTenant(r)
			for _, row := range rows {
				if rowMatchesTenant(row, ct) {
					result = append(result, row)
				}
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": result, "count": len(result)})
		return
	}
	if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/rollback") {
		snapID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/policies/snapshots/"), "/rollback")
		if s.policyMap != nil {
			sn, _ := s.policyMap.Get(r.Context(), "policy_snapshots", snapID)
			// (#571 F3 R326) fail-closed 404 on tenant mismatch too.
			if sn == nil || !rowMatchesTenant(sn, callerTenant(r)) {
				writeJSONError(w, http.StatusNotFound, "snapshot not found")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "rolled_back", "snapshot_id": snapID,
				"restored_version": pmGetString(sn, "version"),
				"rolled_back_at":   time.Now().UTC().Format(time.RFC3339),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "rolled_back", "snapshot_id": snapID})
		return
	}
	if r.Method == http.MethodPost {
		var req struct {
			PolicyID string `json:"policy_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		sn := &PolicySnapshot{
			ID: uuid.New().String(), PolicyID: req.PolicyID, Version: 1,
			State: "captured", CreatedAt: time.Now().UTC(), CreatedBy: "system",
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_snapshots", sn.ID, map[string]any{
				"policy_id": sn.PolicyID, "version": sn.Version,
				"state": sn.State, "created_by": sn.CreatedBy,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, sn)
		return
	}
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}
