package service

// Device flow (RFC 8628) methods for OAuthService.
// Extracted from oauth_service.go for maintainability.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Device authorization limits, per rolling hour. The store is in-process
// memory and every request costs a client lookup, so creation has to be
// bounded. Until r263 the only bound was 10 requests per client per hour,
// which bounded CONCURRENT USER LOGINS rather than abuse: every device of an
// integration shares one client_id, so the eleventh user of the hour was
// refused for the whole client (and the refusal answered 500). The budget is
// now per source address; the per-client and per-tenant figures are memory
// ceilings that no healthy population reaches.
const (
	// DeviceAuthPerIPHour bounds one source address. Exported for the handler
	// tests.
	//
	// Private and loopback addresses get no budget of their own: they are
	// in-cluster callers, or the sign that the gateway could not resolve a
	// client address (without a trusted-proxy list every public client
	// collapses onto the ingress pod IP), and counting them would put the
	// whole internet back on one small budget. The per-client and per-tenant
	// ceilings still apply to them.
	DeviceAuthPerIPHour     = 60
	deviceAuthPerClientHour = 1000
	deviceAuthPerTenantHour = 2000
)

// Errors of CreateDeviceAuthorization that the handlers map to a status code.
var (
	// ErrDeviceClientInvalid: client_id is unknown in the tenant.
	ErrDeviceClientInvalid = errors.New("invalid_client")
	// ErrDeviceClientDisabled: the client exists but is disabled.
	ErrDeviceClientDisabled = errors.New("client is disabled")
	// ErrDeviceRateLimited: the source address, the client or the tenant has
	// spent its budget of the last hour.
	ErrDeviceRateLimited = errors.New("too many device authorization requests")
)

// deviceAuthCountsIP reports whether a source address gets a budget of its
// own (see DeviceAuthPerIPHour).
func deviceAuthCountsIP(ip string) bool {
	parsed := net.ParseIP(ip)
	return parsed != nil && parsed.IsGlobalUnicast() && !parsed.IsPrivate()
}

// deviceAuthUsage counts the authorizations of the last hour per source
// address, per client and per tenant. The caller holds deviceCodeMu.
func deviceAuthUsage(req *DeviceAuthorizationRequest, now time.Time) (perIP, perClient, perTenant int) {
	cutoff := now.Add(-time.Hour)
	countIP := deviceAuthCountsIP(req.ClientIP)
	for _, stored := range deviceCodeStore {
		if !stored.CreatedAt.After(cutoff) {
			continue
		}
		if countIP && stored.ClientIP == req.ClientIP {
			perIP++
		}
		if stored.TenantID == req.TenantID {
			perTenant++
			if stored.ClientID == req.ClientID {
				perClient++
			}
		}
	}
	return perIP, perClient, perTenant
}

// sweepExpiredDeviceCodes drops the entries past their expiry. Most device
// codes are never polled to the end (the device is switched off, the user
// walks away) and nothing else removed them, so the store only ever grew.
// The caller holds deviceCodeMu.
func sweepExpiredDeviceCodes(now time.Time) {
	for code, info := range deviceCodeStore {
		if now.After(info.ExpiresAt) {
			delete(deviceCodeStore, code)
			delete(userCodeIndex, info.UserCode)
		}
	}
}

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
		return nil, ErrDeviceClientInvalid
	}
	if !client.Enabled {
		return nil, ErrDeviceClientDisabled
	}
	if len(req.Scope) > 0 {
		req.Scope = intersectScopes(req.Scope, client.Scopes)
	}

	deviceCode := generateDeviceCode(40)
	userCode := generateUserCode()
	now := time.Now()

	info := &DeviceCodeInfo{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ClientID:   req.ClientID,
		TenantID:   req.TenantID,
		ClientIP:   req.ClientIP,
		Scope:      req.Scope,
		Status:     "pending",
		CreatedAt:  now,
		ExpiresAt:  now.Add(15 * time.Minute),
	}

	// SECURITY: rate limit device code creation to prevent memory exhaustion
	// DoS. (#850 R57) the count check and the store write are ONE critical
	// section: they used to bracket the GetClientByID DB round-trip, so N
	// concurrent CreateDeviceAuthorization calls all saw active<10 and all
	// wrote, blowing the cap.
	deviceCodeMu.Lock()
	sweepExpiredDeviceCodes(now)
	perIP, perClient, perTenant := deviceAuthUsage(req, now)
	if perIP >= DeviceAuthPerIPHour || perClient >= deviceAuthPerClientHour || perTenant >= deviceAuthPerTenantHour {
		deviceCodeMu.Unlock()
		return nil, ErrDeviceRateLimited
	}
	deviceCodeStore[deviceCode] = info
	userCodeIndex[userCode] = deviceCode
	deviceCodeMu.Unlock()

	// The hosted page learns the tenant from the URL alone: a bare /device
	// renders an empty one and the sign-in it posts fails. So the tenant
	// rides on the verification URI, and the complete form adds the code.
	verificationURI := strings.TrimRight(req.Issuer, "/") + "/device"
	separator := "?"
	if req.TenantID != uuid.Nil {
		verificationURI += "?tenant_id=" + req.TenantID.String()
		separator = "&"
	}

	return &DeviceAuthorizationResponse{
		DeviceCode:              deviceCode,
		UserCode:                userCode,
		VerificationURI:         verificationURI,
		VerificationURIComplete: verificationURI + separator + "user_code=" + userCode,
		ExpiresIn:               900, // 15 minutes
		Interval:                5,   // 5 seconds between polls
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

	// The audience is the client, as in every other grant. The gateway
	// accepts a token outside its configured audience only as a
	// client-audience access token, and a token that names a client in its
	// claims must list that client among its audiences. With the literal
	// "ggid" here the device flow handed out a token that every
	// authenticated route then answered 401 (seen on the production
	// deployment 2026-12-10: its configured audience is the console client).
	claims := jwt.MapClaims{
		"iss":       s.issuer,
		"sub":       userID.String(),
		"aud":       clientID,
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
