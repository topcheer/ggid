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

	// Return empty family structure
	writeJSON(w, http.StatusOK, map[string]any{
		"refresh_token_id": rtID,
		"family_id":        "",
		"tokens":           []TokenFamilyMember{},
		"theft_detected":   false,
		"note":             "no token family found for this refresh token",
	})
}
