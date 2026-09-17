package server

import (
	"net/http"
	"strings"
	"time"
)

type TokenFamilyMember struct {
	TokenID   string    `json:"token_id"`
	IssuedAt  time.Time `json:"issued_at"`
	Status    string    `json:"status"` // active, rotated, revoked
	RotatedTo string    `json:"rotated_to,omitempty"`
}

type TokenFamily struct {
	FamilyID      string              `json:"family_id"`
	Tokens        []TokenFamilyMember `json:"tokens"`
	TheftDetected bool                `json:"theft_detected"`
	CreatedAt     time.Time           `json:"created_at"`
}

// GET /api/v1/oauth/token-families/{refresh_token_id}
func handleTokenFamily(w http.ResponseWriter, r *http.Request) {
	// (#862 R62) security telemetry (rotation chain token_id/rotated_to/
	// theft_detected, same data class as the admin-gated /oauth/token-events/)
	// - was the only ungated member of the family, and the store query has
	// no tenant filter (cross-tenant read is structural). Gate mirrors the
	// token_revocation_stats sibling; the gateway prefix list carries the
	// same path for defense in depth.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	rtID := strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/token-families/")
	if rtID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "refresh_token_id required"})
		return
	}

	if mapRepoVar != nil {
		data, err := mapRepoVar.Get(r.Context(), "oauth_token_families", rtID)
		if err == nil {
			writeJSON(w, http.StatusOK, data)
			return
		}
	}

	// (#862 R62) unknown/mis-keyed ID answers an honest 404 - the previous
	// fabricated "empty family" 200 is the pattern this sibling family of
	// handlers explicitly retired (#53 batch 4, R145).
	writeJSONError(w, r, http.StatusNotFound, "no token family found for this refresh token")
}
