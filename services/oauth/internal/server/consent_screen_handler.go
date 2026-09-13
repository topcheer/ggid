package server

import (
	"encoding/json"
	"html"
	"net/http"
	"strings"
)

type ConsentScreenConfig struct {
	Title              string `json:"title"`
	Description        string `json:"description"`
	DataSharingSummary string `json:"data_sharing_summary"`
	PrivacyURL         string `json:"privacy_url"`
	TermsURL           string `json:"terms_url"`
}

// GET/PUT /api/v1/oauth/clients/{id}/consent-screen
func handleConsentScreen(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/consent-screen") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}

	clientID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/clients/"), "/consent-screen")
	if clientID == "" || strings.Contains(clientID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid client_id"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		if mapRepoVar != nil {
			data, err := mapRepoVar.Get(r.Context(), "oauth_consent_screens", clientID)
			if err == nil {
				title, _ := data["title"].(string)
				description, _ := data["description"].(string)
				dataSharingSummary, _ := data["data_sharing_summary"].(string)
				privacyURL, _ := data["privacy_url"].(string)
				termsURL, _ := data["terms_url"].(string)
				writeJSON(w, http.StatusOK, map[string]any{
					"client_id":            clientID,
					"configured":           true,
					"title":                title,
					"description":          description,
					"data_sharing_summary": dataSharingSummary,
					"privacy_url":          privacyURL,
					"terms_url":            termsURL,
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"client_id":   clientID,
			"title":       "Authorize Application",
			"description": "This application is requesting access to your account.",
			"configured":  false,
		})

	case http.MethodPut, http.MethodPost:
		var req ConsentScreenConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		// SECURITY: HTML-escape all user-provided content to prevent stored XSS.
		// Previous ReplaceAll("<script>","") was trivially bypassed by <SCRIPT>, <img onerror>, <svg onload>, etc.
		req.Description = html.EscapeString(req.Description)
		req.DataSharingSummary = html.EscapeString(req.DataSharingSummary)
		req.Title = html.EscapeString(req.Title)
		req.PrivacyURL = html.EscapeString(req.PrivacyURL)
		req.TermsURL = html.EscapeString(req.TermsURL)

		if mapRepoVar != nil {
			// (#486 R275) struct->JSON->map round-trip per write replaced
			// with a direct build (identical keys, no double serialization).
			dataMap := map[string]any{
				"client_id":            clientID,
				"title":                req.Title,
				"description":          req.Description,
				"data_sharing_summary": req.DataSharingSummary,
				"privacy_url":          req.PrivacyURL,
				"terms_url":            req.TermsURL,
			}
			if err := mapRepoVar.Store(r.Context(), "oauth_consent_screens", clientID, dataMap); err != nil {
				// (#616 R40) error was discarded and 200 "updated" returned
				// unconditionally - fabricated success.
				writeJSONError(w, r, http.StatusInternalServerError, "failed to persist consent screen")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "updated",
			"client_id": clientID,
			"config":    req,
		})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}
