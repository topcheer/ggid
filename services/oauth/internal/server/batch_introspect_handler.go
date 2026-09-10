package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

type BatchIntrospectionResult struct {
	TokenID string `json:"token_id"`
	Active  bool   `json:"active"`
	Scope   string `json:"scope,omitempty"`
	Exp     int64  `json:"exp,omitempty"`
	UserID  string `json:"user_id,omitempty"`
	Error   string `json:"error,omitempty"`
}

// POST /api/v1/oauth/introspect/batch
// Introspects multiple tokens in a single request using the real OAuthService.
func handleBatchIntrospect(w http.ResponseWriter, r *http.Request, svc *service.OAuthService) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	var req struct {
		TokenIDs []string `json:"token_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
		return
	}
	if len(req.TokenIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token_ids required"})
		return
	}
	// (#471 R264) cap the per-request fan-out (sibling cap convention:
	// session_revoke 100, link 1000) - each token runs a sequential
	// IntrospectToken (DB/JWT work); a 1MB body could otherwise queue
	// tens of thousands of them.
	if len(req.TokenIDs) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token_ids too many (max 100)"})
		return
	}

	// SECURITY (#164 R66): the two SINGLE introspect endpoints enforce
	// RFC 7662 client authentication (introspectRequestAuthenticated) and
	// cross-tenant masking (maskIntrospectIfCrossTenant, #71 R33) - this
	// batch variant enforced neither and was anonymously reachable via the
	// unanchored publicPaths prefix: a token-status oracle.
	if !introspectRequestAuthenticated(svc, r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}

	results := make([]BatchIntrospectionResult, len(req.TokenIDs))
	activeCount := 0

	if svc != nil {
		for i, tokenStr := range req.TokenIDs {
			resp := svc.IntrospectToken(tokenStr)
			// (#164 R66) per-token cross-tenant masking, same as the single
			// endpoint: another tenant's token introspects as inactive
			// instead of disclosing scope/exp/user_id.
			if resp != nil && resp.Active && maskIntrospectIfCrossTenant(svc, r, resp) {
				resp = &service.IntrospectionResponse{Active: false}
			}
			result := BatchIntrospectionResult{
				TokenID: tokenStr,
				Active:  resp.Active,
			}
			if resp.Active {
				activeCount++
				result.Scope = resp.Scope
				result.Exp = resp.Exp
				result.UserID = resp.UserID
			} else {
				result.Error = "token inactive or invalid"
			}
			results[i] = result
		}
	} else {
		for i, id := range req.TokenIDs {
			results[i] = BatchIntrospectionResult{
				TokenID: id,
				Active:  false,
				Error:   "introspection service not configured",
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"results":         results,
		"total":           len(results),
		"active":          activeCount,
		"inactive":        len(results) - activeCount,
		"introspected_at": time.Now().UTC().Format(time.RFC3339),
	})
}
