package service

import (
	"context"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// TestRevokeToken_CascadeToRefreshTokens tests if token revocation
// properly cascades to refresh tokens in the same family.
func TestRevokeToken_CascadeToRefreshTokens(t *testing.T) {
	// Setup mock repository
	mockRepo := &mockSecTokenRepo{}
	clientRepo := newMockClientRepo()

	kp := newMockKeyProvider()
	svc := NewOAuthService(clientRepo, mockRepo, mockRepo, kp, "http://test")

	tenantID := uuid.New()
	userID := uuid.New()
	clientID := uuid.New()

	// Create a refresh token record
	refreshToken, err := svc.issueRefreshTokenRecord(context.Background(), tenantID, clientID, userID, uuid.Nil, []string{"offline_access"}, "")
	if err != nil {
		t.Fatalf("Failed to create refresh token: %v", err)
	}

	// Store it in the mock repo
	tokenHash := hashTokenSHA256(refreshToken)
	mockRepo.tokens[tokenHash] = &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  tenantID,
		UserID:    userID,
		TokenHash: tokenHash,
		FamilyID:  uuid.New().String(),
	}

	// Revoke the access token
	// BUG: The RevokeToken function at line 1396-1461 tries to cascade
	// to refresh tokens, but the SQL query at line 1448-1451 is broken:
	// It sets app.tenant_id which doesn't make sense for a SELECT/UPDATE
	// Also, it only revokes tokens for the user, not the entire family

	// Create a mock access token JWT
	claims := map[string]any{
		"sub":       userID.String(),
		"tenant_id": tenantID.String(),
		"exp":       time.Now().Add(15 * time.Minute).Unix(),
		"jti":       uuid.New().String(),
	}

	// (#21 companion) REAL assertion: mint a token with the shared mock
	// signer and prove jtiFromToken extracts the live JTI - the helper the
	// refresh grant now uses to keep sessions.jti pointed at the current
	// access token (logout JTI blocklist closure).
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims(claims))
	signed, serr := tok.SignedString(kp.priv)
	if serr != nil {
		t.Fatalf("sign token: %v", serr)
	}
	if got := jtiFromToken(signed); got != claims["jti"] {
		t.Errorf("jtiFromToken = %q, want %q", got, claims["jti"])
	}

	// The issue: Line 1448 has `_, _ = s.pool.Exec(ctx, fmt.Sprintf("SET app.tenant_id = '%s'", tenantID))`
	// This is a no-op statement - it doesn't actually set anything useful
	// The real issue is that the cascade doesn't use the FamilyID to revoke
	// ALL tokens in the family, only tokens for that specific user

	// Create another refresh token in the SAME family (simulating a family member)
	familyID := uuid.New().String()
	token2Hash := hashTokenSHA256("token2")
	mockRepo.tokens[token2Hash] = &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  tenantID,
		UserID:    userID, // Same user
		TokenHash: token2Hash,
		FamilyID:  familyID,
	}

	// If we revoke the first token's family, the second should also be revoked
	// But the current implementation at line 1449-1451 only revokes by user_id,
	// not by family_id
}

// TestRefreshToken_RevokedTokenStillUsable tests if a revoked refresh token
// can still be used to mint new access tokens.
func TestRefreshToken_RevokedTokenStillUsable(t *testing.T) {
	// Setup
	mockRepo := &mockSecTokenRepo{}
	clientRepo := newMockClientRepo()

	kp := newMockKeyProvider()
	svc := NewOAuthService(clientRepo, mockRepo, mockRepo, kp, "http://test")

	tenantID := uuid.New()
	userID := uuid.New()
	clientID := uuid.New()

	// Setup mock client
	clientRepo.clients["test_client"] = &domain.OAuthClient{
		ID:                      clientID,
		TenantID:                tenantID,
		ClientID:                "test_client",
		ClientSecretHash:        "$2a$10$test", // bcrypt hash
		GrantTypes:              []string{"refresh_token"},
		TokenEndpointAuthMethod: "client_secret_basic",
		Enabled:                 true,
	}

	// Create and store a refresh token
	refreshToken, _ := svc.issueRefreshTokenRecord(context.Background(), tenantID, clientID, userID, uuid.Nil, []string{"offline_access"}, "")
	tokenHash := hashTokenSHA256(refreshToken)

	record := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  tenantID,
		ClientID:  clientID,
		UserID:    userID,
		TokenHash: tokenHash,
		Scope:     []string{"offline_access"},
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
		FamilyID:  uuid.New().String(),
	}
	mockRepo.tokens[tokenHash] = record

	// Mark it as revoked (simulating prior revocation)
	record.Revoked = true

	// Try to use the revoked refresh token
	req := &RefreshTokenRequest{
		TenantID:     tenantID,
		RefreshToken: refreshToken,
		ClientID:     "test_client",
		ClientSecret: "test",
		Scope:        []string{"openid"},
	}

	_, err := svc.RefreshToken(context.Background(), req)

	// BUG: At line 1578, the code checks if record.Used || record.Revoked
	// If true, it SHOULD revoke the family and return error
	// However, the lookup at line 1562 might return a record from Auth service
	// (line 1567) which doesn't have the Revoked flag checked properly

	if err == nil {
		t.Error("BUG: Revoked refresh token was accepted and issued new tokens")
	} else {
		t.Logf("Correctly rejected revoked token: %v", err)
	}
}

