package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	ggmw "github.com/ggid/ggid/pkg/middleware"
)

// HTTPIdentityClient implements IdentityClient via REST calls to the Identity Service.
type HTTPIdentityClient struct {
	baseURL string
	client  *http.Client
}

// NewHTTPIdentityClient creates a new HTTP-based identity client.
func NewHTTPIdentityClient(baseURL string) *HTTPIdentityClient {
	return &HTTPIdentityClient{
		baseURL: baseURL,
		client: &http.Client{
			Timeout: 10 * time.Second,
			// (#349 R163) identity mounts RelayAuthPathOnly on every
			// non-whitelist route and rejects unsigned callers (403),
			// which this client used to swallow as (nil, nil) - silently
			// degrading social/JIT/external lookups on hardened deploys.
			// Sign every outbound call as the permitted auth-service
			// identity (relayAllowedServices, internal_auth.go) with the
			// shared internal secret; dev-mode falls back consistently on
			// both sides.
			Transport: internalSignedTransport{},
		},
	}
}

// internalSignedTransport signs each outbound request with the internal
// HMAC before it leaves the process.
type internalSignedTransport struct{}

func (internalSignedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// RoundTrip must not mutate the caller's request - sign a clone.
	r := req.Clone(req.Context())
	ggmw.SignInternalRequest(r, "auth-service", ggmw.LoadInternalSecret())
	return http.DefaultTransport.RoundTrip(r)
}

func (c *HTTPIdentityClient) GetUser(ctx context.Context, tenantID uuid.UUID, identifier string) (*UserInfo, error) {
	// (#133) previously sent ?username= which identity silently ignored,
	// so the FIRST call decoded a list envelope into a single-object
	// struct (zero values, always missing) and every lookup fell to an
	// unfiltered first-50 linear fallback - silently not-found for
	// tenants with >50 users (ForgotPassword / magic-link broke).
	// identity now supports exact-match username/email params backed by
	// unique-index point queries; the identifier is URL-encoded since it
	// is user-supplied (the old code interpolated it raw).
	if _, err := uuid.Parse(identifier); err == nil {
		return c.GetUserByID(ctx, tenantID, uuid.MustParse(identifier))
	}
	// try email exact-match, then username exact-match
	for _, param := range []string{"email", "username"} {
		u, err := c.getUserByExactParam(ctx, tenantID, param, identifier)
		if err != nil || u != nil {
			return u, err
		}
	}
	return nil, nil
}

func (c *HTTPIdentityClient) getUserByExactParam(ctx context.Context, tenantID uuid.UUID, param, value string) (*UserInfo, error) {
	url := fmt.Sprintf("%s/api/v1/users?%s=%s", c.baseURL, param, url.QueryEscape(value))
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	// (#355 R167) 5xx used to collapse into (nil, nil) = "user does not
	// exist": during any LB 503 window ForgotPassword/magic-link/verify-
	// email silently no-oped with a MISLEADING "user not found" log. Only
	// 4xx (404/410) is a true not-found; >=500 propagates so callers can
	// log the outage (their responses stay generic either way - no
	// existence leak). Mirrors the GetUserByID :126 non-200 propagation.
	if resp.StatusCode >= 500 {
		slog.Error("identity outage: exact-param lookup 5xx", "status", resp.StatusCode, "param", param)
		return nil, fmt.Errorf("identity service returned %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		// (#356 R168) the R167 >=500 fix left every <500 non-200 folded
		// into not-found. 403 is REACHABLE in-deployment: /api/v1/users is
		// behind RelayAuthPathOnly (not whitelisted), which rejects HMAC
		// rotation-mismatch/skew with 403 - that must not read as "user
		// does not exist". Only 404/410 is a true not-found now; anything
		// else propagates (callers keep the generic 200 response).
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return nil, nil // true not-found
		}
		slog.Error("identity rejected exact-param lookup", "status", resp.StatusCode, "param", param)
		return nil, fmt.Errorf("identity service returned %d", resp.StatusCode)
	}
	var list struct {
		Users []struct {
			ID            string `json:"id"`
			Username      string `json:"username"`
			Email         string `json:"email"`
			Status        string `json:"status"`
			DisplayName   string `json:"display_name"`
			EmailVerified bool   `json:"email_verified"`
		} `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		slog.Error("identity degraded: exact-param decode failed", "param", param, "err", err)
		return nil, fmt.Errorf("identity response decode failed: %w", err)
	}
	for _, u := range list.Users {
		uid, err := uuid.Parse(u.ID)
		if err != nil {
			continue
		}
		return &UserInfo{
			ID: uid, TenantID: tenantID, Username: u.Username,
			Email: u.Email, Status: u.Status, DisplayName: u.DisplayName,
			EmailVerified: u.EmailVerified,
		}, nil
	}
	return nil, nil
}

func (c *HTTPIdentityClient) GetUserByID(ctx context.Context, tenantID, userID uuid.UUID) (*UserInfo, error) {
	url := fmt.Sprintf("%s/api/v1/users/%s", c.baseURL, userID)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("identity service returned %d", resp.StatusCode)
	}
	var u struct {
		ID            string `json:"id"`
		Username      string `json:"username"`
		Email         string `json:"email"`
		Status        string `json:"status"`
		DisplayName   string `json:"display_name"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return nil, fmt.Errorf("failed to decode user: %w", err)
	}
	uid, _ := uuid.Parse(u.ID)
	return &UserInfo{
		ID: uid, TenantID: tenantID, Username: u.Username,
		Email: u.Email, Status: u.Status, DisplayName: u.DisplayName,
		EmailVerified: u.EmailVerified,
	}, nil
}

