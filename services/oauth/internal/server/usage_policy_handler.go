package server

import (
	"encoding/json"
	"net/http"
	"strings"
)

type UsagePolicy struct {
	MaxTokensPerDay   int      `json:"max_tokens_per_day"`
	MaxRequestsPerMin int      `json:"max_requests_per_min"`
	AllowedScopes     []string `json:"allowed_scopes"`
	RateLimitStrategy string   `json:"rate_limit_strategy"`
}

// GET/PUT /api/v1/oauth/clients/{id}/usage-policy
func handleUsagePolicy(w http.ResponseWriter, r *http.Request) {
	// (#53 batch 4, R145) admin gate: platform-level policy surface.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/usage-policy") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	clientID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/clients/"), "/usage-policy")
	if clientID == "" || strings.Contains(clientID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid client_id"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if mapRepoVar != nil {
			data, err := mapRepoVar.Get(r.Context(), "oauth_usage_policies", clientID)
			if err == nil {
				writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "policy": data})
				return
			}
		}
		p := &UsagePolicy{MaxTokensPerDay: 10000, MaxRequestsPerMin: 100, AllowedScopes: []string{"openid", "profile"}, RateLimitStrategy: "token_bucket"}
		writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "policy": p})
	case http.MethodPut, http.MethodPost:
		var p UsagePolicy
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#664 R55) bounds: the identity rate-limit sibling carries the
		// #603 clamps so a tenant config cannot become a disable-limiter
		// switch - this oauth limiter policy had none: 0/negative persisted
		// verbatim, free-form strategy strings landed in an exact-match
		// dispatch target, and scope lists were unbounded.
		if p.MaxTokensPerDay < 1 || p.MaxTokensPerDay > 10_000_000 {
			writeJSONError(w, r, http.StatusBadRequest, "max_tokens_per_day must be within 1..10000000")
			return
		}
		if p.MaxRequestsPerMin < 1 || p.MaxRequestsPerMin > 100_000 {
			writeJSONError(w, r, http.StatusBadRequest, "max_requests_per_min must be within 1..100000")
			return
		}
		switch p.RateLimitStrategy {
		case "token_bucket", "leaky_bucket", "fixed_window":
		default:
			writeJSONError(w, r, http.StatusBadRequest, "rate_limit_strategy must be token_bucket|leaky_bucket|fixed_window")
			return
		}
		if len(p.AllowedScopes) > 100 {
			writeJSONError(w, r, http.StatusBadRequest, "allowed_scopes exceeds 100 entries")
			return
		}
		for _, sc := range p.AllowedScopes {
			if len(sc) > 256 || sc == "" {
				writeJSONError(w, r, http.StatusBadRequest, "allowed_scopes entries must be 1..256 chars")
				return
			}
		}
		if mapRepoVar != nil {
			// (#486 R275) same round-trip removal as consent_screen.
			dataMap := map[string]any{
				"max_tokens_per_day":   p.MaxTokensPerDay,
				"max_requests_per_min": p.MaxRequestsPerMin,
				"allowed_scopes":       p.AllowedScopes,
				"rate_limit_strategy":  p.RateLimitStrategy,
			}
			mapRepoVar.Store(r.Context(), "oauth_usage_policies", clientID, dataMap)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "client_id": clientID, "policy": p})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}