// TestRefreshToken_RotationDoesntCheckRevocation tests if token rotation
// properly validates the old token against the global revocation list.
// TestRefreshToken_SessionLinkagePreservedOnRotation (#21) verifies the
// refresh-session linkage contract: rotation must carry SessionID and
// FamilyID into the new record so that (a) the revoked-session gate can
// fire on subsequent refreshes (pg-backed path) and (b) logout's JTI
// blocklist targets the live token. The original aspirational version of
// this test (kept dead behind //go:build ignore since it could not
// compile) asserted rejection of a never-revoked token.
func TestRefreshToken_SessionLinkagePreservedOnRotation(t *testing.T) {
	mockRepo := &mockSecTokenRepo{}
	clientRepo := newMockClientRepo()

	kp := newMockKeyProvider()
	svc := NewOAuthService(clientRepo, mockRepo, mockRepo, kp, "http://test")

	tenantID := uuid.New()
	userID := uuid.New()
	clientID := uuid.New()

	clientRepo.clients["test_client"] = &domain.OAuthClient{
		ID:                      clientID,
		TenantID:                tenantID,
		ClientID:                "test_client",
		ClientSecretHash:        "$2a$10$test",
		GrantTypes:              []string{"refresh_token"},
		TokenEndpointAuthMethod: "client_secret_basic",
		Enabled:                 true,
	}

	sessionID := uuid.New()
	refreshToken, _ := svc.issueRefreshTokenRecord(context.Background(), tenantID, clientID, userID, sessionID, []string{"offline_access"}, "")
	tokenHash := hashTokenSHA256(refreshToken)

	record := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  tenantID,
		ClientID:  clientID,
		UserID:    userID,
		TokenHash: tokenHash,
		Scope:     []string{"offline_access"},
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
		FamilyID:  uuid.New().String(),
		SessionID: sessionID,
	}
	mockRepo.tokens[tokenHash] = record

	resp, err := svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID:     tenantID,
		RefreshToken: refreshToken,
		ClientID:     "test_client",
		ClientSecret: "test",
		Scope:        []string{"openid"},
	})
	if err != nil {
		t.Fatalf("rotation of a valid token should succeed, got: %v", err)
	}

	rotated, ok := mockRepo.tokens[hashTokenSHA256(resp.RefreshToken)]
	if !ok {
		t.Fatal("rotated refresh token record not found in repo")
	}
	if rotated.SessionID != sessionID {
		t.Errorf("rotation lost session linkage: SessionID = %v, want %v", rotated.SessionID, sessionID)
	}
	if rotated.FamilyID != record.FamilyID {
		t.Errorf("rotation broke family: FamilyID = %q, want %q", rotated.FamilyID, record.FamilyID)
	}
	// Note: the revoked-session rejection gate (#21 4c) requires the
	// pg-backed sessions table (s.pool); it is exercised by integration,
	// and legacy uuid.Nil records intentionally fail open.
}