// GetUserRoles fetches the user's assigned role keys from the Identity Service.
// Calls GET /api/v1/users/{id}/roles and extracts role keys.
// Falls back to ["user"] on any error to ensure users always get basic access.
// (#353 R166) the fallback is a DELIBERATE availability choice (social/JIT
// login survives a partial identity outage) but it was completely silent -
// every outage minted baseline ["user"] JWTs with zero log/metric/sentinel,
// so admins lost elevation invisibly and callers could not distinguish
// degradation from a genuine user. Each degraded branch now logs an error;
// if fail-closed is ever preferred, switch these returns to wrapped errors
// and let callers decide.
func (c *HTTPIdentityClient) GetUserRoles(ctx context.Context, tenantID, userID uuid.UUID) ([]string, error) {
	url := fmt.Sprintf("%s/api/v1/users/%s/roles", c.baseURL, userID)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	resp, err := c.client.Do(req)
	if err != nil {
		slog.Error("identity outage: degraded roles fallback", "user_id", userID, "err", err)
		return []string{"user"}, nil // degraded mode — give basic access
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Error("identity degraded: roles lookup non-200", "user_id", userID, "status", resp.StatusCode)
		return []string{"user"}, nil
	}
	var result struct {
		Roles []RolePair `json:"roles"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		slog.Error("identity degraded: roles decode failed", "user_id", userID, "err", err)
		return []string{"user"}, nil
	}
	if len(result.Roles) == 0 {
		return []string{"user"}, nil // legit empty, not degradation
	}
	return rolePairsToScopes(tenantID, userID, result.Roles), nil
}

// RolePair is the wire shape of one assigned role as returned by the
// identity /roles and /login-context arms.
type RolePair struct {
	RoleID   string `json:"role_id"`
	RoleName string `json:"role_name"`
}

// rolePairsToScopes (#452 R244) is the SINGLE scope-generation path from
// identity role pairs: charset whitelist (#440 R229) + platform-reserved
// filter (#410 family) + all-filtered fallback. Extracted from GetUserRoles
// so the combined login-context read cannot drift from it - a second copy
// of this filter would be a privilege-escalation regression waiting to
// happen.
func rolePairsToScopes(tenantID, userID uuid.UUID, pairs []RolePair) []string {
	scopes := make([]string, 0, len(pairs)+1)

	// Platform-reserved scope strings that must NEVER be derived from
	// tenant-controlled role names. A tenant admin can create a role named
	// "platform:admin" - if that string leaks into the JWT scope claim, it
	// grants platform-level access. Only the platform tenant (ID checked
	// by the caller via X-Tenant-ID) may legitimately hold these roles.
	platformReservedScopes := map[string]bool{
		"platform:admin":         true,
		"platform administrator": true,
		"tenant:admin":           true,
		"tenant administrator":   true,
	}

	// The platform tenant ID - the only tenant whose roles may legitimately
	// produce platform:admin / tenant:admin scopes.
	platformTenantID := os.Getenv("GGID_PLATFORM_TENANT_ID")
	if platformTenantID == "" {
		platformTenantID = os.Getenv("GGID_TENANT_ID")
	}
	isPlatformTenant := platformTenantID != "" && tenantID.String() == platformTenantID

	for _, r := range pairs {
		key := r.RoleName
		if key == "" {
			key = r.RoleID
		}
		if key == "" {
			continue
		}
		if !validScopeToken(key) {
			slog.Warn("scope generation: dropping role with invalid scope charset",
				"scope", key, "tenant_id", tenantID.String(), "role_id", r.RoleID)
			continue
		}
		// Drop reserved platform scopes from non-platform tenants.
		if !isPlatformTenant && platformReservedScopes[strings.ToLower(key)] {
			slog.Warn("scope generation: dropping platform-reserved scope from non-platform tenant role",
				"scope", key, "tenant_id", tenantID.String(), "role_id", r.RoleID)
			continue
		}
		scopes = append(scopes, key)
	}
	if len(scopes) == 0 {
		slog.Warn("identity degraded: all roles filtered as platform-reserved, falling back", "user_id", userID)
		return []string{"user"}
	}
	return scopes
}

// GetUserPermissions fetches the fine-grained permissions for all roles
// assigned to a user. Queries the role_permissions table via identity service
// batch endpoint: GET /api/v1/users/{id}/permissions
func (c *HTTPIdentityClient) GetUserPermissions(ctx context.Context, tenantID, userID uuid.UUID) ([]string, error) {
	url := fmt.Sprintf("%s/api/v1/users/%s/permissions", c.baseURL, userID)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	resp, err := c.client.Do(req)
	if err != nil {
		slog.Error("identity outage: degraded permissions fallback", "user_id", userID, "err", err)
		return nil, nil // degraded mode
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Error("identity degraded: permissions lookup non-200", "user_id", userID, "status", resp.StatusCode)
		return nil, nil
	}
	var result struct {
		Permissions []struct {
			Key string `json:"key"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		slog.Error("identity degraded: permissions decode failed", "user_id", userID, "err", err)
		return nil, nil
	}
	perms := make([]string, 0, len(result.Permissions))
	for _, p := range result.Permissions {
		if p.Key != "" {
			perms = append(perms, p.Key)
		}
	}
	return perms, nil
}

