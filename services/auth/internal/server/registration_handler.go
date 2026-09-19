package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jackc/pgx/v5/pgxpool"
)

// isUniqueViolation returns true if err is a Postgres unique constraint
// violation (SQLSTATE 23505), used to convert race-condition INSERT failures
// into clean 409 Conflict responses instead of 500.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return stderrors.As(err, &pgErr) && pgErr.Code == "23505"
}

// VerificationToken tracks email verification + password reset tokens.
type VerificationToken struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	Token     string     `json:"-"` // never expose in API responses
	Type      string     `json:"type"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
}

// RegisterRequest holds self-registration input.
type RegisterRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

// verificationRepo manages verification tokens in PG.
type verificationRepo struct {
	pool *pgxpool.Pool
}

func newVerificationRepo(pool *pgxpool.Pool) *verificationRepo {
	return &verificationRepo{pool: pool}
}

func (r *verificationRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS verification_tokens (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id TEXT NOT NULL, token TEXT NOT NULL UNIQUE,
			type TEXT NOT NULL, expires_at TIMESTAMPTZ NOT NULL,
			used_at TIMESTAMPTZ, created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_verif_token ON verification_tokens(token);
		CREATE INDEX IF NOT EXISTS idx_verif_user ON verification_tokens(user_id, type);
	`)
	return err
}

func (r *verificationRepo) CreateToken(ctx context.Context, userID, tokenType string, ttl time.Duration) (*VerificationToken, error) {
	token := &VerificationToken{
		ID: uuid.New().String(), UserID: userID,
		Token: uuid.New().String(), Type: tokenType,
		ExpiresAt: time.Now().UTC().Add(ttl),
	}
	if r.pool == nil {
		return token, nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO verification_tokens (user_id,token,type,expires_at) VALUES ($1,$2,$3,$4)`,
		token.UserID, token.Token, token.Type, token.ExpiresAt)
	return token, err
}

func (r *verificationRepo) ValidateToken(ctx context.Context, tokenStr, tokenType string) (*VerificationToken, error) {
	if r.pool == nil {
		return nil, fmt.Errorf("not found")
	}
	t := &VerificationToken{}
	err := r.pool.QueryRow(ctx,
		`SELECT id,user_id,token,type,expires_at,used_at FROM verification_tokens
		 WHERE token=$1 AND type=$2 AND used_at IS NULL AND expires_at > now()`,
		tokenStr, tokenType,
	).Scan(&t.ID, &t.UserID, &t.Token, &t.Type, &t.ExpiresAt, &t.UsedAt)
	if err != nil {
		return nil, fmt.Errorf("invalid or expired token")
	}
	return t, nil
}

func (r *verificationRepo) MarkUsed(ctx context.Context, tokenID string) error {
	if r.pool == nil {
		return nil
	}
	// (#929 R48) atomic single-use consumption (backup_codes_pg.go /
	// tap engine.go precedent): guard on used_at IS NULL so a concurrent
	// double-spend of the same token loses here instead of both passing
	// ValidateToken and both marking used.
	tag, err := r.pool.Exec(ctx, `UPDATE verification_tokens SET used_at=now() WHERE id=$1 AND used_at IS NULL`, tokenID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("token already used or not found")
	}
	return nil
}

// --- Validation Helpers ---

func validateEmail(email string) bool {
	_, err := mail.ParseAddress(email)
	return err == nil
}

func validatePassword(password string) bool {
	if len(password) < 8 || len(password) > 64 {
		return false
	}
	hasUpper, hasLower, hasDigit := false, false, false
	for _, c := range password {
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	return hasUpper && hasLower && hasDigit
}

// --- HTTP Handlers ---

// POST /api/v1/auth/register
//
//nolint:unused// alternative handler

// GET /api/v1/auth/verify-email?token=xxx
//
//nolint:unused// alternative handler

// POST /api/v1/auth/forgot-password
//
//nolint:unused// alternative handler

// POST /api/v1/auth/reset-password
//
//nolint:unused// alternative handler

// PUT /api/v1/auth/profile
//
//nolint:unused// alternative handler
func (h *Handler) handleProfileUpdate(w http.ResponseWriter, r *http.Request) {
	// GET returns current user profile from JWT
	if r.Method == http.MethodGet {
		authHeader := r.Header.Get("Authorization")
		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims := jwt.MapClaims{}
		_, profileErr := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		})
		if profileErr != nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		userSub, _ := claims["sub"].(string)
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":   userSub,
			"tenant_id": tenantIDStr,
			"username":  claims["preferred_username"],
			"scopes":    claims["scopes"],
		})
		return
	}

	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		DisplayName string `json:"display_name"`
		Phone       string `json:"phone"`
		Email       string `json:"email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Email != "" && !validateEmail(req.Email) {
		writeError(w, http.StatusBadRequest, "invalid email format")
		return
	}
	// (#159 R64) length caps mirroring the admin twin (identity http.go,
	// R57 #139): this self-service path used to pass raw values into
	// UPDATE users against VARCHAR(200)/20/255 columns - any authenticated
	// user could trigger a pgx overflow 500.
	if len(req.DisplayName) > 200 {
		writeError(w, http.StatusBadRequest, "display_name too long (max 200)")
		return
	}
	if len(req.Phone) > 20 {
		writeError(w, http.StatusBadRequest, "phone too long (max 20)")
		return
	}
	if len(req.Email) > 255 {
		writeError(w, http.StatusBadRequest, "email too long (max 255)")
		return
	}
	needsReverification := req.Email != ""

	// Extract user ID from JWT for the UPDATE.
	// SECURITY: verify token signature (defense-in-depth — gateway already validates).
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
		// SECURITY: verify signing method to prevent algorithm confusion
		if !ggidcrypto.IsSupportedAlg(tok.Method.Alg()) {
			return nil, fmt.Errorf("unexpected signing method: %v", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	})
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	userSub, _ := claims["sub"].(string)

	// Persist profile changes to the database.
	if h.pool != nil && userSub != "" {
		var execErr error
		if req.Email != "" {
			_, execErr = h.pool.Exec(r.Context(),
				`UPDATE users SET display_name = $1, phone = $2, email = $3, email_verified = false WHERE id = $4`,
				req.DisplayName, req.Phone, req.Email, userSub)
		} else {
			_, execErr = h.pool.Exec(r.Context(),
				`UPDATE users SET display_name = $1, phone = $2 WHERE id = $3`,
				req.DisplayName, req.Phone, userSub)
		}
		if execErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to update profile")
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":                  "updated",
		"display_name":            req.DisplayName,
		"phone":                   req.Phone,
		"email_changed":           needsReverification,
		"reverification_required": needsReverification,
	})
}

func (h *Handler) SetVerificationRepo(repo *verificationRepo) {
	h.verificationRepo = repo
}

var _ = strings.TrimSpace
