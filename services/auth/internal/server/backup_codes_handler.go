package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ggid/ggid/pkg/crypto"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// --- Backup Codes (MFA Recovery Codes) ---

// backupCodesGenerateRequest is the body for POST /api/v1/auth/mfa/backup-codes/generate.
type backupCodesGenerateRequest struct {
	UserID string `json:"user_id"`
	// (#495 R281) password re-auth: backup-code regeneration mints
	// single-use MFA-bypass credentials and returns them in plaintext -
	// the exact threat model mfaDisable's KB-269 password gate defends
	// (stolen session token), previously with zero re-auth here.
	Password string `json:"password"`
}

// backupCodesGenerate handles POST /api/v1/auth/mfa/backup-codes/generate.
// Generates 10 new single-use backup codes for the user. Existing codes are replaced.
// The plaintext codes are returned only once — the caller must store them securely.
func (h *Handler) backupCodesGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req backupCodesGenerateRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// SECURITY (R16 P0): Never trust body user_id — always extract from
	// JWT (gateway-verified). body user_id is ignored entirely.
	req.UserID = "" // discard any body-supplied user_id
	req.UserID = r.Header.Get("X-User-ID")
	if req.UserID == "" {
		// Fallback: parse from JWT
		authHeader := r.Header.Get("Authorization")
		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims := jwt.MapClaims{}
		_, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		})
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		req.UserID, _ = claims["sub"].(string)
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#495 R281) KB-269-family step-up: require password re-auth before
	// minting new backup codes (mirror of mfaDisable in http.go:1516).
	// A stolen session token must not be enough to obtain persistent
	// MFA-bypass credentials.
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "password is required to regenerate backup codes")
		return
	}
	verified := false
	if h.pool != nil {
		var storedHash string
		qerr := h.pool.QueryRow(r.Context(),
			`SELECT c.secret FROM credentials c
		 JOIN users u ON u.id = $1 AND u.tenant_id = c.tenant_id
		 WHERE c.identifier = u.username AND c.type = 'password' AND c.enabled = true`,
			userID).Scan(&storedHash)
		if qerr == nil && storedHash != "" {
			match, _ := crypto.VerifyPassword(req.Password, storedHash)
			verified = match
		}
	}
	if !verified {
		slog.Error("backup codes generate: re-auth failed", "user_id", req.UserID)
		writeError(w, http.StatusUnauthorized, "password verification failed")
		return
	}

	bcs := h.authSvc.BackupCodeService()
	if bcs == nil {
		writeJSON(w, http.StatusOK, map[string]any{"codes": []any{}, "count": 0})
		return
	}

	codes, err := bcs.GenerateBackupCodes(r.Context(), userID)
	if err != nil {
		slog.Error("backup code generation error", "user_id", req.UserID, "error", err)
		writeInternalError(w, "backup_codes_generate", err)
		return
	}

	// Audit: backup codes generated
	if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
		h.publishAuditEvent("user.mfa.backup_codes.generated", "success", tc.TenantID, userID)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"codes":      codes,
		"count":      len(codes),
		"warning":    "Store these codes securely. They will not be shown again.",
		"expires_in": "until regenerated",
	})
}

// backupCodesRemaining handles GET /api/v1/auth/mfa/backup-codes/remaining?user_id=xxx.
// Returns the count of unused backup codes remaining for the user.
func (h *Handler) backupCodesRemaining(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: Prefer JWT-authenticated user_id. Query param user_id is a known
	// IDOR vector — only use it if no JWT/X-User-ID is available (admin queries).
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		// Extract user_id from JWT token in Authorization header.
		authHeader := r.Header.Get("Authorization")
		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims := jwt.MapClaims{}
		_, parseErr := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		})
		if parseErr != nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		userIDStr, _ = claims["sub"].(string)
	}
	if userIDStr == "" {
		// Last resort: query param (admin queries only — gateway RBAC protects this).
		userIDStr = r.URL.Query().Get("user_id")
	}

	if userIDStr == "" {
		writeError(w, http.StatusBadRequest, "user_id is required")
		return
	}

	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	bcs := h.authSvc.BackupCodeService()
	if bcs == nil {
		writeJSON(w, http.StatusOK, map[string]any{"codes": []any{}, "count": 0})
		return
	}

	remaining, err := bcs.RemainingBackupCodes(r.Context(), tc.TenantID, userID)
	if err != nil {
		writeInternalError(w, "backup_codes_remaining", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":   userID.String(),
		"remaining": remaining,
		"total":     10,
	})
}
