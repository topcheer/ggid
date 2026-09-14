package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// BreakGlassAccess tracks an emergency break-glass access grant.
type BreakGlassAccess struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	Requester     string    `json:"requester"`
	Approver      string    `json:"approver,omitempty"`
	Reason        string    `json:"reason"`
	Scope         string    `json:"scope"`
	Duration      string    `json:"duration"`
	PreAuthorized bool      `json:"pre_authorized"`
	Status        string    `json:"status"` // active, expired, revoked
	GrantedAt     time.Time `json:"granted_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

var (
	breakGlassMu    sync.RWMutex
	breakGlassStore = make(map[string]*BreakGlassAccess)
)

// POST /api/v1/policies/break-glass — request emergency access.
// GET /api/v1/policies/break-glass/active — list active break-glass grants.
func (s *HTTPServer) handleBreakGlass(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// SECURITY (#382 R188 sa-132/sa-134): the auth twin (#217 R86)
		// gates break-glass behind platform:admin|tenant:admin with
		// X-User-ID attribution - this handler had NO gate, so any tenant
		// member could fabricate pre-authorized wildcard emergency-access
		// records surfaced by GET /active as compliance evidence.
		scopes := r.Header.Get("X-Scopes")
		if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
			writeJSONError(w, http.StatusForbidden, "admin scope required for break-glass")
			return
		}
		var req struct {
			TenantID      string `json:"tenant_id"`
			Requester     string `json:"requester"`
			Approver      string `json:"approver"`
			Reason        string `json:"reason"`
			Scope         string `json:"scope"`
			DurationHours int    `json:"duration_hours"`
			PreAuthorized bool   `json:"pre_authorized"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Requester == "" || req.Reason == "" {
			writeJSONError(w, http.StatusBadRequest, "requester and reason are required")
			return
		}
		// (#382) reject out-of-range durations instead of silently
		// defaulting - the old floor-only check (<=0 -> 4) accepted
		// duration_hours:876000 = a 100-year 'active' grant. Cap aligns
		// with the auth twin's 480-minute ceiling (8h).
		if req.DurationHours <= 0 || req.DurationHours > 8 {
			writeJSONError(w, http.StatusBadRequest, "duration_hours must be between 1 and 8")
			return
		}
		// (#382) wildcard scope is a server-side decision, not client input.
		if req.Scope == "*" {
			writeJSONError(w, http.StatusBadRequest, "scope '*' is not requestable")
			return
		}
		if req.Scope == "" {
			req.Scope = "tenant-local"
		}

		now := time.Now().UTC()
		dur := time.Duration(req.DurationHours) * time.Hour
		// (#382) PreAuthorized is server-controlled pending a real approval
		// flow - a client-asserted pre_authorized=true was forged compliance
		// evidence, and the response's hardcoded admin_notified/audit_logged
		// trues were outright lies (no notification, no audit write).
		bg := &BreakGlassAccess{
			ID: uuid.New().String(), TenantID: callerTenant(r),
			Requester: req.Requester, Approver: req.Approver,
			Reason: req.Reason, Scope: req.Scope,
			Duration:      dur.String(),
			PreAuthorized: false, Status: "pending-approval",
			GrantedAt: now, ExpiresAt: now.Add(dur),
		}
		breakGlassMu.Lock()
		breakGlassStore[bg.ID] = bg
		breakGlassMu.Unlock()
		// (#649 R51) encode a copy: bg is the live stored pointer, racing
		// the GET-side lazy-expiry mutation.
		bgCopy := *bg
		writeJSON(w, http.StatusCreated, map[string]any{
			"break_glass": &bgCopy,
		})

	case http.MethodGet:
		tenantID, tok := requireTenantHeader(w, r)
		if !tok {
			return
		}
		now := time.Now().UTC()
		// (#649 R51) the old path mutated bg.Status under RLock (two
		// concurrent GETs both writing) and escaped live pointers encoded
		// after release. Full Lock for the lazy expiry + copy values.
		breakGlassMu.Lock()
		result := []BreakGlassAccess{}
		for _, bg := range breakGlassStore {
			if now.After(bg.ExpiresAt) && bg.Status == "active" {
				bg.Status = "expired"
			}
			if bg.Status != "active" {
				continue
			}
			if tenantID != "" && bg.TenantID != tenantID {
				continue
			}
			result = append(result, *bg)
		}
		breakGlassMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"active": result, "count": len(result)})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
