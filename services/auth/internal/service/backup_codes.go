package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// BackupCode represents a stored (hashed) TOTP backup code.
type BackupCode struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
	CodeHash  string
	UsedAt    *time.Time
	CreatedAt time.Time
}

// BackupCodeRepository stores backup codes.
type BackupCodeRepository interface {
	Create(ctx context.Context, codes []*BackupCode) error
	ListUnused(ctx context.Context, tenantID, userID uuid.UUID) ([]*BackupCode, error)
	MarkUsed(ctx context.Context, id uuid.UUID) error
	DeleteAll(ctx context.Context, tenantID, userID uuid.UUID) error
}

// inMemBackupCodeRepo is the default in-memory implementation.
type inMemBackupCodeRepo struct {
	mu    sync.Mutex
	codes map[uuid.UUID]*BackupCode
}

// NewInMemBackupCodeRepo creates an in-memory backup code repository.
func NewInMemBackupCodeRepo() BackupCodeRepository {
	return &inMemBackupCodeRepo{codes: make(map[uuid.UUID]*BackupCode)}
}

func (r *inMemBackupCodeRepo) Create(_ context.Context, codes []*BackupCode) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range codes {
		r.codes[c.ID] = c
	}
	return nil
}

func (r *inMemBackupCodeRepo) ListUnused(_ context.Context, _, _ uuid.UUID) ([]*BackupCode, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result []*BackupCode
	for _, c := range r.codes {
		if c.UsedAt == nil {
			result = append(result, c)
		}
	}
	return result, nil
}

func (r *inMemBackupCodeRepo) MarkUsed(_ context.Context, id uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.codes[id]; ok {
		// SECURITY: Only mark as used if not already used. Prevents concurrent
		// requests from consuming the same backup code (MFA bypass).
		if c.UsedAt != nil {
			return errBackupCodeConsumed
		}
		now := time.Now()
		c.UsedAt = &now
		return nil
	}
	return fmt.Errorf("backup code not found")
}

func (r *inMemBackupCodeRepo) DeleteAll(_ context.Context, _, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, c := range r.codes {
		if c.UserID == userID {
			delete(r.codes, id)
		}
	}
	return nil
}

// BackupCodeService manages generation, verification, and invalidation of
// TOTP backup codes. Each user gets 10 single-use codes formatted as
// XXXX-XXXX (8 alphanumeric characters).
type BackupCodeService struct {
	repo BackupCodeRepository
}

// NewBackupCodeService creates a new BackupCodeService.
func NewBackupCodeService(repo BackupCodeRepository) *BackupCodeService {
	return &BackupCodeService{repo: repo}
}

const backupCodeCount = 10

// GenerateBackupCodes creates 10 new backup codes for a user.
// Returns the plaintext codes (shown once to the user) and hashes them for storage.
// Any existing codes are replaced.
func (s *BackupCodeService) GenerateBackupCodes(ctx context.Context, userID uuid.UUID) ([]string, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("tenant context required")
	}

	// Delete existing codes.
	// (#180 R71) the discarded delete let OLD codes survive alongside the
	// new ones when the delete failed but the insert succeeded - a leaked
	// code remained a working MFA fallback after a rotation the user
	// believed invalidated it. Fail the rotation instead: old-invalid-
	// before-new-valid ordering.
	if err := s.repo.DeleteAll(ctx, tc.TenantID, userID); err != nil {
		return nil, fmt.Errorf("delete existing backup codes: %w", err)
	}

	// Generate all 10 random codes first (crypto/rand is fast).
	type codePair struct {
		plain string
		hash  string
	}
	// (#720 R76 sa-45 P2-3) hash with the deterministic fast-lookup format:
	// backup codes carry ~40 bits of crypto/rand entropy behind password
	// (+MFA) auth, so the argon2 KDF is unnecessary here. This also removes
	// the 4-way semaphore + ~2.5s rotation latency and the ~256MB argon2
	// peak that motivated it (generation is now instant + constant memory).
	pairs := make([]codePair, backupCodeCount)
	for i := range pairs {
		code, err := generateBackupCode()
		if err != nil {
			return nil, err
		}
		pairs[i].plain = code
		pairs[i].hash = crypto.HashBackupCode(code)
	}

	// Build result slices.
	plainCodes := make([]string, backupCodeCount)
	hashed := make([]*BackupCode, backupCodeCount)
	now := time.Now()
	for i := 0; i < backupCodeCount; i++ {
		plainCodes[i] = pairs[i].plain
		hashed[i] = &BackupCode{
			ID:        uuid.New(),
			TenantID:  tc.TenantID,
			UserID:    userID,
			CodeHash:  pairs[i].hash,
			CreatedAt: now,
		}
	}

	if err := s.repo.Create(ctx, hashed); err != nil {
		return nil, fmt.Errorf("store backup codes: %w", err)
	}

	return plainCodes, nil
}

