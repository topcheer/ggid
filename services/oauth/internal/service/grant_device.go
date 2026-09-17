package service

// Device flow (RFC 8628) methods for OAuthService.
// Extracted from oauth_service.go for maintainability.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func (s *OAuthService) CreateDeviceAuthorization(req *DeviceAuthorizationRequest) (*DeviceAuthorizationResponse, error) {
	// SECURITY (R24 P1): Validate client_id exists and tenant is valid.
	if req.ClientID == "" {
		return nil, fmt.Errorf("client_id is required")
	}
	if req.TenantID == uuid.Nil {
		return nil, fmt.Errorf("tenant_id is required")
	}

	// (#413 R214) the comment below used to claim client validation but the
	// code only checked for a non-empty string: an attacker could initiate a
	// device flow with any registered PUBLIC client's client_id, get the
	// victim to blindly approve (the console has no client identity to
	// display), then poll with the same self-chosen client_id. Load the
	// client, require it to exist and be enabled, and clamp the requested
	// scopes to the client's registered set (approve/poll never
	// re-checked the scope grant).
	client, err := s.clientRepo.GetClientByID(context.Background(), req.TenantID, req.ClientID)
	if err != nil {
		return nil, fmt.Errorf("invalid_client")
	}
	if !client.Enabled {
		return nil, fmt.Errorf("client is disabled")
	}
	if len(req.Scope) > 0 {
		req.Scope = intersectScopes(req.Scope, client.Scopes)
	}

	deviceCode := generateDeviceCode(40)
	userCode := generateUserCode()

	info := &DeviceCodeInfo{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ClientID:   req.ClientID,
		TenantID:   req.TenantID,
		Scope:      req.Scope,
		Status:     "pending",
		CreatedAt:  time.Now(),
		ExpiresAt:  time.Now().Add(15 * time.Minute),
	}

	// SECURITY: Rate limit device code creation per client to prevent memory
	// exhaustion DoS. (#850 R57) the count check and the store write are now
	// ONE critical section: they used to bracket the GetClientByID DB
	// round-trip, so N concurrent CreateDeviceAuthorization calls all saw
	// active<10 and all wrote, blowing the per-client cap.
	deviceCodeMu.Lock()
	now := time.Now()
	cutoff := now.Add(-time.Hour)
	active := 0
	for _, stored := range deviceCodeStore {
		if stored.CreatedAt.After(cutoff) && stored.ClientID == req.ClientID {
			active++
		}
	}
	if active >= 10 {
		deviceCodeMu.Unlock()
		return nil, fmt.Errorf("too many pending device authorization requests, please try again later")
	}
	deviceCodeStore[deviceCode] = info
	userCodeIndex[userCode] = deviceCode
	deviceCodeMu.Unlock()

	verificationURI := req.Issuer + "/device"
	if req.Issuer == "" {
		verificationURI = "/device"
	}

	return &DeviceAuthorizationResponse{
		DeviceCode:      deviceCode,
		UserCode:        userCode,
		VerificationURI: verificationURI,
		ExpiresIn:       900, // 15 minutes
		Interval:        5,   // 5 seconds between polls
	}, nil
}

func (s *OAuthService) PollDeviceToken(ctx context.Context, deviceCode, clientID string) (*TokenResponse, error) {
	deviceCodeMu.RLock()
	info, ok := deviceCodeStore[deviceCode]
	status := ""
	var userID *uuid.UUID
	var tenantID uuid.UUID
	var clientIDStored string
	var expiresAt time.Time
	var userCode string
	var lastPoll *time.Time
	if ok {
		status = info.Status
		userID = info.UserID
		tenantID = info.TenantID
		clientIDStored = info.ClientID
		expiresAt = info.ExpiresAt
		userCode = info.UserCode
		lastPoll = info.LastPoll
	}
	deviceCodeMu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("invalid_device_code")
	}

	if clientID != "" && clientIDStored != "" && clientID != clientIDStored {
		return nil, fmt.Errorf("invalid_client")
	}

	if time.Now().After(expiresAt) {
		deviceCodeMu.Lock()
		delete(deviceCodeStore, deviceCode)
		delete(userCodeIndex, userCode)
		deviceCodeMu.Unlock()
		return nil, fmt.Errorf("expired_token")
	}

	if status == "pending" {
		deviceCodeMu.Lock()
		if lastPoll != nil && time.Since(*lastPoll) < 5*time.Second {
			deviceCodeMu.Unlock()
			return nil, fmt.Errorf("slow_down")
		}
		now := time.Now()
		info.LastPoll = &now
		deviceCodeMu.Unlock()
		return nil, fmt.Errorf("authorization_pending")
	}

	if status == "denied" {
		return nil, fmt.Errorf("access_denied")
	}

	if status == "approved" && userID != nil {
		// SECURITY (#202 R79): claim-before-issue. The old flow copied fields
		// under the lock, UNLOCKED, issued the token, then deleted - two
		// concurrent polls with the same approved device_code both passed
		// the re-check and both issued tokens (RFC 8628 single-use
		// violation). The claim is now an atomic status transition to
		// "consumed" under the lock; only the winner issues.
		deviceCodeMu.Lock()
		info2, ok2 := deviceCodeStore[deviceCode]
		if !ok2 || info2.Status != "approved" {
			deviceCodeMu.Unlock()
			return nil, fmt.Errorf("authorization_pending")
		}
		approvedUserID := info2.UserID
		approvedScope := info2.Scope
		approvedUserCode := info2.UserCode
		info2.Status = "consumed"
		deviceCodeMu.Unlock()

		// (#490 R278) SECURITY: use-time user-status re-check (the
		// grant_refresh.go:141 pattern): if the approving user was
		// deleted/suspended between approval and this poll, a token for
		// a dead account was still issued. The claim above already
		// consumed the code, so this fails the poll honestly.
		if s.pool != nil {
			var userStatus string
			serr := s.pool.QueryRow(ctx,
				`SELECT status FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`,
				*approvedUserID, tenantID).Scan(&userStatus)
			if serr != nil || userStatus != "active" {
				return nil, fmt.Errorf("access_denied: user no longer active")
			}
		}

		accessToken, expiresIn, err := s.issueDeviceAccessToken(tenantID, *approvedUserID, clientIDStored, approvedScope)
		if err != nil {
			// Issuance failed after the claim: the code is spent. This
			// matches the auth-code path's ConsumeCode semantics (atomic
			// consume, no replay) - safer than restoring the approved
			// state, which would reopen the double-issue window.
			deviceCodeMu.Lock()
			delete(deviceCodeStore, deviceCode)
			delete(userCodeIndex, approvedUserCode)
			deviceCodeMu.Unlock()
			return nil, err
		}

		// Cleanup after successful token issuance (the claim already
		// guarantees single use).
		deviceCodeMu.Lock()
		delete(deviceCodeStore, deviceCode)
		delete(userCodeIndex, approvedUserCode)
		deviceCodeMu.Unlock()

		scopeStr := ""
		if len(approvedScope) > 0 {
			scopeStr = strings.Join(approvedScope, " ")
		}

		return &TokenResponse{
			AccessToken: accessToken,
			TokenType:   "Bearer",
			ExpiresIn:   expiresIn,
			Scope:       scopeStr,
		}, nil
	}

	return nil, fmt.Errorf("authorization_pending")
}

