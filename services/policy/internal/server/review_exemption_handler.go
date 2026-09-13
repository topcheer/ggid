package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

type ReviewExemption struct {
	ID         string    `json:"id"`
	Role       string    `json:"role"`
	Reason     string    `json:"reason"`
	ExemptedBy string    `json:"exempted_by"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

var (
	exemptMu   sync.RWMutex
	exemptions = make(map[string]*ReviewExemption)
)

// POST/GET/DELETE /api/v1/policies/access-review-exemptions
func (s *HTTPServer) handleReviewExemptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#589 R30) exemptions are governance records - admin-gated like
		// sibling review paths; DELETE gated below.
		if !hasAdminScopeAny(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			Role, Reason, ExemptedBy string
			ExpiresAt                string
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Role == "" {
			writeJSONError(w, http.StatusBadRequest, "role required")
			return
		}
		// (#490 R279) parse errors were discarded and any garbage
		// ExpiresAt silently became a 90-day exemption the caller never
		// asked for; parseable-but-absurd values (year 9999 = effective
		// permanent review exemption; past dates = dead-on-arrival) had
		// no sanity bound. Honest 400 + [now, now+1y] window; absent
		// keeps the 90-day default.
		var exp time.Time
		if req.ExpiresAt != "" {
			parsed, perr := time.Parse(time.RFC3339, req.ExpiresAt)
			if perr != nil {
				writeJSONError(w, http.StatusBadRequest, "expires_at must be RFC3339")
				return
			}
			now := time.Now().UTC()
			if parsed.Before(now) || parsed.After(now.Add(365*24*time.Hour)) {
				writeJSONError(w, http.StatusBadRequest, "expires_at must be within [now, now+365d]")
				return
			}
			exp = parsed
		} else {
			exp = time.Now().UTC().Add(90 * 24 * time.Hour)
		}
		exemptedBy := req.ExemptedBy
		// (#589 R30) identity from the gateway-verified JWT header, not
		// the client-controlled body field.
		if uid := r.Header.Get("X-User-ID"); uid != "" {
			exemptedBy = uid
		}
		e := &ReviewExemption{ID: "exm-" + time.Now().Format("20060102") + "-" + req.Role, Role: req.Role, Reason: req.Reason, ExemptedBy: exemptedBy, ExpiresAt: exp, CreatedAt: time.Now().UTC()}
		exemptMu.Lock()
		exemptions[e.ID] = e
		exemptMu.Unlock()
		writeJSON(w, http.StatusCreated, e)
	case http.MethodGet:
		exemptMu.RLock()
		result := []*ReviewExemption{}
		for _, e := range exemptions {
			result = append(result, e)
		}
		exemptMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"exemptions": result, "count": len(result)})
	case http.MethodDelete:
		if !hasAdminScopeAny(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/access-review-exemptions/")
		if id == "" || id == r.URL.Path {
			writeJSONError(w, http.StatusBadRequest, "id required")
			return
		}
		exemptMu.Lock()
		delete(exemptions, id)
		exemptMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
