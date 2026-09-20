package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/ggid/ggid/services/auth/internal/tap"
	"github.com/google/uuid"
)

// --- DTOs ---

type tapIssueRequest struct {
	UserID  string `json:"user_id"`
	Reason  string `json:"reason"`
	GroupID string `json:"group_id"`
	TTLMin  int    `json:"ttl_minutes"`
}

type tapBatchRequest struct {
	UserIDs []string `json:"user_ids"`
	Reason  string   `json:"reason"`
	GroupID string   `json:"group_id"`
	TTLMin  int      `json:"ttl_minutes"`
}

type tapPolicyRequest struct {
	AllowedGroups []string `json:"allowed_groups"`
	MaxPerDay     int      `json:"max_per_day"`
	TTLMinutes    int      `json:"ttl_minutes"`
}

type tapBatchResponse struct {
	Issued []tapIssueResult `json:"issued"`
	Errors []tapBatchError  `json:"errors,omitempty"`
}

type tapIssueResult struct {
	UserID    string `json:"user_id"`
	TAPID     string `json:"tap_id"`
	Code      string `json:"code"`
	ExpiresAt string `json:"expires_at"`
}

type tapBatchError struct {
	UserID string `json:"user_id"`
	Error  string `json:"error"`
}

// --- Setter ---

func (h *Handler) SetTAPEngine(engine *tap.Engine) {
	h.tapEngine = engine
}

func (h *Handler) SetTAPPolicyRepo(repo *repository.TAPPolicyRepository) {
	h.tapPolicyRepo = repo
}

// --- Handler ---

func (h *Handler) handleTAP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/tap")

	switch {
	case r.Method == http.MethodPost && path == "/batch":
		h.tapBatch(w, r)
	case r.Method == http.MethodGet && path == "/audit":
		h.tapAudit(w, r)
	case r.Method == http.MethodGet && path == "/policy":
		h.tapGetPolicy(w, r)
	case r.Method == http.MethodPut && path == "/policy":
		h.tapUpdatePolicy(w, r)
	case r.Method == http.MethodPost && (path == "" || path == "/"):
		h.tapIssue(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/user/"):
		h.tapListUser(w, r, strings.TrimPrefix(path, "/user/"))
	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// tapRequiresAdmin (#268 R109): minting an access-bypass code is an admin
// operation - the handler previously checked only tenant context, so any
// authenticated tenant user could mint TAP codes for arbitrary user ids.
func tapRequiresAdmin(w http.ResponseWriter, r *http.Request) bool {
	scopes := r.Header.Get("X-Scopes")
	if !hasAuthScope(scopes, "platform:admin") && !hasAuthScope(scopes, "tenant:admin") {
		errors.WriteSimpleAPIError(w, http.StatusForbidden, "FORBIDDEN", "admin scope required")
		return false
	}
	return true
}

// --- Single Issue ---

func (h *Handler) tapIssue(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	if !tapRequiresAdmin(w, r) {
		return
	}

	var req tapIssueRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	if req.UserID == "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "user_id is required")
		return
	}
	// (#268 R109) user_id is the identity a TAP code redeems as - it must
	// be a real user reference, not free text (was non-empty-only).
	if _, uerr := uuid.Parse(req.UserID); uerr != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "user_id must be a valid UUID")
		return
	}
	// (#268 R109) TTL floor AND ceiling: only the floor existed, so a
	// 190-year "temporary" pass persisted (values near MaxInt64 overflowed
	// the duration negative and silently became 15min - uneven, not safe).
	if req.TTLMin < 1 || req.TTLMin > 1440 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "ttl_minutes must be between 1 and 1440")
		return
	}

	// Check group policy.
	if h.tapPolicyRepo != nil && req.GroupID != "" {
		allowed, err := h.tapPolicyRepo.IsGroupAllowed(r.Context(), tc.TenantID, req.GroupID)
		if err != nil {
			// SECURITY (#196 R77): infra failure must not become allow.
			errors.WriteSimpleAPIError(w, http.StatusServiceUnavailable, "POLICY_UNAVAILABLE", "TAP policy check failed")
			return
		}
		if !allowed {
			errors.WriteSimpleAPIError(w, http.StatusForbidden, "POLICY_DENIED", "TAP not allowed for this group")
			return
		}
	}

	ttl := time.Duration(req.TTLMin) * time.Minute
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}

	if h.tapEngine == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	code, rec, err := h.tapEngine.Issue(r.Context(), tc.TenantID.String(), req.UserID, "admin", req.Reason, ttl)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to issue TAP")
		return
	}

	// Audit.
	h.publishAuditEventWithMeta(r,
		"tap.issue", "success",
		"temporary_access_pass", rec.ID, uuid.Nil,
		map[string]any{"user_id": req.UserID, "reason": req.Reason, "expires_at": rec.ExpiresAt},
	)

	writeJSON(w, http.StatusCreated, map[string]any{
		"tap_id":     rec.ID,
		"code":       code,
		"user_id":    req.UserID,
		"expires_at": rec.ExpiresAt,
	})
}

// --- Batch Issue ---

