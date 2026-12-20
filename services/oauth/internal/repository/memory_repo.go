package repository

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

var (
	ErrClientNotFound = fmt.Errorf("client not found")
	// ErrSecretRotatedConflict (#669 R58): optimistic-concurrency guard for
	// UpdateClientSecret - the stored hash moved between read and write.
	ErrSecretRotatedConflict = fmt.Errorf("client secret rotated concurrently")
	ErrCodeNotFound          = fmt.Errorf("authorization code not found")
)

// MemoryClientRepository is an in-memory ClientRepository for when DB is unavailable.
type MemoryClientRepository struct {
	mu      sync.RWMutex
	clients map[string]*domain.OAuthClient
}

func NewMemoryClientRepository() *MemoryClientRepository {
	return &MemoryClientRepository{clients: make(map[string]*domain.OAuthClient)}
}

func (r *MemoryClientRepository) CreateClient(_ context.Context, client *domain.OAuthClient) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clients[client.ClientID] = client
	return nil
}

func (r *MemoryClientRepository) GetClientByID(_ context.Context, _ uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.clients[clientID]
	if !ok {
		return nil, ErrClientNotFound
	}
	return c, nil
}

func (r *MemoryClientRepository) ListClients(_ context.Context, _ uuid.UUID, pageSize, offset int) ([]*domain.OAuthClient, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	all := make([]*domain.OAuthClient, 0, len(r.clients))
	for _, c := range r.clients {
		all = append(all, c)
	}
	total := len(all)
	if offset >= total {
		return []*domain.OAuthClient{}, total, nil
	}
	end := offset + pageSize
	if end > total {
		end = total
	}
	if pageSize <= 0 {
		end = total
	}
	return all[offset:end], total, nil
}

// UpdateClientSecret (#228 R91) mirrors the PG targeted-column semantics.
func (r *MemoryClientRepository) UpdateClientSecret(_ context.Context, _ uuid.UUID, clientID, expectedOldHash, newSecretHash string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.clients[clientID]
	if !ok {
		return ErrClientNotFound
	}
	// (#669 R58) optimistic concurrency, mirroring the pg guard.
	if c.ClientSecretHash != expectedOldHash {
		return ErrSecretRotatedConflict
	}
	c.ClientSecretHash = newSecretHash
	return nil
}

func (r *MemoryClientRepository) UpdateClient(_ context.Context, _ uuid.UUID, clientID string, client *domain.OAuthClient) (*domain.OAuthClient, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.clients[clientID]; !ok {
		return nil, ErrClientNotFound
	}
	r.clients[clientID] = client
	return client, nil
}

func (r *MemoryClientRepository) DeleteClient(_ context.Context, _ uuid.UUID, clientID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.clients[clientID]; !ok {
		return ErrClientNotFound
	}
	delete(r.clients, clientID)
	return nil
}

// MemoryCodeRepository is an in-memory AuthorizationCodeRepository.
type MemoryCodeRepository struct {
	mu    sync.RWMutex
	codes map[string]*domain.AuthorizationCode
}

func NewMemoryCodeRepository() *MemoryCodeRepository {
	return &MemoryCodeRepository{codes: make(map[string]*domain.AuthorizationCode)}
}

func (r *MemoryCodeRepository) CreateCode(_ context.Context, code *domain.AuthorizationCode) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.codes[code.CodeHash] = code
	return nil
}

func (r *MemoryCodeRepository) ResolveTenantFromCode(_ context.Context, codeHash string) (uuid.UUID, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	code, ok := r.codes[codeHash]
	if !ok || code.Used || code.ExpiresAt.Before(time.Now()) {
		return uuid.Nil, fmt.Errorf("code not found")
	}
	return code.TenantID, nil
}

func (r *MemoryCodeRepository) ConsumeCode(_ context.Context, codeHash string) (*domain.AuthorizationCode, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.codes[codeHash]
	if !ok {
		return nil, ErrCodeNotFound
	}
	// (#928 R48) contract parity with the PG twin (consumeCodeSQL: used=false
	// AND expires_at>NOW()) and the mock contract in oauth_service_test.go:
	// expired/used codes must not be redeemable. Delete so the entry does
	// not linger either way.
	if c.Used || c.ExpiresAt.Before(time.Now()) {
		delete(r.codes, codeHash)
		return nil, fmt.Errorf("authorization code expired or already used")
	}
	delete(r.codes, codeHash)
	return c, nil
}

// MemoryIDTokenRepository is an in-memory IDTokenRepository.
type MemoryIDTokenRepository struct {
	mu      sync.RWMutex
	tokens  map[string]*domain.IDTokenRecord
	refresh map[string]*domain.RefreshTokenRecord
}

func NewMemoryIDTokenRepository() *MemoryIDTokenRepository {
	return &MemoryIDTokenRepository{
		tokens:  make(map[string]*domain.IDTokenRecord),
		refresh: make(map[string]*domain.RefreshTokenRecord),
	}
}

func (r *MemoryIDTokenRepository) RecordIDToken(_ context.Context, record *domain.IDTokenRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tokens[record.JTI] = record
	return nil
}

