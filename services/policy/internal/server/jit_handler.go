package httpserver

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/google/uuid"
)

// jitRequestStore is the persistence seam for JIT requests (#847 R56): the
// concrete *repository.JITRequestRepository satisfies it; tests inject
// fakes to drive the approve/revert path without a pool.
type jitRequestStore interface {
	Create(ctx context.Context, req *repository.JITRequest) error
	List(ctx context.Context, tenantID uuid.UUID, status string, userID *uuid.UUID) ([]*repository.JITRequest, error)
	GetByID(ctx context.Context, id uuid.UUID) (*repository.JITRequest, error)
	Approve(ctx context.Context, id, approverID uuid.UUID, expiresAt time.Time) (bool, error)
	Reject(ctx context.Context, id, approverID uuid.UUID) (bool, error)
	Revoke(ctx context.Context, id uuid.UUID, reason string) (bool, error)
	ListExpired(ctx context.Context) ([]*repository.JITRequest, error)
	MarkExpired(ctx context.Context, id, tenantID uuid.UUID) (bool, error)
	RevertToPending(ctx context.Context, id uuid.UUID) error
}

// SetJITRepo injects the JIT request repository.
func (s *HTTPServer) SetJITRepo(repo *repository.JITRequestRepository) {
	s.jitRepo = repo
}

