package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// SessionRevokeUserRequest is the body for POST /api/v1/auth/sessions/revoke-user.
type SessionRevokeUserRequest struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Reason   string `json:"reason"`
}

// handleRevokeUser revokes all sessions for a user (admin endpoint, JWT auth required).
// POST /api/v1/auth/sessions/revoke-user
//
// Performs multi-layer revocation:
//   - DB sessions marked revoked
//   - Redis JTI blocklist updated (gateway CAECheck will 401 revoked tokens)
//   - Refresh tokens revoked
//   - Audit event published
func (h *Handler) handleRevokeUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req SessionRevokeUserRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// SECURITY: admin-only endpoint.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// SECURITY: tenant_id from body must match caller's tenant (from gateway-set header).
	// Only platform:admin can operate cross-tenant.
	callerTenantStr := r.Header.Get("X-Tenant-ID")
	tenantID, err := uuid.Parse(req.TenantID)
	if err != nil {
		// Fall back to header tenant if body tenant_id is empty.
		tenantID, err = uuid.Parse(callerTenantStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "valid tenant_id is required")
			return
		}
	}
	// If body tenant_id differs from caller's tenant, require platform:admin.
	if callerTenantStr != "" && tenantID.String() != callerTenantStr {
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "cross-tenant revocation requires platform:admin scope")
			return
		}
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}

	if req.Reason == "" {
		req.Reason = "admin_revocation"
	}

	if h.revocationMgr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "no_active_sessions", "revoked": 0})
		return
	}

	result, err := h.revocationMgr.RevokeUser(r.Context(), tenantID, userID, req.Reason)
	if err != nil {
		slog.Error("revoke-user error", "error", err)
		writeError(w, http.StatusInternalServerError, "revocation failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "revoked",
		"sessions_revoked": result.SessionsRevoked,
		"jtis_blocked":     result.JTIsBlocked,
		"refresh_revoked":  result.RefreshRevoked,
	})
}

// handleInternalRevokeUser is the InternalAuth-protected endpoint for cross-service
// session revocation (e.g. audit/ITDR service triggering revocation via NATS).
// POST /api/v1/auth/internal/revoke-user
func (h *Handler) handleInternalRevokeUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#85 R38) SECURITY: fail-closed - an existing internal endpoint must not
	// silently skip HMAC verification when the secret is unconfigured (the old
	// `if h.internalSecret != ""` made an unset secret an open door).
	if h.internalSecret == "" {
		writeError(w, http.StatusServiceUnavailable, "internal auth not configured")
		return
	}
	if !h.verifyInternalSignature(r) {
		writeError(w, http.StatusUnauthorized, "invalid internal auth signature")
		return
	}

	var req SessionRevokeUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tenantID, err := uuid.Parse(req.TenantID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid tenant_id is required")
		return
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}

	if req.Reason == "" {
		req.Reason = "internal_revocation"
	}

	if h.revocationMgr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "no_active_sessions", "revoked": 0})
		return
	}

	result, err := h.revocationMgr.RevokeUser(r.Context(), tenantID, userID, req.Reason)
	if err != nil {
		slog.Error("internal revoke-user error", "error", err)
		writeError(w, http.StatusInternalServerError, "revocation failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "revoked",
		"sessions_revoked": result.SessionsRevoked,
		"jtis_blocked":     result.JTIsBlocked,
		"refresh_revoked":  result.RefreshRevoked,
	})
}

// verifyInternalSignature checks the HMAC-SHA256 signature on an internal request.
// Uses current secret, with fallback to previous secret for key rotation.
// Replay protection: rejects timestamps whose |now - ts| exceeds 120 seconds in
// EITHER direction (#85 R38 - a future timestamp used to pass forever because
// time.Since went negative).
// Body binding (#85 R38): the signed message includes the CLIENT-CLAIMED body
// hash, so verification now (a) requires a non-empty X-Internal-Body-Hash,
// (b) computes sha256 over the ACTUAL request body and constant-time-compares
// it against the claim, and (c) restores the body for the handler to decode.
// NOTE: the gateway Director signer (gateway internal_auth.go) signs a
// different payload (serviceName|ts|reqID|method|path, no body hash) for a
// different verifier (pkg/middleware.InternalAuthPathOnly); THIS endpoint's
// scheme is its own - callers must sign POST:|path|ts|sha256(body) hex.
func (h *Handler) verifyInternalSignature(r *http.Request) bool {
	sig := r.Header.Get("X-Internal-Signature")
	ts := r.Header.Get("X-Internal-Timestamp")
	bodyHash := r.Header.Get("X-Internal-Body-Hash")
	if sig == "" || ts == "" || bodyHash == "" {
		return false
	}

	// Replay protection: symmetric window - reject stale AND future timestamps.
	tsInt, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if drift := time.Since(time.Unix(tsInt, 0)); drift > 120*time.Second || drift < -120*time.Second {
		return false
	}

	// Bind the actual body: read it fully, hash it, compare to the claim.
	const maxBody = 1 << 20 // 1MB
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return false
	}
	sum := sha256.Sum256(body)
	computedHash := hex.EncodeToString(sum[:])
	if !hmac.Equal([]byte(computedHash), []byte(bodyHash)) {
		return false
	}
	// Restore the body so the handler can decode it after verification.
	r.Body = io.NopCloser(bytes.NewReader(body))

	// Verify against current secret.
	if matchHMAC(r.URL.Path, ts, bodyHash, h.internalSecret, sig) {
		return true
	}

	// Fallback to previous secret during rotation.
	if h.internalPrevSecret != "" {
		return matchHMAC(r.URL.Path, ts, bodyHash, h.internalPrevSecret, sig)
	}

	return false
}

// matchHMAC computes HMAC-SHA256(method + path + timestamp + bodyHash, secret) and compares.
func matchHMAC(path, ts, bodyHash, secret, expected string) bool {
	message := "POST:" + path + ":" + ts + ":" + bodyHash
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	computed := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(computed), []byte(expected))
}
