package service

// The auth_ticket grant of the token endpoint.
//
// The auth service mints a one-time auth_ticket after it has established who
// is signing in (password, passkey, OTP, social sign-in, or an anonymous
// device session - POST /api/v1/auth/anonymous). The browser flows hand the
// ticket to /oauth/authorize and go on to an authorization code; a device
// session has no browser and no redirect URI, so the auth service redeems the
// ticket here, server to server, and answers its client with the tokens. The
// ticket is the whole proof: single use (GetDel), 60s, bound to a user and a
// tenant, and only the auth service writes it.
//
// Everything issued comes from the functions the authorization_code exchange
// uses (issueAccessTokenWithAMR, issueIDToken, issueRefreshTokenRecord), so a
// session started this way holds the same kind of tokens as any other.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// AuthTicketGrantType is the grant_type of the arm of the token endpoint that
// redeems an auth_ticket.
const AuthTicketGrantType = "urn:ggid:grant-type:auth-ticket"

// AuthTicketGrantRequest is what the token endpoint passes for that grant.
type AuthTicketGrantRequest struct {
	TenantID   uuid.UUID
	ClientID   string
	AuthTicket string
}

// AuthTicketGrant redeems a one-time auth_ticket for a public client of the
// ticket's tenant and answers the token set the authorization_code exchange
// would have produced for the ticket's scopes.
func (s *OAuthService) AuthTicketGrant(ctx context.Context, req *AuthTicketGrantRequest) (*TokenResponse, error) {
	client, err := s.ticketGrantClient(ctx, req.TenantID, req.ClientID)
	if err != nil {
		return nil, err
	}

	// The ticket is consumed here, whoever presents it next gets nothing.
	ticket, err := s.consumeAuthTicket(ctx, req.AuthTicket)
	if err != nil || ticket.UserID == uuid.Nil {
		return nil, errors.Unauthenticated("invalid auth ticket")
	}
	// SECURITY: the ticket was written for one tenant; a client of another
	// tenant must not get tokens for it.
	if ticket.TenantID != req.TenantID {
		return nil, errors.Unauthenticated("auth ticket tenant mismatch")
	}
	// A soft-deleted, suspended or locked user must not be handed a session
	// (the refresh grant's rule).
	if err := s.requireActiveTicketUser(ctx, ticket.UserID, req.TenantID); err != nil {
		return nil, err
	}

	// What the ticket asks for, reduced to the client's registered scopes with
	// privileged scopes stripped - the reduction an authorize request gets.
	// A ticket without scopes is for the client's own registered scopes.
	requested := ticket.Scopes
	if len(requested) == 0 {
		requested = client.Scopes
	}
	scope := GrantedConsentScopes(requested, client.Scopes)

	now := time.Now()
	userAttrs := s.fetchUserClaims(ctx, req.TenantID, ticket.UserID)
	oauthScopes := s.mergeOAuthScopes(ctx, req.TenantID, ticket.UserID, joinScopes(scope))
	accessToken, expiresIn, err := s.issueAccessTokenWithAMR(ctx, ticket.UserID, req.TenantID, resolveAudience("", client.ClientID), oauthScopes, nil, "", now, userAttrs, nil)
	if err != nil {
		return nil, err
	}

	resp := &TokenResponse{
		AccessToken: accessToken,
		TokenType:   "Bearer",
		ExpiresIn:   expiresIn,
		Scope:       joinScopes(scope),
	}

	// ID token when openid was granted (OIDC Core §3.1.3.6: at_hash and the
	// auth time of the ticket; no c_hash, there is no code).
	if contains(scope, "openid") {
		accessTokenHash := sha256.Sum256([]byte(accessToken))
		idToken, err := s.issueIDToken(ticket.UserID, req.TenantID, client.ClientID, "", &IDTokenOptions{
			AuthTime:    now.Unix(),
			AtHash:      base64.RawURLEncoding.EncodeToString(accessTokenHash[:16]),
			IsAnonymous: userAttrs["is_anonymous"] == "true",
		})
		if err != nil {
			return nil, err
		}
		resp.IDToken = idToken
	}

	// A refresh token when offline_access was granted and the client may use
	// the refresh_token grant; it roots a rotation family.
	if contains(scope, "offline_access") && client.SupportsGrantType("refresh_token") {
		refreshPlain, err := s.issueRefreshTokenRecord(ctx, req.TenantID, client.ID, ticket.UserID, uuid.Nil, scope, "")
		if err != nil {
			return nil, err
		}
		resp.RefreshToken = refreshPlain
	}

	return resp, nil
}

// ticketGrantClient is the client of an auth_ticket grant: looked up in the
// ticket's tenant, enabled, and public - the ticket replaces every credential
// the client could present, so the grant is for the clients that have none.
func (s *OAuthService) ticketGrantClient(ctx context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	client, err := s.clientRepo.GetClientByID(ctx, tenantID, clientID)
	if err != nil {
		return nil, errors.Unauthenticated("client authentication failed")
	}
	if !client.Enabled {
		return nil, errors.InvalidArgument("client is disabled")
	}
	if !client.IsPublic() {
		return nil, errors.Unauthenticated("client authentication failed")
	}
	return client, nil
}

// requireActiveTicketUser refuses a ticket whose user is no longer active.
// Without a database there is nothing to check against, as in the grants.
func (s *OAuthService) requireActiveTicketUser(ctx context.Context, userID, tenantID uuid.UUID) error {
	if s.pool == nil {
		return nil
	}
	var userStatus string
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`,
		userID, tenantID).Scan(&userStatus); err != nil || userStatus != "active" {
		return errors.Unauthenticated("user account is not active")
	}
	return nil
}
