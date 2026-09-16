package service

// Dynamic Client Registration (RFC 7591) methods.
// Extracted from oauth_service.go.

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

func (s *OAuthService) DynamicClientRegister(ctx context.Context, req *DynamicRegistrationRequest) (*DynamicRegistrationResponse, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, errors.New(errors.ErrFailedPrecondition, "missing tenant context")
	}

	// Default grant/response types if not specified.
	if len(req.GrantTypes) == 0 {
		req.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if len(req.ResponseTypes) == 0 {
		req.ResponseTypes = []string{"code"}
	}
	if req.TokenEndpointAuthMethod == "" {
		req.TokenEndpointAuthMethod = "client_secret_basic"
	}
	if req.Scope == "" {
		req.Scope = "openid profile email"
	}

	// Redirect URIs are required for redirect-based grants (authorization_code, implicit).
	hasRedirectGrant := false
	for _, gt := range req.GrantTypes {
		if gt == "authorization_code" || gt == "implicit" {
			hasRedirectGrant = true
			break
		}
	}
	if hasRedirectGrant && len(req.RedirectURIs) == 0 {
		return nil, errors.New(errors.ErrInvalidArgument, "redirect_uris is required for authorization_code/implicit grants")
	}
	// (#325 R139) oauth_clients.name is VARCHAR(100): an overlong
	// client_name previously reached the INSERT and surfaced as pgx 22001
	// -> 500 server_error on this unauthenticated self-service endpoint
	// (RFC 7591 requires invalid_client_metadata/400). The ADMIN twin has
	// guarded exactly this since #159 R64 - whose comment wrongly claimed
	// this path already enforced it.
	if len(req.ClientName) > 100 {
		return nil, errors.New(errors.ErrInvalidArgument, "client_name too long (max 100)")
	}
	// (R150, sa-315/317 P2) the 7 RFC 7591 metadata fields (client_uri,
	// logo_uri, policy_uri, tos_uri, jwks_uri, software_id, software_version)
	// had no length caps: schemes ARE validated (validateDCRURI) but an
	// open-registration deployment (AllowOpenRegistration=true) let an
	// unauthenticated caller park up to ~1MB of metadata per client with no
	// per-tenant client quota = storage amplification. Caps sit far above
	// any legitimate use.
	for field, spec := range map[string]struct {
		v   string
		max int
	}{
		"client_uri":       {req.ClientURI, 2048},
		"logo_uri":         {req.LogoURI, 2048},
		"policy_uri":       {req.PolicyURI, 2048},
		"tos_uri":          {req.TosURI, 2048},
		"jwks_uri":         {req.JwksURI, 2048},
		"software_id":      {req.SoftwareID, 100},
		"software_version": {req.SoftwareVersion, 100},
	} {
		if len(spec.v) > spec.max {
			return nil, errors.New(errors.ErrInvalidArgument, field+" too long (max "+strconv.Itoa(spec.max)+")")
		}
	}

	// SECURITY: Validate redirect URI schemes — only http/https allowed.
	// Prevents javascript:/data:/file: schemes that enable XSS/open redirect.
	// (#798 R37) also cap each element at 2048 bytes: the R150 fix capped the
	// seven scalar metadata fields but missed the one ARRAY field - a client
	// could park ~200KB per URI (×5) of arbitrary bytes in the DB.
	for _, uri := range req.RedirectURIs {
		if len(uri) > dcrMaxRedirectURILen {
			return nil, errors.New(errors.ErrInvalidArgument, "redirect_uri too long (max 2048 chars)")
		}
		parsed, err := url.Parse(uri)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return nil, errors.New(errors.ErrInvalidArgument, "redirect_uri must use http or https scheme: "+uri)
		}
	}

	clientID := generateClientID()
	// SECURITY: filter requested scopes — DCR is a self-service endpoint.
	// Only allow standard OIDC scopes, never admin/system scopes.
	// Use case-insensitive check to prevent bypass via "Platform:admin" etc.
	requestedScopes := strings.Fields(req.Scope)
	safeScopes := []string{}
	for _, sc := range requestedScopes {
		lowerScope := strings.ToLower(sc)
		switch lowerScope {
		case "openid", "profile", "email", "offline_access", "address", "phone":
			safeScopes = append(safeScopes, sc)
		default:
			// (#72 R34) Allowlist semantics, not a prefix blocklist: DCR
			// is an unauthenticated self-service endpoint and granted
			// scopes flow verbatim into client_credentials JWT
			// "permissions" claims, which the gateway permission-key
			// fallback trusts on non-admin routes. The old blocklist
			// (admin*/platform*/system*/tenant*) let RBAC permission
			// keys like users:write / webhooks:manage / policies:write
			// pass straight through. Every RBAC permission key is
			// colon-namespaced (resource:action), so third-party DCR
			// clients get generic colon-free OAuth scopes (read, write,
			// ...) plus the explicitly public "api:read" - never RBAC
			// permission keys.
			if !strings.Contains(lowerScope, ":") || lowerScope == "api:read" {
				safeScopes = append(safeScopes, sc)
			}
		}
	}
	scopes := safeScopes

	// SECURITY: Restrict DCR grant types to safe subset — prevent password grant abuse.
	safeGrants := map[string]bool{
		"authorization_code": true, "refresh_token": true, "client_credentials": true,
	}
	var filteredGrants []string
	for _, g := range req.GrantTypes {
		if safeGrants[g] {
			filteredGrants = append(filteredGrants, g)
		}
	}
	if len(filteredGrants) == 0 {
		filteredGrants = []string{"authorization_code", "refresh_token"}
	}

	// (#798 R37) response_types enum whitelist + grant_types derivation,
	// mirroring the admin-path R32 twin: arbitrary strings (e.g. "foo") were
	// persisted verbatim. Filtering (not rejecting) mirrors the grant_types
	// semantics three lines above: an undeprivable response type is dropped,
	// keeping legacy registrations (e.g. client_credentials clients that
	// sent "token") working.
	codeAllowed := false
	for _, g := range filteredGrants {
		if g == "authorization_code" {
			codeAllowed = true
		}
	}
	var filteredRT []string
	for _, rt := range req.ResponseTypes {
		switch rt {
		case "code":
			if codeAllowed {
				filteredRT = append(filteredRT, rt)
			}
		case "token":
			// requires implicit grant, which DCR never offers
		case "id_token":
			filteredRT = append(filteredRT, rt)
		default:
			// unknown enum value: drop (never persist verbatim)
		}
	}
	if len(filteredRT) == 0 && codeAllowed {
		filteredRT = []string{"code"}
	}

	client := &domain.OAuthClient{
		ID:                      uuid.New(),
		TenantID:                tc.TenantID,
		ClientID:                clientID,
		Name:                    defaultIfEmpty(req.ClientName, "Dynamic Client"),
		Type:                    domain.ClientTypeConfidential,
		GrantTypes:              filteredGrants,
		ResponseTypes:           filteredRT,
		RedirectURIs:            req.RedirectURIs,
		Scopes:                  scopes,
		TokenEndpointAuthMethod: req.TokenEndpointAuthMethod,
		Metadata: map[string]any{
			"client_uri":       req.ClientURI,
			"logo_uri":         req.LogoURI,
			"policy_uri":       req.PolicyURI,
			"tos_uri":          req.TosURI,
			"jwks_uri":         req.JwksURI,
			"software_id":      req.SoftwareID,
			"software_version": req.SoftwareVersion,
		},
		Enabled: true,
	}

	var plaintextSecret string
	if client.IsConfidential() {
		plaintextSecret = generateClientSecret()
		hash, err := pkgcrypto.HashPassword(plaintextSecret)
		if err != nil {
			return nil, errors.Internal("hash client secret", err)
		}
		client.ClientSecretHash = hash
	}

	// SECURITY: validate redirect_uri schemes — only http/https allowed.
	for _, uri := range req.RedirectURIs {
		parsed, err := url.Parse(uri)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return nil, errors.New(errors.ErrInvalidArgument,
				"redirect_uris must use http or https scheme")
		}
	}

	if err := s.clientRepo.CreateClient(ctx, client); err != nil {
		return nil, err
	}

	now := time.Now()
	return &DynamicRegistrationResponse{
		ClientID:                clientID,
		ClientSecret:            plaintextSecret,
		ClientIDIssuedAt:        now.Unix(),
		ClientName:              client.Name,
		RedirectURIs:            req.RedirectURIs,
		GrantTypes:              filteredGrants,
		ResponseTypes:           filteredRT, // (#798 D2) echo what was REGISTERED, not the raw request (RFC 7591 3.2.1)
		TokenEndpointAuthMethod: req.TokenEndpointAuthMethod,
		Scope:                   strings.Join(scopes, " "),
	}, nil
}

// --- Token Exchange (RFC 8693) ---

// TokenExchangeRequestRFC8693 implements RFC 8693 token exchange parameters.
type TokenExchangeRequestRFC8693 struct {
	TenantID           uuid.UUID
	ClientID           string
	SubjectToken       string
	SubjectTokenType   string
	ActorToken         string
	ActorTokenType     string
	Resource           string
	Audience           string
	Scope              []string
	RequestedTokenType string
}

// ExchangeToken implements RFC 8693 token exchange.
//
// Deprecated: this legacy entry point previously performed no client

// DCR redirect-URI element cap (#798 R37): mirrors the R150 scalar caps but
// for the one array field.
const dcrMaxRedirectURILen = 2048