func (r *MemoryIDTokenRepository) StoreRefreshToken(_ context.Context, record *domain.RefreshTokenRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := record.TenantID.String() + ":" + record.TokenHash
	r.refresh[key] = record
	return nil
}

func (r *MemoryIDTokenRepository) GetRefreshToken(_ context.Context, tenantID uuid.UUID, tokenHash string) (*domain.RefreshTokenRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	// Nil tenant = lookup by hash only (RFC 7009 /revoke carries no tenant
	// context; the hash is a SHA-256 of a high-entropy token). Mirrors pgIDTokenRepo.
	if tenantID == uuid.Nil {
		for _, c := range r.refresh {
			if c.TokenHash == tokenHash {
				return c, nil
			}
		}
		return nil, fmt.Errorf("refresh token not found")
	}
	key := tenantID.String() + ":" + tokenHash
	c, ok := r.refresh[key]
	if !ok {
		return nil, fmt.Errorf("refresh token not found")
	}
	return c, nil
}

func (r *MemoryIDTokenRepository) RevokeRefreshToken(_ context.Context, tenantID uuid.UUID, tokenHash string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	// The row is kept and marked, as pgIDTokenRepo does: a token revoked on
	// logout (RFC 7009), by expiry or for an inactive user answers a later
	// presentation as a used one, which is what the service decides on. A nil
	// tenant marks by hash alone (RFC 7009 /revoke carries no tenant context;
	// the hash is of a high-entropy token).
	for k, c := range r.refresh {
		if c.TokenHash != tokenHash || (tenantID != uuid.Nil && c.TenantID != tenantID) {
			continue
		}
		c.Revoked, c.Used = true, true
		r.refresh[k] = c
	}
	return nil
}

// ConsumeRefreshToken atomically marks the token used+revoked if currently
// unused and unrevoked. consumed=false means already consumed or missing.
// As RevokeRefreshToken it keeps the record so reuse detection can see the
// used state; only it writes used_at, which starts the replay grace.
func (r *MemoryIDTokenRepository) ConsumeRefreshToken(_ context.Context, tenantID uuid.UUID, tokenHash string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := tenantID.String() + ":" + tokenHash
	c, ok := r.refresh[key]
	if !ok || c.Used || c.Revoked {
		return false, nil
	}
	c.Used = true
	c.Revoked = true
	now := time.Now()
	c.UsedAt = &now // starts the refresh replay grace, as in pgIDTokenRepo
	return true, nil
}

// ClaimRefreshReplay mirrors pgIDTokenRepo.ClaimRefreshReplay: the token is
// marked replayed once, when a rotation consumed it at most grace ago and its
// family still holds a live token - the successor of the lost rotation.
func (r *MemoryIDTokenRepository) ClaimRefreshReplay(_ context.Context, tenantID uuid.UUID, tokenHash, familyID string, grace time.Duration) (bool, time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.refresh[tenantID.String()+":"+tokenHash]
	if !ok || !c.Used || c.UsedAt == nil || c.ReplayedAt != nil || time.Since(*c.UsedAt) > grace {
		return false, time.Time{}, nil
	}
	if r.liveInFamily(tenantID, familyID) == 0 {
		return false, time.Time{}, nil
	}
	now := time.Now()
	c.ReplayedAt = &now
	return true, *c.UsedAt, nil
}

// liveInFamily counts the family's refresh tokens that are not revoked. The
// caller holds r.mu.
func (r *MemoryIDTokenRepository) liveInFamily(tenantID uuid.UUID, familyID string) int {
	n := 0
	for _, rec := range r.refresh {
		if rec.TenantID == tenantID && rec.FamilyID == familyID && !rec.Revoked {
			n++
		}
	}
	return n
}

// CountLiveRefreshTokensByFamily mirrors pgIDTokenRepo (the service's
// FamilyLiveness capability).
func (r *MemoryIDTokenRepository) CountLiveRefreshTokensByFamily(_ context.Context, tenantID uuid.UUID, familyID string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.liveInFamily(tenantID, familyID), nil
}

// RevokeRefreshTokensByFamily mirrors pgIDTokenRepo: every token of the
// family is marked revoked (the service's FamilyRevoker capability).
func (r *MemoryIDTokenRepository) RevokeRefreshTokensByFamily(_ context.Context, tenantID uuid.UUID, familyID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.refresh {
		if rec.TenantID == tenantID && rec.FamilyID == familyID {
			rec.Revoked = true
		}
	}
	return nil
}

func (r *MemoryIDTokenRepository) RevokeRefreshTokensByUserClient(_ context.Context, tenantID, userID, clientID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, rec := range r.refresh {
		if rec.TenantID == tenantID && rec.UserID == userID && rec.ClientID == clientID {
			rec.Revoked = true
			r.refresh[k] = rec
		}
	}
	return nil
}

func (r *MemoryIDTokenRepository) RevokeAllRefreshTokens(_ context.Context, _, _ uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Simplified: clear all (proper impl would filter by clientID)
	r.refresh = make(map[string]*domain.RefreshTokenRecord)
	return nil
}