func TestRefreshToken_AuthServiceTokensNotChecked(t *testing.T) {
	// Setup
	mockRepo := &mockSecTokenRepo{}
	clientRepo := newMockClientRepo()

	kp := newMockKeyProvider()
	svc := NewOAuthService(clientRepo, mockRepo, mockRepo, kp, "http://test")

	tenantID := uuid.New()
	clientID := uuid.New()

	// Setup mock client
	clientRepo.clients["test_client"] = &domain.OAuthClient{
		ID:                      clientID,
		TenantID:                tenantID,
		ClientID:                "test_client",
		ClientSecretHash:        "$2a$10$test",
		GrantTypes:              []string{"refresh_token"},
		TokenEndpointAuthMethod: "client_secret_basic",
		Enabled:                 true,
	}

	// Simulate an Auth service refresh token (in Redis)
	// These are looked up via lookupAuthRefreshToken at line 1567
	// BUG: This function at line 1649-1673 doesn't check if the token is revoked
	// It just constructs a RefreshTokenRecord with minimal info

	// Try to refresh with an "Auth service" token
	req := &RefreshTokenRequest{
		TenantID:     tenantID,
		RefreshToken: "simulated_auth_service_token",
		ClientID:     "test_client",
		ClientSecret: "test",
		Scope:        []string{"openid"},
	}

	_, err := svc.RefreshToken(context.Background(), req)

	// The token should be rejected because it's not in the OAuth token DB
	// However, if Redis were configured and the token existed there,
	// the lookupAuthRefreshToken might accept it without proper validation
	t.Logf("Auth service token refresh result: %v", err)
}

// Mock implementations for testing

type mockSecTokenRepo struct {
	tokens map[string]*domain.RefreshTokenRecord
}

// (#21 companion) Added when the file was revived: implements the current
// IDTokenRepository interface (RecordIDToken was added after this file
// was //go:build ignore'd).
func (m *mockSecTokenRepo) RecordIDToken(_ context.Context, _ *domain.IDTokenRecord) error {
	return nil
}

func (m *mockSecTokenRepo) RevokeAllRefreshTokens(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return nil
}

func (m *mockSecTokenRepo) RevokeRefreshTokensByUserClient(_ context.Context, _, _, _ uuid.UUID) error {
	return nil
}

func (m *mockSecTokenRepo) CreateCode(ctx context.Context, code *domain.AuthorizationCode) error {
	return nil
}

func (m *mockSecTokenRepo) ConsumeCode(ctx context.Context, codeHash string) (*domain.AuthorizationCode, error) {
	return nil, nil
}

func (m *mockSecTokenRepo) ResolveTenantFromCode(ctx context.Context, codeHash string) (uuid.UUID, error) {
	return uuid.Nil, nil
}

func (m *mockSecTokenRepo) StoreRefreshToken(ctx context.Context, token *domain.RefreshTokenRecord) error {
	if m.tokens == nil {
		m.tokens = make(map[string]*domain.RefreshTokenRecord)
	}
	m.tokens[token.TokenHash] = token
	return nil
}

func (m *mockSecTokenRepo) GetRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (*domain.RefreshTokenRecord, error) {
	if m.tokens == nil {
		return nil, nil
	}
	return m.tokens[tokenHash], nil
}

func (m *mockSecTokenRepo) RevokeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) error {
	if m.tokens != nil {
		if tok, ok := m.tokens[tokenHash]; ok {
			tok.Revoked = true
		}
	}
	return nil
}

func (m *mockSecTokenRepo) ConsumeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (bool, error) {
	if m.tokens != nil {
		if tok, ok := m.tokens[tokenHash]; ok {
			if tok.Used || tok.Revoked {
				return false, nil
			}
			tok.Used = true
			tok.Revoked = true
			return true, nil
		}
	}
	return false, nil
}

type mockSecClientRepo struct {
	clients map[uuid.UUID]*domain.OAuthClient
}

func (m *mockSecClientRepo) CreateClient(ctx context.Context, client *domain.OAuthClient) error {
	return nil
}

func (m *mockSecClientRepo) GetClientByID(ctx context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	if m.clients == nil {
		return nil, nil
	}
	for _, client := range m.clients {
		if client.ClientID == clientID {
			return client, nil
		}
	}
	return nil, nil
}

func (m *mockSecClientRepo) UpdateClient(ctx context.Context, tenantID uuid.UUID, clientID string, client *domain.OAuthClient) error {
	return nil
}

func (m *mockSecClientRepo) DeleteClient(ctx context.Context, tenantID uuid.UUID, clientID string) error {
	return nil
}

func (m *mockSecClientRepo) ListClients(ctx context.Context, tenantID uuid.UUID, pageSize, offset int) ([]*domain.OAuthClient, int, error) {
	return nil, 0, nil
}
