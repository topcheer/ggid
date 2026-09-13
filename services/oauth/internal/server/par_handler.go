package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PAREntry stores a pushed authorization request.
type PAREntry struct {
	RequestURI          string         `json:"request_uri"`
	ClientID            string         `json:"client_id"`
	Params              map[string]any `json:"params"`
	SignedRequestObject string         `json:"signed_request_object,omitempty"`
	CreatedAt           time.Time      `json:"created_at"`
	ExpiresAt           time.Time      `json:"expires_at"`
	Used                bool           `json:"used"`
}

// POST /api/v1/oauth/par — push authorization request, return request_uri.
// GET /api/v1/oauth/par/{request_uri} — retrieve stored request.
func handlePAR(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			ClientID            string         `json:"client_id"`
			Params              map[string]any `json:"params"`
			SignedRequestObject string         `json:"signed_request_object"`
			ExpirySecs          int            `json:"expiry_seconds"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
		if req.ClientID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "client_id is required"})
			return
		}
		if req.Params == nil {
			req.Params = map[string]any{}
		}
		if req.ExpirySecs <= 0 {
			req.ExpirySecs = 60 // RFC 9126: recommended 60s
		}
		// (#568 D1 R324) upper cap: >9e9 overflows int64 Duration into a
		// negative/past ExpiresAt and mid-range values persist effectively
		// immortal request_uri entries (oauth_par_store has no TTL sweep).
		// RFC 9126 recommends 60s; cap at 600 (sdjwt 1..86400 sibling #90).
		if req.ExpirySecs > 600 {
			writeJSONError(w, r, http.StatusBadRequest, "expiry_secs exceeds maximum of 600")
			return
		}

		now := time.Now().UTC()
		requestURI := "urn:ietf:params:oauth:request_uri:" + uuid.New().String()

		entry := &PAREntry{
			RequestURI: requestURI, ClientID: req.ClientID,
			Params: req.Params, SignedRequestObject: req.SignedRequestObject,
			CreatedAt: now, ExpiresAt: now.Add(time.Duration(req.ExpirySecs) * time.Second),
		}

		if mapRepoVar != nil {
			b, _ := json.Marshal(entry)
			var dataMap map[string]any
			json.Unmarshal(b, &dataMap)
			mapRepoVar.Store(r.Context(), "oauth_par_store", requestURI, dataMap)
		}

		writeJSON(w, http.StatusCreated, map[string]any{
			"request_uri": requestURI,
			"expires_in":  req.ExpirySecs,
		})
		return
	}

	if r.Method == http.MethodGet {
		// Extract request_uri from path
		uri := strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/par/")
		if uri == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "request_uri is required"})
			return
		}

		if mapRepoVar != nil {
			data, err := mapRepoVar.Get(r.Context(), "oauth_par_store", uri)
			if err == nil {
				if expiresAtStr, ok := data["expires_at"].(string); ok {
					expiresAt, _ := time.Parse(time.RFC3339, expiresAtStr)
					if time.Now().UTC().After(expiresAt) {
						writeJSON(w, http.StatusGone, map[string]any{"error": "request_uri expired"})
						return
					}
				}
				writeJSON(w, http.StatusOK, data)
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "request_uri not found"})
		return
	}

	writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
}
