package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type PolicyBundle struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	PolicyIDs []string  `json:"policy_ids"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *HTTPServer) handleBundles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Name      string   `json:"name"`
			PolicyIDs []string `json:"policy_ids"`
			Version   string   `json:"version"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#520 R302) mirror the twin policy_set_evaluate_handler
		// (#487 R276): count <= 100, per-element non-empty and <= 64 chars
		// - this path persisted caller arrays verbatim.
		if len(req.PolicyIDs) > 100 {
			writeJSONError(w, http.StatusBadRequest, "policy_ids exceeds maximum of 100")
			return
		}
		for _, pid := range req.PolicyIDs {
			if pid == "" || len(pid) > 64 {
				writeJSONError(w, http.StatusBadRequest, "invalid policy id in policy_ids")
				return
			}
		}
		if len(req.Name) > 256 {
			writeJSONError(w, http.StatusBadRequest, "name exceeds maximum length of 256")
			return
		}
		if len(req.Version) > 64 {
			writeJSONError(w, http.StatusBadRequest, "version exceeds maximum length of 64")
			return
		}
		b := &PolicyBundle{
			ID: uuid.New().String(), Name: req.Name, PolicyIDs: req.PolicyIDs,
			Version: req.Version, CreatedAt: time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_bundles", b.ID, map[string]any{
				"name": b.Name, "policy_ids": b.PolicyIDs, "version": b.Version,
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, b)
	case http.MethodGet:
		var result []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_bundles")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			result = rows
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"bundles": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
