package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// maxTokenClaimsToken bounds the debug-decoded JWT - real access/ID tokens
// are well under 8 KiB; anything larger is abuse, not a token.
const maxTokenClaimsToken = 16 << 10

// GET  /api/v1/oauth/token/claims?token=X      (legacy transport)
// POST /api/v1/oauth/token/claims  {"token": "..."}
//
// (#900 R35) POST is the spec-declared shape (openapi_spec.go:545 tags the
// path Auth) and keeps credentials out of gateway/nginx access logs; the GET
// form is kept for compatibility. Added hardening: token length cap, honest
// JSON decode errors (previously swallowed into a null-header 200).
func handleTokenClaims(w http.ResponseWriter, r *http.Request) {
	var token string
	switch r.Method {
	case http.MethodGet:
		token = r.URL.Query().Get("token")
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			// (#901 R36) MaxBytesReader overflow is a size rejection, not a
			// parse error - classify as 413 (gateway router.go:426 canon) so
			// oversized-body abuse is not miscounted as malformed-JSON.
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
		token = req.Token
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token required"})
		return
	}
	if len(token) > maxTokenClaimsToken {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "token too large"})
		return
	}
	// Decode JWT without signature verification (header.payload.signature)
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JWT format"})
		return
	}
	// Header
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JWT header"})
		return
	}
	var header map[string]any
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JWT header JSON"})
		return
	}
	// Payload
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JWT payload"})
		return
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JWT claims JSON"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"header":             header,
		"claims":             claims,
		"signature_verified": false,
		"note":               "decoded without signature verification - debugging only",
		"has_signature":      len(parts) == 3,
	})
}