func (s *OAuthService) ApproveDeviceCode(userCode string, userID uuid.UUID, tenantID uuid.UUID) error {
	if userID == uuid.Nil {
		return fmt.Errorf("user_id is required")
	}
	deviceCodeMu.Lock()
	defer deviceCodeMu.Unlock()

	deviceCode, ok := userCodeIndex[userCode]
	if !ok {
		return fmt.Errorf("invalid user_code")
	}

	info, ok := deviceCodeStore[deviceCode]
	if !ok {
		return fmt.Errorf("device code not found")
	}

	// SECURITY (#202 R79 hardening, sa-39): only a PENDING request may be
	// approved. Replaying an Approve for an already-claimed (consumed)
	// entry used to flip the status back to approved, theoretically
	// reopening issuance for a third concurrent poll.
	if info.Status != "pending" {
		return fmt.Errorf("user_code already resolved")
	}

	if time.Now().After(info.ExpiresAt) {
		delete(deviceCodeStore, deviceCode)
		delete(userCodeIndex, userCode)
		return fmt.Errorf("expired user_code")
	}

	if info.TenantID != uuid.Nil && tenantID != uuid.Nil && info.TenantID != tenantID {
		return fmt.Errorf("tenant mismatch")
	}

	info.Status = "approved"
	info.UserID = &userID
	return nil
}

func (s *OAuthService) DenyDeviceCode(userCode string) error {
	deviceCodeMu.Lock()
	defer deviceCodeMu.Unlock()

	deviceCode, ok := userCodeIndex[userCode]
	if !ok {
		return fmt.Errorf("invalid user_code")
	}

	info, ok := deviceCodeStore[deviceCode]
	if !ok {
		return fmt.Errorf("device code not found")
	}

	// SECURITY (#202 R79 hardening, sa-39): only a PENDING request may be
	// approved. Replaying an Approve for an already-claimed (consumed)
	// entry used to flip the status back to approved, theoretically
	// reopening issuance for a third concurrent poll.
	if info.Status != "pending" {
		return fmt.Errorf("user_code already resolved")
	}

	if time.Now().After(info.ExpiresAt) {
		delete(deviceCodeStore, deviceCode)
		delete(userCodeIndex, userCode)
		return fmt.Errorf("expired user_code")
	}

	info.Status = "denied"
	return nil
}

func (s *OAuthService) issueDeviceAccessToken(tenantID, userID uuid.UUID, clientID string, scope []string) (string, int, error) {
	now := time.Now()
	expiresAt := now.Add(1 * time.Hour)

	claims := jwt.MapClaims{
		"iss":       s.issuer,
		"sub":       userID.String(),
		"aud":       "ggid",
		"tenant_id": tenantID.String(),
		"iat":       now.Unix(),
		"exp":       expiresAt.Unix(),
		"jti":       uuid.New().String(),
	}
	// (#413 R214) every sibling grant embeds scope+client_id; the device
	// token previously carried neither, so RPs and introspection could
	// not attribute the token to a client or enforce scopes.
	claims["client_id"] = clientID
	if len(scope) > 0 {
		claims["scope"] = strings.Join(scope, " ")
	}

	token := jwt.NewWithClaims(s.signingMethod(), claims)
	token.Header["kid"] = s.keyProvider.Metadata().KeyID

	signed, err := token.SignedString(s.keyProvider.Signer())
	if err != nil {
		return "", 0, fmt.Errorf("sign device token: %w", err)
	}

	return signed, int(time.Until(expiresAt).Seconds()), nil
}

func generateDeviceCode(length int) string {
	const charset = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, length)
	for i := range b {
		b[i] = charset[cryptoRandInt(len(charset))]
	}
	return string(b)
}

func generateUserCode() string {
	const charset = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	part1 := make([]byte, 4)
	part2 := make([]byte, 4)
	for i := range part1 {
		part1[i] = charset[cryptoRandInt(len(charset))]
	}
	for i := range part2 {
		part2[i] = charset[cryptoRandInt(len(charset))]
	}
	return string(part1) + "-" + string(part2)
}

// Ensure domain import is used
var _ = domain.OAuthClient{}
