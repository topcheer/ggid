package server

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

type ClientOnboardingResult struct {
	ClientID            string   `json:"client_id"`
	ClientSecret        string   `json:"client_secret"`
	AppName             string   `json:"app_name"`
	GrantTypes          []string `json:"grant_types"`
	RedirectURIs        []string `json:"redirect_uris"`
	Scopes              []string `json:"scopes"`
	DiscoveryRegistered bool     `json:"discovery_registered"`
	TestConnection      struct {
		Status    string `json:"status"`
		LatencyMs int    `json:"latency_ms"`
	} `json:"test_connection"`
}

func handleClientOnboarding(w http.ResponseWriter, r *http.Request) {
	// (#53 batch 4, R145) admin gate: platform-level policy surface.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		AppName      string   `json:"app_info"`
		GrantTypes   []string `json:"grant_types"`
		RedirectURIs []string `json:"redirect_uris"`
		Scopes       []string `json:"scopes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}

	b := make([]byte, 16)
	rand.Read(b)
	secret := fmt.Sprintf("%x", b)
	cid := fmt.Sprintf("client_%x", b[:6])

	result := ClientOnboardingResult{
		ClientID:     cid,
		ClientSecret: secret,
		AppName:      req.AppName,
		GrantTypes:   req.GrantTypes,
		RedirectURIs: req.RedirectURIs,
		Scopes:       req.Scopes,
	}
	// (#305 R124) the previous body fabricated a registration: credentials
	// generated from random bytes with ZERO persistence, DiscoveryRegistered
	// hardcoded true and TestConnection ok/42ms - ops received client_id/
	// secret pairs that work nowhere plus fake success. Honest result now:
	// nothing is registered, nothing is tested. Real wiring via
	// OAuthService.CreateClient is the follow-up (the handler has no
	// service injection today).
	result.DiscoveryRegistered = false
	result.TestConnection.Status = "not implemented"
	slog.Warn("oauth: client onboarding returns honest no-op result - CreateClient wiring not implemented",
		"app_name", req.AppName)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(result)
}