// handleJIT routes JIT elevation endpoints.
// POST   /api/v1/policies/jit/request              — submit request
// GET    /api/v1/policies/jit/requests              — list (filter by status/user_id)
// GET    /api/v1/policies/jit/active                — active elevations
// POST   /api/v1/policies/jit/requests/{id}/approve  — approve
// POST   /api/v1/policies/jit/requests/{id}/reject   — reject
// POST   /api/v1/policies/jit/requests/{id}/revoke   — revoke
func (s *HTTPServer) handleJIT(w http.ResponseWriter, r *http.Request) {
	// (#808 R36) every JIT sub-route dereferences s.jitRepo (e.g. the
	// pending-dedup List in jitCreateRequest); with no store injected this
	// panics. Fail honestly with 503 instead of crashing the request.
	if s.jitRepo == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "JIT store not configured")
		return
	}
	path := r.URL.Path

	if path == "/api/v1/policies/jit/request" && r.Method == http.MethodPost {
		s.jitCreateRequest(w, r)
		return
	}
	if path == "/api/v1/policies/jit/requests" && r.Method == http.MethodGet {
		s.jitListRequests(w, r)
		return
	}
	if path == "/api/v1/policies/jit/active" && r.Method == http.MethodGet {
		s.jitListActive(w, r)
		return
	}

	// Sub-path routing: /api/v1/policies/jit/requests/{id}/{action}
	if strings.HasPrefix(path, "/api/v1/policies/jit/requests/") {
		parts := strings.Split(strings.TrimPrefix(path, "/api/v1/policies/jit/requests/"), "/")
		if len(parts) == 2 {
			reqID, err := uuid.Parse(parts[0])
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid request id")
				return
			}
			switch parts[1] {
			case "approve":
				s.jitApprove(w, r, reqID)
			case "reject":
				s.jitReject(w, r, reqID)
			case "revoke":
				s.jitRevoke(w, r, reqID)
			default:
				writeJSONError(w, http.StatusNotFound, "not found")
			}
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *HTTPServer) jitCreateRequest(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var req struct {
		UserID      string `json:"user_id"`
		RoleID      string `json:"role_id"`
		Reason      string `json:"reason"`
		DurationMin int    `json:"duration_min"`
		ScopeType   string `json:"scope_type"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.UserID == "" || req.RoleID == "" || req.Reason == "" {
		writeJSONError(w, http.StatusBadRequest, "user_id, role_id, and reason are required")
		return
	}

	// SECURITY: Override body user_id with authenticated identity to prevent cross-user JIT submission.
	if uidStr := r.Header.Get("X-User-ID"); uidStr != "" {
		req.UserID = uidStr
	}
	if req.DurationMin <= 0 || req.DurationMin > 480 {
		req.DurationMin = 60 // default 1h, max 8h
	}
	if req.ScopeType == "" {
		req.ScopeType = "tenant"
	}

	// (#501 R288) discarded parse errors persisted uuid.Nil user/role ids
	// into jit_requests with a 201 - downstream approval/elevation against
	// the nil role failed later.
	userID, uerr := uuid.Parse(req.UserID)
	if uerr != nil {
		// (#812 family R65) was an inline {"error":"..."} flat envelope;
		// the same function's other 400s use the structured writeJSONError
		// envelope - one endpoint must not flip shapes by failure path.
		writeJSONError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}
	roleID, rerr := uuid.Parse(req.RoleID)
	if rerr != nil {
		writeJSONError(w, http.StatusBadRequest, "valid role_id is required") // (#812 family R65)
		return
	}

	jitReq := &repository.JITRequest{
		ID:          uuid.New(),
		TenantID:    tc.TenantID,
		UserID:      userID,
		RoleID:      roleID,
		ScopeType:   req.ScopeType,
		Reason:      req.Reason,
		DurationMin: req.DurationMin,
		Status:      "pending",
	}

	// (#822 R46) idempotency for the retry window: the platform has no
	// Idempotency-Key implementation, so a client timeout+retry created a
	// SECOND pending request for the same user/role - both approvable,
	// yielding a double-elevation window. Dedup on the existing pending
	// request: a retry returns the SAME request (200) instead of creating
	// another (201).
	if pending, err := s.jitRepo.List(r.Context(), tc.TenantID, "pending", &userID); err == nil {
		for _, p := range pending {
			if p.RoleID == roleID {
				writeJSON(w, http.StatusOK, map[string]any{
					"request":   p,
					"duplicate": true,
					"note":      "an identical pending JIT request already exists; returning it",
				})
				return
			}
		}
	}

	if err := s.jitRepo.Create(r.Context(), jitReq); err != nil {
		log.Printf("JIT create error: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to create JIT request")
		return
	}

	s.publishAuditEvent("jit.request", "success", "jit_request", jitReq.ID, tc.TenantID)

	writeJSON(w, http.StatusCreated, jitReq)
}

func (s *HTTPServer) jitListRequests(w http.ResponseWriter, r *http.Request) {
	// SECURITY (#921 R46): tenant-wide listings expose other users'
	// role/reason/approver data - gate like approve/reject/revoke.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	status := r.URL.Query().Get("status")
	if status != "" {
		// (#871 R69) whitelist the lifecycle vocabulary instead of accepting
		// any free string into the WHERE (dirty-data face; parameterized SQL
		// so no injection, but unknown values returned empty lists silently).
		switch status {
		case "pending", "active", "revoked", "expired":
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid status filter")
			return
		}
	}
	var userID *uuid.UUID
	if uidStr := r.URL.Query().Get("user_id"); uidStr != "" {
		uid, err := uuid.Parse(uidStr)
		if err != nil {
			// (#871 R69) silently dropping the filter returned the whole tenant.
			writeJSONError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		userID = &uid
	}

	requests, err := s.jitRepo.List(r.Context(), tc.TenantID, status, userID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list JIT requests")
		return
	}
	if requests == nil {
		requests = []*repository.JITRequest{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": requests, "total": len(requests)})
}

func (s *HTTPServer) jitListActive(w http.ResponseWriter, r *http.Request) {
	// SECURITY (#921 R46): admin-only, same as jitListRequests.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	requests, err := s.jitRepo.List(r.Context(), tc.TenantID, "active", nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list active JIT requests")
		return
	}
	if requests == nil {
		requests = []*repository.JITRequest{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": requests, "total": len(requests)})
}

func (s *HTTPServer) jitApprove(w http.ResponseWriter, r *http.Request, reqID uuid.UUID) {
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	// Get approver ID from header.
	// (#948 R55) Fail closed (#79 R36 canon): unparseable X-User-ID used to
	// degrade to uuid.Nil, voiding the self-approval (SoD) guard below and
	// wiping the approver audit attribution.
	approverID, err := uuid.Parse(r.Header.Get("X-User-ID"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "authenticated caller (X-User-ID) required")
		return
	}

	// Fetch the request to get duration.
	jitReq, err := s.jitRepo.GetByID(r.Context(), reqID)
	if err != nil || jitReq == nil {
		writeJSONError(w, http.StatusNotFound, "JIT request not found")
		return
	}
	// SECURITY: verify the JIT request belongs to the caller's tenant.
	if tc != nil && jitReq.TenantID != tc.TenantID {
		writeJSONError(w, http.StatusForbidden, "JIT request does not belong to caller's tenant")
		return
	}
	if jitReq.Status != "pending" {
		writeJSONError(w, http.StatusConflict, "JIT request is not pending")
		return
	}

	// SECURITY: Prevent self-approval (separation of duties).
	if approverID == jitReq.UserID {
		writeJSONError(w, http.StatusForbidden, "cannot approve your own JIT request")
		return
	}

	// (#836 R51) single UTC computation, reused verbatim for BOTH the
	// AssignRole expiry and the response - the old code took time.Now()
	// twice (response vs grant drifted by processing latency) in local
	// time, serialized as RFC3339Nano with a local offset.
	expiresAt := time.Now().UTC().Add(time.Duration(jitReq.DurationMin) * time.Minute)

	// SECURITY: Prevent granting instance-level system roles via JIT.
	// Check BEFORE committing DB approval to avoid irreconcilable state.
	if s.roleSvc != nil {
		role, err := s.roleSvc.GetRole(r.Context(), jitReq.RoleID)
		if err != nil || role == nil {
			// SECURITY (R22 P1): fail-closed — if we can't resolve the role,
			// don't risk granting a system role.
			writeJSONError(w, http.StatusForbidden, "cannot resolve role for JIT approval")
			return
		}
		// Check SystemRole flag instead of hardcoded key list —
		// covers all system roles including custom keys.
		if role.SystemRole {
			writeJSONError(w, http.StatusForbidden, "cannot grant system role via JIT")
			return
		}
		// Also reject known privileged role keys as defense-in-depth.
		privilegedKeys := map[string]bool{
			"platform:admin": true, "system:admin": true, "tenant:admin": true, "administrator": true,
		}
		if privilegedKeys[role.Key] {
			writeJSONError(w, http.StatusForbidden, "cannot grant instance-level role via JIT")
			return
		}
		// (#65 R31) SoD enforcement on the JIT path too - it grants a real
		// role via AssignRole and must not bypass separation of duties.
		// Checked BEFORE the DB approval commit, like the privilege gates.
		// (#586 R29) fail-closed: lookup errors reject the approval (503)
		// instead of skip-and-allow.
		reason, blocked, sodErr := s.checkSODForAssignment(r.Context(), tc.TenantID, jitReq.UserID, role.Key)
		if sodErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "SoD check unavailable; approval rejected")
			return
		}
		if blocked {
			writeJSONError(w, http.StatusForbidden, "SoD violation: "+reason)
			return
		}
	}

	// (#1003 R79) the SQL CAS guard decides the race: a 0-row update means a
	// concurrent approve/reject won between our GetByID read and this UPDATE.
	// The loser must NOT AssignRole a second time nor fake success.
	approved, err := s.jitRepo.Approve(r.Context(), reqID, approverID, expiresAt)
	if err != nil {
		log.Printf("JIT approve error: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to approve JIT request")
		return
	}
	if !approved {
		s.publishAuditEvent("jit.approve", "failure", "jit_request", reqID, tc.TenantID)
		writeJSONError(w, http.StatusConflict, "JIT request is no longer pending")
		return
	}

	// Bind the role temporarily (expires_at set via UserRole) - reuses the
	// SAME expiresAt the response reports (#836 R51).
	if s.roleSvc != nil {
		if err := s.roleSvc.AssignRole(r.Context(), jitReq.UserID, jitReq.RoleID, domain.ScopeGlobal, tc.TenantID, approverID, &expiresAt); err != nil {
			// (#847 R56) approve-side mirror of #179: the DB already says
			// active, so a swallowed error would leave the user with ZERO
			// bindings while the audit trail records success. Revert to
			// pending, audit failure, and 500 instead of faking active.
			log.Printf("JIT approve: AssignRole failed (%v); reverting request to pending", err)
			if rerr := s.jitRepo.RevertToPending(r.Context(), reqID); rerr != nil {
				log.Printf("JIT approve: revert to pending also failed: %v (request %s left active WITHOUT role binding - manual reconciliation needed)", rerr, reqID)
			}
			s.publishAuditEvent("jit.approve", "failure", "jit_request", reqID, tc.TenantID)
			writeJSONError(w, http.StatusInternalServerError, "failed to bind role; approval reverted to pending")
			return
		}
		// (#1009 R82) approve∥revoke interleaving: a concurrent revoke/reject/
		// expiry that flips the request off 'active' between our CAS commit
		// and this binding already ran its RevokeRoleTemporaryOnly BEFORE the
		// binding existed (0-row no-op) - the orphan would keep the granted
		// role alive until expires_at while the request reads revoked. Re-read
		// the status and reclaim the binding if we lost that race (a read
		// error does NOT undo the binding we just wrote: log and stand on our
		// own CAS result).
		// (#1011 R83) the read-error branch now actually logs (the R82 comment
		// promised it) and the 409 wording no longer claims "reclaimed" when
		// the reclaim itself failed - the old fixed message told the client no
		// manual action was needed while the log demanded it.
		cur, gerr := s.jitRepo.GetByID(r.Context(), reqID)
		if gerr != nil {
			log.Printf("JIT approve: post-bind status re-read failed (%v) - request %s may have been revoked concurrently; standing on our own CAS result (binding persists until expires_at or manual revoke)", gerr, reqID)
		} else if cur != nil && cur.Status != "active" {
			reclaimMsg := "role binding reclaimed"
			if rerr := s.roleSvc.RevokeRoleTemporaryOnly(r.Context(), jitReq.UserID, jitReq.RoleID, domain.ScopeGlobal, tc.TenantID); rerr != nil {
				log.Printf("JIT approve: request flipped to %q mid-approval but binding reclaim failed: %v (request %s - revoke the role binding manually)", cur.Status, rerr, reqID)
				reclaimMsg = "role binding may need manual revocation"
			}
			s.publishAuditEvent("jit.approve", "failure", "jit_request", reqID, tc.TenantID)
			writeJSONError(w, http.StatusConflict, "JIT request was revoked during approval; "+reclaimMsg)
			return
		}
	}

	s.publishAuditEvent("jit.approve", "success", "jit_request", reqID, tc.TenantID)
	writeJSON(w, http.StatusOK, map[string]any{"status": "active", "expires_at": expiresAt.Format(time.RFC3339)}) // (#836 R51) second-precision canon, matches elevate
}

func (s *HTTPServer) jitReject(w http.ResponseWriter, r *http.Request, reqID uuid.UUID) {
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	// SECURITY: verify the JIT request belongs to the caller's tenant.
	jitReq, err := s.jitRepo.GetByID(r.Context(), reqID)
	if err != nil || jitReq == nil {
		writeJSONError(w, http.StatusNotFound, "JIT request not found")
		return
	}
	if jitReq.TenantID != tc.TenantID {
		writeJSONError(w, http.StatusNotFound, "JIT request not found")
		return
	}

	// (#948 R55) Fail closed (#79 R36 canon): unparseable X-User-ID used to
	// degrade to uuid.Nil, wiping the rejecter audit attribution (Reject
	// stores it as the decided_by actor).
	approverID, err := uuid.Parse(r.Header.Get("X-User-ID"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "authenticated caller (X-User-ID) required")
		return
	}

	// (#1003 R79) CAS visibility: a 0-row loser would answer 200
	// "rejected" for a request a concurrent approve already activated.
	rejected, err := s.jitRepo.Reject(r.Context(), reqID, approverID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to reject JIT request")
		return
	}
	if !rejected {
		s.publishAuditEvent("jit.reject", "failure", "jit_request", reqID, tc.TenantID)
		writeJSONError(w, http.StatusConflict, "JIT request is no longer pending")
		return
	}

	s.publishAuditEvent("jit.reject", "success", "jit_request", reqID, tc.TenantID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (s *HTTPServer) jitRevoke(w http.ResponseWriter, r *http.Request, reqID uuid.UUID) {
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var body struct {
		Reason string `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Reason == "" {
		body.Reason = "manual_revoke"
	}

	// Fetch to get user/role for revocation.
	jitReq, err := s.jitRepo.GetByID(r.Context(), reqID)
	if err != nil || jitReq == nil {
		writeJSONError(w, http.StatusNotFound, "JIT request not found")
		return
	}
	// SECURITY: verify ownership
	if jitReq.TenantID != tc.TenantID {
		writeJSONError(w, http.StatusNotFound, "JIT request not found")
		return
	}

	// (#1003 R79) CAS visibility: a 0-row loser must not revoke the role
	// binding (a concurrent expiry already did) nor fake success.
	revoked, err := s.jitRepo.Revoke(r.Context(), reqID, body.Reason)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to revoke JIT request")
		return
	}
	if !revoked {
		s.publishAuditEvent("jit.revoke", "failure", "jit_request", reqID, tc.TenantID)
		writeJSONError(w, http.StatusConflict, "JIT request is no longer active")
		return
	}

	// Revoke the role binding.
	if s.roleSvc != nil {
		// (#179 R71) the discarded error let the binding survive while the
		// caller (incident-response) received 200 revoked + success audit.
		if err := s.roleSvc.RevokeRoleTemporaryOnly(r.Context(), jitReq.UserID, jitReq.RoleID, domain.ScopeGlobal, tc.TenantID); err != nil {
			s.publishAuditEvent("jit.revoke", "failure", "jit_request", reqID, tc.TenantID)
			writeJSONError(w, http.StatusInternalServerError, "JIT request revoked but role binding revocation failed - revoke the role binding manually")
			return
		}
	}

	s.publishAuditEvent("jit.revoke", "success", "jit_request", reqID, tc.TenantID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// StartJITExpiryJanitor runs a background goroutine that periodically cleans up
// expired JIT requests and revokes their temporary role bindings.
// Call once at server startup: go StartJITExpiryJanitor(s, ctx)
func StartJITExpiryJanitor(s *HTTPServer, ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// (#464 family, R83) per-tick recover, NOT an entry-level defer
			// recover(): that shape still exits the goroutine on the first
			// panic - expired JIT requests would never be marked and bindings
			// never reclaimed until process restart. Policy-side sibling of
			// the audit nats_consumer fix; the janitorTick seam keeps the
			// panic path injectable for tests.
			janitorTick(s, ctx)
		}
	}
}

