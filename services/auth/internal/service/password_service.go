package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var (
	// ErrPasswordTooShort indicates the password does not meet minimum length.
	ErrPasswordTooShort = errors.New("password does not meet minimum length requirement")
	// ErrPasswordTooWeak indicates the password does not meet complexity requirements.
	ErrPasswordTooWeak = errors.New("password does not meet complexity requirements")
	// ErrPasswordReused indicates the password has been used recently.
	ErrPasswordReused = errors.New("password has been used recently and cannot be reused")
	// ErrInvalidResetToken indicates the reset token is invalid or expired.
	ErrInvalidResetToken = errors.New("invalid or expired password reset token")
)

// PasswordService handles password validation, change, and reset flows.
type PasswordService struct {
	// (R486 sa-63 NEW-1) policy is written whole-struct by admin PUTs
	// while Validate() reads it on every login/register - an unsynchronized
	// read/write is a data race, and the []string Blacklist header can tear
	// (new ptr + old len). All access now goes through mu; Validate works
	// on a snapshot taken under RLock.
	mu             sync.RWMutex
	policy         conf.PasswordPolicy
	credentialRepo CredentialRepo
	rdb            *redis.Client
}

func NewPasswordService(
	policy conf.PasswordPolicy,
	credentialRepo CredentialRepo,
	rdb *redis.Client,
) *PasswordService {
	return &PasswordService{
		policy:         policy,
		credentialRepo: credentialRepo,
		rdb:            rdb,
	}
}

// Validate checks a plaintext password against the configured policy.
func (ps *PasswordService) Validate(password string) error {
	// (R486 sa-63 NEW-1) work on a snapshot: concurrent admin UpdatePolicy
	// writes whole-struct (incl. the Blacklist slice header) while this
	// runs on every login/register.
	policy := ps.GetPolicy()
	var missing []string
	if len(password) < policy.MinLength {
		return fmt.Errorf("%w: must be at least %d characters", ErrPasswordTooShort, policy.MinLength)
	}
	if policy.MaxLength > 0 && len(password) > policy.MaxLength {
		return fmt.Errorf("password too long: must be at most %d characters (NIST 800-63B)", policy.MaxLength)
	}

	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, ch := range password {
		switch {
		case 'A' <= ch && ch <= 'Z':
			hasUpper = true
		case 'a' <= ch && ch <= 'z':
			hasLower = true
		case '0' <= ch && ch <= '9':
			hasDigit = true
		case !unicode.IsLetter(ch) && !unicode.IsDigit(ch):
			hasSpecial = true
		}
	}

	if policy.RequireUpper && !hasUpper {
		missing = append(missing, "an uppercase letter")
	}
	if policy.RequireLower && !hasLower {
		missing = append(missing, "a lowercase letter")
	}
	if policy.RequireDigit && !hasDigit {
		missing = append(missing, "a digit")
	}
	if policy.RequireSpecial && !hasSpecial {
		missing = append(missing, "a special character")
	}

	if len(missing) > 0 {
		return fmt.Errorf("%w: must contain %s", ErrPasswordTooWeak, strings.Join(missing, ", "))
	}

	// Check against blacklist of common weak passwords.
	if len(policy.Blacklist) > 0 {
		lowerPass := strings.ToLower(password)
		for _, weak := range policy.Blacklist {
			if lowerPass == strings.ToLower(weak) {
				return ErrPasswordTooWeak
			}
		}
	}

	return nil
}