func (c *HTTPIdentityClient) FindExternalIdentity(ctx context.Context, tenantID uuid.UUID, provider, externalID string) (*ExternalIdentityLink, error) {
	// Not implemented in identity service REST API yet
	return nil, nil
}

func (c *HTTPIdentityClient) LinkExternalIdentity(ctx context.Context, tenantID, userID uuid.UUID, provider, externalID string, metadata map[string]any) error {
	// Not implemented yet
	return nil
}

// ErrIdentityConflict is returned when the identity service answers 409 to a
// user creation: the username or the address already belongs to an account of
// the tenant. Its text keeps the status, which the registration path reads.
var ErrIdentityConflict = errors.New("identity service returned 409")

func (c *HTTPIdentityClient) CreateUserFromSocial(ctx context.Context, tenantID uuid.UUID, username, email, displayName, provider, externalID string, metadata map[string]any) (*UserInfo, error) {
	// Generate a random password — LDAP users authenticate via LDAP, not local password
	// Generate a password that satisfies all common password policy requirements
	// (uppercase, lowercase, digit, special char) since identity service enforces
	// DB-driven policy. This password is a placeholder — real credential is set
	// separately by the auth service's Register method.
	// SECURITY (R25): externalID is provider-supplied with no length guarantee —
	// slicing [:8] panics on short values (whole-process DoS).
	externalIDPart := externalID
	if len(externalID) > 8 {
		externalIDPart = externalID[:8]
	}
	randomPass := fmt.Sprintf("Xq-Lp-%s-%d!Z", externalIDPart, time.Now().UnixNano())
	body, _ := json.Marshal(map[string]string{
		"username":     username,
		"email":        email,
		"password":     randomPass,
		"display_name": displayName,
	})
	url := fmt.Sprintf("%s/api/v1/users", c.baseURL)
	req, _ := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", tenantID.String())
	// (#448 R236) identity gates POST /api/v1/users behind
	// sbHasAdminScope(X-Scopes) - the hardening closed the open-registration
	// hole but also rejected THIS caller: the auth service is the owner of
	// the registration policy (domain allowlist, captcha, password policy,
	// LDAP/social JIT) and provisions on the caller's behalf after its own
	// checks, so it asserts tenant-admin authority over the target tenant.
	// The header is covered by the R163 HMAC payload (internalSignedTransport
	// signs after it is set), so only a holder of the internal secret can
	// mint it - the same trust model the gateway uses for admin relays.
	req.Header.Set("X-Scopes", "tenant:admin")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return nil, ErrIdentityConflict
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("identity service returned %d", resp.StatusCode)
	}
	var u struct {
		ID          string `json:"id"`
		Username    string `json:"username"`
		Email       string `json:"email"`
		Status      string `json:"status"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return nil, fmt.Errorf("failed to decode created user: %w", err)
	}
	uid, err := uuid.Parse(u.ID)
	if err != nil {
		return nil, fmt.Errorf("invalid user ID in response: %w", err)
	}
	return &UserInfo{
		ID: uid, TenantID: tenantID, Username: u.Username,
		Email: u.Email, Status: u.Status, DisplayName: u.DisplayName,
	}, nil
}

// ResolveTenantBySlug calls the identity service's public tenant resolve endpoint.
func (c *HTTPIdentityClient) ResolveTenantBySlug(ctx context.Context, slug string) (uuid.UUID, error) {
	url := fmt.Sprintf("%s/api/v1/tenants/resolve?slug=%s", c.baseURL, slug)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := c.client.Do(req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return uuid.Nil, fmt.Errorf("tenant not found for slug %q (status %d)", slug, resp.StatusCode)
	}
	var t struct {
		TenantID string `json:"tenant_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return uuid.Nil, fmt.Errorf("failed to decode tenant resolve response: %w", err)
	}
	return uuid.Parse(t.TenantID)
} // validScopeToken reports whether s is a safe single scope token
// MarkEmailVerified records the user's email as verified through the
// identity service's admin endpoint for it.
func (c *HTTPIdentityClient) MarkEmailVerified(ctx context.Context, tenantID, userID uuid.UUID, email string) error {
	body, _ := json.Marshal(map[string]string{"email": email})
	u := fmt.Sprintf("%s/api/v1/users/%s/verify-email", c.baseURL, userID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", tenantID.String())
	// Recording a verified email is an admin operation at the identity
	// service. This caller has already validated its own token, so it
	// asserts that authority; the header is covered by the R163 HMAC
	// payload, as in CreateUserFromSocial.
	req.Header.Set("X-Scopes", "tenant:admin")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("user not found")
	}
	return fmt.Errorf("identity service returned %d", resp.StatusCode)
}