func (h *Handler) tapBatch(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	if !tapRequiresAdmin(w, r) {
		return
	}

	var req tapBatchRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	if len(req.UserIDs) == 0 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "user_ids array is required")
		return
	}
	if len(req.UserIDs) > 100 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "max 100 users per batch")
		return
	}
	// (#268 R109) every element must be a UUID (batch previously validated
	// nothing per element).
	for _, uid := range req.UserIDs {
		if _, uerr := uuid.Parse(uid); uerr != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "user_ids entries must be valid UUIDs")
			return
		}
	}

	// Check group policy.
	if h.tapPolicyRepo != nil && req.GroupID != "" {
		allowed, err := h.tapPolicyRepo.IsGroupAllowed(r.Context(), tc.TenantID, req.GroupID)
		if err != nil {
			// SECURITY (#196 R77): infra failure must not become allow.
			errors.WriteSimpleAPIError(w, http.StatusServiceUnavailable, "POLICY_UNAVAILABLE", "TAP policy check failed")
			return
		}
		if !allowed {
			errors.WriteSimpleAPIError(w, http.StatusForbidden, "POLICY_DENIED", "TAP not allowed for this group")
			return
		}
	}

	if req.TTLMin < 1 || req.TTLMin > 1440 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "ttl_minutes must be between 1 and 1440")
		return
	}
	ttl := time.Duration(req.TTLMin) * time.Minute

	if h.tapEngine == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	resp := tapBatchResponse{}
	for _, uid := range req.UserIDs {
		code, rec, err := h.tapEngine.Issue(r.Context(), tc.TenantID.String(), uid, "admin", req.Reason, ttl)
		if err != nil {
			// (#984 R67) the root cause used to vanish entirely — no log, and
			// the audit event below still said "success".
			slog.Warn("tap batch issue: issue failed", "user_id", uid, "error", err)
			resp.Errors = append(resp.Errors, tapBatchError{UserID: uid, Error: "failed to issue TAP code"})
			continue
		}
		resp.Issued = append(resp.Issued, tapIssueResult{
			UserID:    uid,
			TAPID:     rec.ID,
			Code:      code,
			ExpiresAt: rec.ExpiresAt.Format(time.RFC3339),
		})
	}

	// Audit batch. (#984 R67) result now reflects the actual outcome.
	h.publishAuditEventWithMeta(r,
		"tap.batch_issue", tapBatchAuditStatus(len(req.UserIDs), len(resp.Issued), len(resp.Errors)),
		"temporary_access_pass", "", uuid.Nil,
		map[string]any{"count": len(resp.Issued), "failed": len(resp.Errors), "reason": req.Reason},
	)

	writeJSON(w, http.StatusOK, resp)
}

// tapBatchAuditStatus derives the audit result for a batch issue from the
// outcome counts. (#984 R67) previously "success" unconditionally — an
// all-failed batch still recorded tap.batch_issue success count=0.
func tapBatchAuditStatus(requested, issued, failed int) string {
	switch {
	case failed == 0 && issued == requested:
		return "success"
	case issued == 0:
		return "failure"
	default:
		return "partial"
	}
}

// --- Audit Log ---

func (h *Handler) tapAudit(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	// (#271 R110) admin gate + tenant-scoped read (was: any tenant, any
	// user UUID, platform-wide history).
	if !tapRequiresAdmin(w, r) {
		return
	}

	userID := r.URL.Query().Get("user_id")
	if userID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"message": "specify user_id query param for TAP audit trail"})
		return
	}

	if h.tapEngine == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	records, err := h.tapEngine.ListUserTAPs(r.Context(), tc.TenantID.String(), userID)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to retrieve TAP audit")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

// --- Policy ---

func (h *Handler) tapGetPolicy(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}

	if h.tapPolicyRepo == nil {
		writeJSON(w, http.StatusOK, &repository.TAPPolicy{
			TenantID:      tc.TenantID,
			AllowedGroups: []string{},
			MaxPerDay:     10,
			TTLMinutes:    15,
		})
		return
	}

	policy, err := h.tapPolicyRepo.Get(r.Context(), tc.TenantID)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to get policy")
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (h *Handler) tapUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	// (#271 R110) policy rewrite is an admin operation, same as minting -
	// #268 gated the mint arms but missed this one.
	if !tapRequiresAdmin(w, r) {
		return
	}

	var req tapPolicyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}

	if req.MaxPerDay <= 0 {
		req.MaxPerDay = 10
	}
	if req.TTLMinutes <= 0 {
		req.TTLMinutes = 15
	}
	// (#573 E2 R327) upper bounds (floor-only family: par 600s R324, campaign
	// 720h R324): huge MaxPerDay disables the daily TAP issuance cap; huge
	// TTLMinutes persists absurd policies. No Duration*overflow consumer
	// exists (verified) - hygiene cap, not fail-open fix.
	if req.MaxPerDay > 10000 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "max_per_day too large (max 10000)")
		return
	}
	if req.TTLMinutes > 1440 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "ttl_minutes too large (max 1440)")
		return
	}

	policy := &repository.TAPPolicy{
		TenantID:      tc.TenantID,
		AllowedGroups: req.AllowedGroups,
		MaxPerDay:     req.MaxPerDay,
		TTLMinutes:    req.TTLMinutes,
	}

	if h.tapPolicyRepo != nil {
		if err := h.tapPolicyRepo.Upsert(r.Context(), policy); err != nil {
			errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to update policy")
			return
		}
	}

	// Audit.
	h.publishAuditEventWithMeta(r,
		"tap.policy.update", "success",
		"tap_policy", "", uuid.Nil,
		map[string]any{"allowed_groups": req.AllowedGroups, "max_per_day": req.MaxPerDay},
	)

	writeJSON(w, http.StatusOK, policy)
}

// --- List User TAPs ---

func (h *Handler) tapListUser(w http.ResponseWriter, r *http.Request, userID string) {
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	// (#271 R110) admin gate + tenant scope (was platform-wide by user id).
	if !tapRequiresAdmin(w, r) {
		return
	}

	if h.tapEngine == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}

	records, err := h.tapEngine.ListUserTAPs(r.Context(), tc.TenantID.String(), userID)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to list TAPs")
		return
	}
	writeJSON(w, http.StatusOK, records)
}