// VerifyBackupCode checks a backup code against the user's stored codes.
// If valid, the code is marked as used (single-use enforcement).
func (s *BackupCodeService) VerifyBackupCode(ctx context.Context, tenantID, userID uuid.UUID, code string) error {
	codes, err := s.repo.ListUnused(ctx, tenantID, userID)
	if err != nil {
		return fmt.Errorf("list backup codes: %w", err)
	}

	for _, bc := range codes {
		// (#720) deterministic hmac1 rows match with one constant-time
		// compare; legacy argon2 rows (pre-R76) keep the slow path until
		// the user regenerates (rotation deletes old rows).
		if crypto.MatchBackupCodeHash(code, bc.CodeHash) {
			// Atomic single-use: MarkUsed has WHERE used_at IS NULL, so concurrent
			// requests racing on the same code lose with errBackupCodeConsumed —
			// only that may continue to the next candidate; infra failures
			// propagate (the caller holds a valid code).
			if err := s.repo.MarkUsed(ctx, bc.ID); err != nil {
				if !errors.Is(err, errBackupCodeConsumed) {
					return fmt.Errorf("consume backup code: %w", err)
				}
				continue
			}
			return nil
		}
		if crypto.IsLegacyBackupCodeHash(bc.CodeHash) {
			if ok, _ := crypto.VerifyPassword(code, bc.CodeHash); ok {
				if err := s.repo.MarkUsed(ctx, bc.ID); err != nil {
					if !errors.Is(err, errBackupCodeConsumed) {
						return fmt.Errorf("consume backup code: %w", err)
					}
					continue
				}
				return nil
			}
		}
	}

	return ErrInvalidBackupCode
}

// RemainingBackupCodes returns the count of unused backup codes.
func (s *BackupCodeService) RemainingBackupCodes(ctx context.Context, tenantID, userID uuid.UUID) (int, error) {
	codes, err := s.repo.ListUnused(ctx, tenantID, userID)
	if err != nil {
		return 0, err
	}
	return len(codes), nil
}

// generateBackupCode creates a cryptographically random code in XXXX-XXXX format.
func generateBackupCode() (string, error) {
	const charset = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no ambiguous chars
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate backup code: crypto/rand failed: %w", err)
	}
	for i := range b {
		b[i] = charset[int(b[i])%len(charset)]
	}
	return fmt.Sprintf("%s-%s", string(b[:4]), string(b[4:])), nil
}

// ErrInvalidBackupCode is returned when a backup code is invalid or already used.
var ErrInvalidBackupCode = fmt.Errorf("invalid or used backup code")

// errBackupCodeConsumed reports that MarkUsed lost the single-use race (row
// already consumed). VerifyBackupCode treats ONLY this as "try the next
// code"; any other MarkUsed error (pool exhaustion, timeout, infra failure)
// propagates so a caller holding a VALID code gets an honest error instead
// of a misleading ErrInvalidBackupCode (R482 sa-51 F4).
var errBackupCodeConsumed = errors.New("backup code already consumed")

// Suppress unused import guard.
var _ = strings.TrimSpace