// (#440 R229): lowercase alphanumerics plus : _ - only. Commas and
// whitespace would let a crafted role name split into multiple backend
// scope tokens after the gateway's comma-join.
func validScopeToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == ':' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// LoginContext is the combined user+roles+permissions response of the
// identity login-context arm (#452 R244): one RTT for the login hot path.
type LoginContext struct {
	ID            string     `json:"id"`
	Username      string     `json:"username"`
	Email         string     `json:"email"`
	Status        string     `json:"status"`
	DisplayName   string     `json:"display_name"`
	EmailVerified bool       `json:"email_verified"`
	Roles         []RolePair `json:"roles"`
	Permissions   []struct {
		Key string `json:"key"`
	} `json:"permissions"`
}

// GetUserLoginContext calls GET /api/v1/users/{id}/login-context and returns
// the login path's user+roles+permissions in one call (#452 R244). Errors
// are surfaced (NOT degraded here) - the caller (getUserScopesAndPermissions)
// owns the single atomic degradation decision, collapsing the three #353
// fallback points into one.
func (c *HTTPIdentityClient) GetUserLoginContext(ctx context.Context, tenantID, userID uuid.UUID) (*LoginContext, error) {
	url := fmt.Sprintf("%s/api/v1/users/%s/login-context", c.baseURL, userID)
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("identity service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("identity service returned %d", resp.StatusCode)
	}
	var lc LoginContext
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&lc); err != nil {
		return nil, fmt.Errorf("failed to decode login context: %w", err)
	}
	return &lc, nil
}
