package server

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/mail"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
)

// POST /api/v1/users/jit-provision
func (h *HTTPHandler) handleJITProvision(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Provider    string         `json:"provider"`
		ExternalID  string         `json:"external_id"`
		Email       string         `json:"email"`
		Username    string         `json:"username"`
		DisplayName string         `json:"display_name"`
		Attributes  map[string]any `json:"attributes"`
		TenantID    string         `json:"tenant_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Provider == "" || req.ExternalID == "" {
		writeJSONError(w, http.StatusBadRequest, "provider and external_id are required")
		return
	}
	if req.Email == "" {
		writeJSONError(w, http.StatusBadRequest, "email is required")
		return
	}
	// (#R50 backlog, landed R51) email format+length: this path bypassed the
	// createUser HTTP validation - arbitrary 1MB strings could be persisted
	// as email/username and flowed into ILIKE search (wildcard full-scan).
	if _, err := mail.ParseAddress(req.Email); err != nil || len(req.Email) > 320 {
		writeJSONError(w, http.StatusBadRequest, "invalid email address")
		return
	}
	if req.Username != "" && len(req.Username) > 255 {
		writeJSONError(w, http.StatusBadRequest, "username too long (max 255)")
		return
	}

	// SECURITY (R10): derive the tenant from the caller context — never
	// trust body tenant_id (a tenant admin could provision users into
	// other tenants; a parse failure silently produced uuid.Nil).
	callerTenant := r.Header.Get("X-Tenant-ID")
	if callerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantID, err := uuid.Parse(callerTenant)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant context")
		return
	}
	if req.Username == "" {
		// (#255 R103) derive the username from the email LOCAL PART - the
		// old fallback used the full email, which CreateUser now rejects
		// (username charset) because an @-bearing username collides with
		// the email namespace in credential lookup.
		local := req.Email
		if i := strings.Index(local, "@"); i > 0 {
			local = local[:i]
		}
		local = strings.ToLower(strings.TrimSpace(local))
		// keep only charset-safe runes; fall back if nothing survives
		safe := strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
				return r
			}
			return -1
		}, local)
		if safe == "" {
			safe = "user"
		}
		req.Username = safe
		// Collision with an existing tenant username: suffix with a short
		// hash of the email so JIT stays deterministic and non-failing.
		if existing, _ := h.svc.GetUserByUsername(r.Context(), tenantID, req.Username); existing != nil {
			sum := sha256.Sum256([]byte(req.Email))
			req.Username = fmt.Sprintf("%s-%x", safe, sum[:3])
		}
	}

	// Check existing by email.
	// (#126 R52) this is the hottest path in the service (every external
	// IdP login) - it previously ran ListUsers({Search}) = BEGIN + COUNT
	// + SELECT with TWO trigram ILIKE scans + COMMIT, then linear matching,
	// where a unique-index point query exists (GetUserByEmail).
	if existing, _ := h.svc.GetUserByEmail(ctx, tenantID, req.Email); existing != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "existing",
			"user_id":  existing.ID.String(),
			"username": existing.Username,
			"email":    existing.Email,
			"provider": req.Provider,
			"linked":   true,
		})
		return
	}

	// Create new user
	input := &domain.CreateUserInput{
		TenantID:    tenantID,
		Username:    req.Username,
		Email:       req.Email,
		DisplayName: req.DisplayName,
	}

	user, err := h.svc.CreateUser(ctx, input)
	if err != nil {
		// (sa-121 residual, landed R54) concurrent first-logins with the
		// same email: the loser's CreateUser maps the unique violation to
		// AlreadyExists - degrade to the existing-user branch instead of
		// a misleading 500 (retry would hit the point query anyway).
		if gerr, ok := ggiderrors.AsGGIDError(err); ok && gerr.Code == ggiderrors.ErrAlreadyExists {
			if existing, _ := h.svc.GetUserByEmail(ctx, tenantID, req.Email); existing != nil {
				writeJSON(w, http.StatusOK, map[string]any{
					"status":   "existing",
					"user_id":  existing.ID.String(),
					"username": existing.Username,
					"email":    existing.Email,
					"provider": req.Provider,
					"linked":   true,
				})
				return
			}
		}
		slog.Error("jit provision error", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to provision user")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":         "created",
		"user_id":        user.ID.String(),
		"username":       user.Username,
		"email":          user.Email,
		"display_name":   user.DisplayName,
		"provider":       req.Provider,
		"external_id":    req.ExternalID,
		"email_verified": true,
		"user_status":    string(user.Status),
		"provisioned_at": time.Now().UTC().Format(time.RFC3339),
	})
}