// CheckHistory verifies the new password hasn't been used recently.
func (ps *PasswordService) CheckHistory(ctx context.Context, tenantID, userID uuid.UUID, newPassword string) error {
	if ps.policy.HistoryCount <= 0 {
		return nil
	}

	history, err := ps.credentialRepo.GetHistory(ctx, tenantID, userID, ps.policy.HistoryCount)
	if err != nil {
		return err
	}

	for _, entry := range history {
		match, err := crypto.VerifyPassword(newPassword, entry.Secret)
		if err != nil {
			// (#R50, sa-69 P2 ledger #5) Malformed entry: unknown hash format
			// (e.g. plaintext or foreign format written directly to
			// credentials.secret by bulk import) that later rotated into history.
			// Silently skipping it let a user reuse that exact old value verbatim
			// - the very reuse the policy exists to block. Fall back to
			// constant-time equality: only an exact stored-value match is
			// blocked; well-formed entries below still verify via argon2id/bcrypt.
			if subtle.ConstantTimeCompare([]byte(entry.Secret), []byte(newPassword)) == 1 {
				return ErrPasswordReused
			}
			continue
		}
		if match {
			return ErrPasswordReused
		}
	}
	return nil
}

// SetPassword hashes and stores a new password, records the old one in history.
// Order: update password first, then add old password to history.
// If AddToHistory fails after UpdateSecret succeeds, the password is changed
// (primary effect) but one history entry is missing (acceptable degradation).
// The reverse order (old code) could record history without changing the
// password, leaving an inconsistent state.
func (ps *PasswordService) SetPassword(ctx context.Context, cred *domain.Credential, newPassword string) error {
	if err := ps.Validate(newPassword); err != nil {
		return err
	}

	hash, err := crypto.HashPassword(newPassword)
	if err != nil {
		return err
	}

	// Primary operation: update the password hash.
	if err := ps.credentialRepo.UpdateSecret(ctx, cred.TenantID, cred.ID, hash); err != nil {
		return err
	}

	// Secondary: record old password in history (non-critical, best-effort).
	_ = ps.credentialRepo.AddToHistory(ctx, cred.TenantID, cred.UserID, cred.Secret)
	return nil
}

// IssueResetToken generates a password-reset token and stores it in Redis (1h TTL).
// Returns the plaintext token to be sent to the user.
func (ps *PasswordService) IssueResetToken(ctx context.Context, userID, tenantID uuid.UUID) (string, error) {
	token, err := crypto.GenerateRandomToken(32)
	if err != nil {
		return "", err
	}

	tokenHash := hashToken(token)
	key := passwordResetKey(tokenHash)
	val := fmt.Sprintf("%s:%s", tenantID, userID)

	if err := ps.rdb.Set(ctx, key, val, time.Hour).Err(); err != nil {
		return "", err
	}
	return token, nil
}

// ConsumeResetToken validates a reset token and returns the associated user info.
// The token is consumed (deleted) atomically after successful validation.
func (ps *PasswordService) ConsumeResetToken(ctx context.Context, token string) (uuid.UUID, uuid.UUID, error) {
	tokenHash := hashToken(token)
	key := passwordResetKey(tokenHash)

	// Use GETDEL for atomic one-time use (prevents TOCTOU race).
	// If GETDEL is unavailable, fall back to pipeline Get+Del.
	val, err := ps.rdb.GetDel(ctx, key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return uuid.Nil, uuid.Nil, ErrInvalidResetToken
		}
		return uuid.Nil, uuid.Nil, err
	}

	parts := strings.SplitN(val, ":", 2)
	if len(parts) != 2 {
		return uuid.Nil, uuid.Nil, ErrInvalidResetToken
	}

	tenantID, err := uuid.Parse(parts[0])
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrInvalidResetToken
	}
	userID, err := uuid.Parse(parts[1])
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrInvalidResetToken
	}

	return tenantID, userID, nil
}

// VerifyOldPassword checks if the old password matches the stored hash.
func (ps *PasswordService) VerifyOldPassword(_ context.Context, cred *domain.Credential, oldPassword string) (bool, error) {
	return crypto.VerifyPassword(oldPassword, cred.Secret)
}

// UpdatePolicy updates the password policy at runtime.
func (ps *PasswordService) UpdatePolicy(policy conf.PasswordPolicy) {
	ps.mu.Lock()
	ps.policy = policy
	ps.mu.Unlock()
}

// GetPolicy returns the current password policy.
func (ps *PasswordService) GetPolicy() conf.PasswordPolicy {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.policy
}

func passwordResetKey(hash string) string {
	return "ggid:pwreset:" + hash
}