// janitorTick runs one JIT expiry sweep behind a per-tick recover (#464
// family canon): a panicking tick is logged and skipped; the loop survives.
func janitorTick(s *HTTPServer, ctx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("JIT expiry janitor: panic during cleanup tick: %v", rec)
		}
	}()
	cleanupExpiredJIT(s, ctx)
}

// cleanupExpiredJIT finds active JIT requests past their expiry, marks them expired,
// and revokes the corresponding role bindings.
func cleanupExpiredJIT(s *HTTPServer, ctx context.Context) {
	if s.jitRepo == nil {
		return
	}
	expired, err := s.jitRepo.ListExpired(ctx)
	if err != nil {
		log.Printf("JIT expiry cleanup: ListExpired error: %v", err)
		return
	}
	for _, jitReq := range expired {
		// (#179 R71) revoke the binding BEFORE MarkExpired: MarkExpired flips
		// status to 'expired' so ListExpired never re-enumerates the request
		// again - a failed revoke used to be PERMANENT (privileged binding
		// retained indefinitely) while a success audit was published.
		if s.roleSvc != nil {
			if err := s.roleSvc.RevokeRoleTemporaryOnly(ctx, jitReq.UserID, jitReq.RoleID, domain.ScopeGlobal, jitReq.TenantID); err != nil {
				log.Printf("JIT expiry cleanup: role revoke for %s failed (request stays active, retried next tick): %v", jitReq.ID, err)
				s.publishAuditEvent("jit.expired", "failure", "jit_request", jitReq.ID, jitReq.TenantID)
				continue // still status='active' -> retried next tick
			}
		}
		// (#1003 R79) CAS visibility: a manual revoke that won the race
		// leaves 0 rows here - skip the fake jit.expired success audit.
		marked, err := s.jitRepo.MarkExpired(ctx, jitReq.ID, jitReq.TenantID)
		if err != nil {
			log.Printf("JIT expiry cleanup: MarkExpired %s error: %v", jitReq.ID, err)
			continue
		}
		if !marked {
			log.Printf("JIT expiry cleanup: %s no longer active (handled concurrently), skipping expiry audit", jitReq.ID)
			continue
		}
		s.publishAuditEvent("jit.expired", "success", "jit_request", jitReq.ID, jitReq.TenantID)
		log.Printf("JIT expiry cleanup: expired request %s (user=%s role=%s)", jitReq.ID, jitReq.UserID, jitReq.RoleID)
	}
}
