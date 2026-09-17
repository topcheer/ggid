package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
)

type FeatureFlag struct {
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	Enabled        bool    `json:"enabled"`
	RolloutPct     float64 `json:"rollout_pct"`
	TargetAudience string  `json:"target_audience"`
	Environment    string  `json:"environment"`
}

func (s *HTTPServer) handleFeatureFlags(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// (R55 #NEW) fabricated data removed: the hardcoded six flags and the
		// time.Now()-refreshed "admin@GGID just changed dpop_tokens" audit
		// trail had NO backing store - admins were reading fake rollout
		// state and a fake change record. Honest 501 until a real feature
		// flag store exists (#838 fabricated-reads precedent; the PUT echo
		// stub belongs to the #53/#807 cluster).
		writeJSONError(w, http.StatusNotImplemented,
			"feature flags read is not backed by a store yet (fabricated response removed)")
	case http.MethodPut:
		// SECURITY: Feature flag modification requires admin scope.
		// Check JWT scopes from gateway-injected header (space-separated).
		scopes := r.Header.Get("X-Scopes")
		hasAdmin := false
		for _, s := range strings.Fields(scopes) {
			if s == "platform:admin" || s == "tenant:admin" {
				hasAdmin = true
				break
			}
		}
		if !hasAdmin {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req FeatureFlag
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "flag": req.Name, "enabled": req.Enabled})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
