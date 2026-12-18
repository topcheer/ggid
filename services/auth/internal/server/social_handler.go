package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/pii"
	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/service"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// socialState holds the OAuth state context for CSRF protection.
type socialState struct {
	TenantID    uuid.UUID
	Provider    string
	RedirectURI string
	// OAuth is non-nil when the sign-in started in OAuth mode (client_id
	// present). It carries the authorize parameters that are replayed to
	// /oauth/authorize after the provider exchange, so the code is bound to
	// the same client, redirect URI, PKCE challenge, nonce and state the app
	// sent.
	OAuth     *socialOAuthParams
	CreatedAt time.Time
	// PendingIdentity is set on the state of an account-linking page (see
	// renderAccountLinkingPage): the provider identity is verified but not
	// yet attached to a user, because the person has not chosen between a
	// new account and an existing one.
	PendingIdentity *social.UserInfo
	// ConfigScope is the level whose connector the sign-in started with: the
	// app's own when it has one for the provider, else the tenant's (the zero
	// value). The callback reloads that one (social_client_config.go).
	ConfigScope socialConfigScope
}

// socialOAuthParams are the authorize parameters of an OAuth-mode social
// sign-in. They are captured at the start endpoint, kept in the server-side
// state entry and replayed - untouched - to /oauth/authorize once the
// provider exchange and JIT provisioning succeeded.
type socialOAuthParams struct {
	ClientID            string
	RedirectURI         string
	State               string
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
}

// Test seams for the social flow; nil in production.
type (
	socialConfigLoader func(ctx context.Context, tenantID uuid.UUID, provider string) (*socialLoginConfig, error)
	// clientSocialConfigLoader reads the connector an app owns for a
	// provider: found is false when the app owns none, found with a nil config
	// is one that is switched off (see loadClientSocialConfig).
	clientSocialConfigLoader func(ctx context.Context, tenantID uuid.UUID, clientID, provider string) (*socialLoginConfig, bool, error)
	socialConnectorFactory   func(provider string, cfg *socialLoginConfig) (social.Connector, error)
	socialUserProvisioner    func(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error)
	socialTicketIssuer       func(ctx context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error)
	socialLegacyTokenIssuer  func(ctx context.Context, tenantID, userID uuid.UUID, provider string) (string, error)
	socialLinkAuthenticator  func(ctx context.Context, tenantID uuid.UUID, username, password, mfaCode string) (uuid.UUID, int, string)
	// socialPasswordlessAccount reports whether the tenant has a live account
	// by this identifier that has no enabled password (bindAccountHasNoPassword).
	socialPasswordlessAccount func(ctx context.Context, tenantID uuid.UUID, identifier string) bool
	// socialIdentityOwner reports whether a freshly verified provider identity
	// is the user's own (appleIdentityBelongsToUser).
	socialIdentityOwner func(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) (bool, error)
	// socialConnectorLister reads the tenant's enabled connectors for
	// GET /api/v1/auth/social/connectors. clientID is the OAuth client the
	// request names for itself, or empty; a row's Native says whether that
	// client may sign in from a native app through the row's provider.
	socialConnectorLister func(ctx context.Context, tenantID uuid.UUID, clientID string) ([]socialConnectorRow, error)
)

// socialConnectorRow is one enabled tenant connector as the listing needs it.
type socialConnectorRow struct {
	ID     string
	Slug   string
	Native bool
	// Scope says where the row comes from for the client named: the connector
	// the app owns for the provider (socialScopeClient), else the tenant's.
	Scope socialConfigScope
}

// listSocialConnectorRows is the connector listing for one client: per
// provider, the connector the app owns when it has one (client_idp_configs,
// docs/design/social-connectors-per-app.md), else the tenant's
// (tenant_idp_configs), which is what it always was for an app that owns
// none. An entry the app owns that is switched off takes the provider off
// the app's list; with no client named only the tenant's are listed.
// Native sign-in is registered per OAuth client in the apple connector's
// config (config_json.native_apps), so Native is answered for the one client
// the request names; with no client named it is false for every row.
func (h *Handler) listSocialConnectorRows(ctx context.Context, tenantID uuid.UUID, clientID string) ([]socialConnectorRow, error) {
	rows, err := h.pool.Query(ctx,
		`SELECT slug, id, native, scope FROM (
		        SELECT DISTINCT ON (slug) slug, id, native, on_off, scope FROM (
		                SELECT lower(name) AS slug, id::text AS id,
		                       COALESCE(lower(name) = 'apple' AND (config_json -> 'native_apps') ? $3, false) AS native,
		                       COALESCE(enabled, true) AS on_off, 'client'::text AS scope, created_at
		                  FROM client_idp_configs
		                 WHERE tenant_id = $1 AND client_id = $3 AND idp_type = 'oidc'
		                   AND lower(name) = ANY($2)
		                UNION ALL
		                SELECT lower(name), id::text,
		                       COALESCE(lower(name) = 'apple' AND (config_json -> 'native_apps') ? $3, false),
		                       enabled, 'tenant', created_at
		                  FROM tenant_idp_configs
		                 WHERE tenant_id = $1 AND idp_type = 'oidc' AND enabled = true
		                   AND lower(name) = ANY($2)
		        ) AS candidates ORDER BY slug, scope = 'tenant', created_at DESC
		) AS effective WHERE on_off ORDER BY slug`,
		tenantID, socialProviderSlugs, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []socialConnectorRow
	for rows.Next() {
		var row socialConnectorRow
		var scope string
		if err := rows.Scan(&row.Slug, &row.ID, &row.Native, &scope); err != nil {
			return nil, err
		}
		if scope == "client" {
			row.Scope = socialScopeClient
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// parseSocialOAuthParams reads the OAuth-mode authorize parameters from the
// start request. It returns (nil, nil) when no client_id is present: that is
// the legacy fragment flow, which stays exactly as it was. Validation here is
// the early, cheap part; /oauth/authorize remains the authoritative check of
// client registration, redirect URI and PKCE. redirect_uri is validated by the
// caller, because its rule depends on the mode.
func parseSocialOAuthParams(q url.Values) (*socialOAuthParams, error) {
	clientID := strings.TrimSpace(q.Get("client_id"))
	if clientID == "" {
		return nil, nil
	}
	if len(clientID) > 128 || strings.ContainsAny(clientID, " \t\r\n+") {
		return nil, fmt.Errorf("invalid client_id")
	}
	challenge := q.Get("code_challenge")
	if challenge == "" {
		return nil, fmt.Errorf("code_challenge is required for OAuth sign-in")
	}
	if !isValidPKCEChallenge(challenge) {
		return nil, fmt.Errorf("invalid code_challenge")
	}
	if method := q.Get("code_challenge_method"); method != "S256" {
		return nil, fmt.Errorf("code_challenge_method must be S256")
	}
	state := q.Get("state")
	if len(state) > 512 {
		return nil, fmt.Errorf("state parameter too long")
	}
	nonce := q.Get("nonce")
	if len(nonce) > 256 {
		return nil, fmt.Errorf("nonce parameter too long")
	}
	scope := q.Get("scope")
	if len(scope) > 2048 {
		return nil, fmt.Errorf("scope parameter too long")
	}
	return &socialOAuthParams{
		ClientID:            clientID,
		State:               state,
		Nonce:               nonce,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scope:               scope,
	}, nil
}

// validateSocialOAuthRedirectURI is the OAuth-mode syntax check of redirect_uri.
// /oauth/authorize validates it against the client's registered redirect URIs
// (exact match) before any code is issued, and that registration is the
// authority - it is what admits the private-use URIs of native apps (RFC 8252).
// Here it only has to be an absolute URI without a fragment, since the value is
// replayed to the authorize endpoint from the server-side state entry.
func validateSocialOAuthRedirectURI(uri string) error {
	if uri == "" {
		return stderrors.New("redirect_uri is required for OAuth sign-in")
	}
	if len(uri) > 2048 {
		return stderrors.New("redirect_uri too long")
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme == "" || strings.Contains(uri, "#") {
		return stderrors.New("invalid redirect_uri")
	}
	return nil
}

// isValidPKCEChallenge accepts the base64url text of an S256 code_challenge
// (43 chars) up to the RFC 7636 maximum of 128.
func isValidPKCEChallenge(challenge string) bool {
	if len(challenge) < 43 || len(challenge) > 128 {
		return false
	}
	for _, c := range challenge {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// socialAuthorizeURL builds the browser redirect that hands the freshly
// verified identity to the OAuth service. The ticket is single-use and bound
// to the provisioned user and tenant; the authorize endpoint consumes it and
// issues the code to the same client / redirect URI / PKCE challenge / nonce
// the app sent.
func socialAuthorizeURL(p *socialOAuthParams, ticket string) string {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", p.ClientID)
	q.Set("redirect_uri", p.RedirectURI)
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	if p.State != "" {
		q.Set("state", p.State)
	}
	if p.Nonce != "" {
		q.Set("nonce", p.Nonce)
	}
	q.Set("code_challenge", p.CodeChallenge)
	q.Set("code_challenge_method", p.CodeChallengeMethod)
	q.Set("auth_ticket", ticket)
	return "/oauth/authorize?" + q.Encode()
}

// socialStateStore is a simple in-memory TTL store for OAuth state.
type socialStateStore struct {
	mu      sync.RWMutex
	entries map[string]socialStateEntry
}

type socialStateEntry struct {
	value    *socialState
	expireAt time.Time
}

var socialStates = &socialStateStore{entries: make(map[string]socialStateEntry)}

// isAllowedRedirectURI validates that the redirect_uri is a safe destination.
// Prevents open redirect attacks (P1-6): validates against CONSOLE_BASE_URL
// or GGID_ALLOWED_REDIRECT_DOMAINS (comma-separated) allowlist.
// localhost is always allowed for development.
func isAllowedRedirectURI(uri string) bool {
	parsed, err := url.Parse(uri)
	if err != nil {
		return false
	}
	if parsed.Host == "" {
		return false
	}

	// Always allow localhost for development.
	if parsed.Host == "localhost" || strings.HasPrefix(parsed.Host, "localhost:") ||
		parsed.Host == "127.0.0.1" || strings.HasPrefix(parsed.Host, "127.0.0.1:") {
		return parsed.Scheme == "http" || parsed.Scheme == "https"
	}

	if parsed.Scheme != "https" {
		return false
	}

	// Build allowlist from env vars.
	allowed := map[string]bool{}

	// CONSOLE_BASE_URL is the primary frontend URL.
	if consoleURL := os.Getenv("CONSOLE_BASE_URL"); consoleURL != "" {
		if u, err := url.Parse(consoleURL); err == nil && u.Host != "" {
			allowed[u.Host] = true
		}
	}

	// GGID_ALLOWED_REDIRECT_DOMAINS for multi-domain setups.
	for _, domain := range strings.Split(os.Getenv("GGID_ALLOWED_REDIRECT_DOMAINS"), ",") {
		domain = strings.TrimSpace(domain)
		if domain != "" {
			allowed[domain] = true
		}
	}

	// SECURITY: fail-closed — if no allowlist is configured, only permit
	// localhost for development. Never fall back to a hardcoded domain that
	// could expire and be taken over by an attacker to steal JWT tokens.
	if len(allowed) == 0 {
		host := parsed.Hostname()
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return true
		}
		return false
	}

	return allowed[parsed.Host]
}

func (s *socialStateStore) Set(key string, val *socialState, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// SECURITY: Cap store size to prevent OOM from abandoned social login flows.
	const maxSocialStates = 10000
	if len(s.entries) >= maxSocialStates {
		now := time.Now()
		for k, e := range s.entries {
			if now.After(e.expireAt) {
				delete(s.entries, k)
			}
		}
		// If still full after cleanup, evict oldest
		if len(s.entries) >= maxSocialStates {
			for k := range s.entries {
				delete(s.entries, k)
				break
			}
		}
	}
	s.entries[key] = socialStateEntry{value: val, expireAt: time.Now().Add(ttl)}
}

func (s *socialStateStore) Get(key string) (*socialState, bool) {
	s.mu.RLock()
	e, ok := s.entries[key]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if time.Now().After(e.expireAt) {
		// (R68, sa-34 finding) The delete used to run on the stale
		// RLock snapshot: a concurrent Set replacing this key with a
		// fresh entry between RUnlock and Lock was deleted on an
		// expired view. Re-verify under the write lock.
		s.mu.Lock()
		if cur, ok := s.entries[key]; ok && time.Now().After(cur.expireAt) {
			delete(s.entries, key)
		}
		s.mu.Unlock()
		return nil, false
	}
	return e.value, true
}

func (s *socialStateStore) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
}

// socialLoginConfig is the JSON shape stored in idp_config.config_json.
type socialLoginConfig struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RedirectURI  string `json:"redirect_uri"` // optional override

	// Sign in with Apple can sign its own client secrets from the team's
	// private key instead of storing a pre-signed JWT, which Apple caps at
	// six months. With the three fields below set, client_secret may be empty.
	TeamID     string `json:"team_id"`
	KeyID      string `json:"key_id"`
	PrivateKey string `json:"private_key"` // PEM, sealed at rest like client_secret

	// AccountLinkingPrompt asks, before a new account is created for an
	// identity that matches no existing user, whether the person would rather
	// sign in to an existing account once and bind the identity to it.
	AccountLinkingPrompt bool `json:"account_linking_prompt"`

	// NativeApps lets an app sign in from the platform's own sheet instead
	// of the browser flow (see handleSocialNative). It maps the OAuth client
	// id of the app to the provider's client its sheet issues codes for -
	// with Apple, the app's App ID (its Bundle ID). A client that is not
	// listed cannot use the native endpoint.
	NativeApps map[string]string `json:"native_apps"`
}

// hasCredentials reports whether the config carries everything its connector
// needs: client_id plus either a ready-made client secret or the key material
// Apple signs client secrets with.
func (c *socialLoginConfig) hasCredentials() bool {
	if c.ClientID == "" {
		return false
	}
	return c.ClientSecret != "" || (c.TeamID != "" && c.KeyID != "" && c.PrivateKey != "")
}

// handleSocialLogin initiates the OAuth flow for a social provider.
// GET /api/v1/auth/social/{provider}?redirect_uri=<post-login destination>
//
// Two modes, told apart by client_id:
//
//   - OAuth mode (client_id present, with redirect_uri and an S256
//     code_challenge): an authorization-code + PKCE sign-in. After the provider
//     exchange the browser is sent to /oauth/authorize with a single-use
//     auth_ticket, and the code is issued for the client / redirect URI /
//     challenge / nonce / state sent here - so the app gets refreshable tokens
//     like it does for the password flow.
//   - Legacy mode (no client_id): the browser is sent to redirect_uri with an
//     auth-service access token in the URL fragment. There is no refresh token
//     in this mode.
func (h *Handler) handleSocialLogin(w http.ResponseWriter, r *http.Request) {
	// One prefix route serves the whole flow (the mux registers
	// "/api/v1/auth/social/"); the IdP callback and the native sign-in are
	// dispatched explicitly.
	if strings.HasSuffix(r.URL.Path, "/callback") {
		h.handleSocialCallback(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/native") {
		h.handleSocialNative(w, r)
		return
	}

	provider, _, err := parseSocialPath(r.URL.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}

	// Resolve tenant from header or query param (social login is pre-auth).
	tenantID, err := resolveSocialTenant(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "tenant context required: set X-Tenant-ID header or ?tenant_id= param")
		return
	}

	// Load the connector: the app's own for the provider when the sign-in names
	// an app that has one, else the tenant's (social_client_config.go). Only
	// the client's presence and bound are read here; the authorize parameters
	// are validated below, as before.
	cfg, scope, err := h.resolveSocialConfig(r.Context(), tenantID, nativeListingClient(r), provider)
	if err != nil {
		writeSocialConfigErrorAt(w, provider, err, scope)
		return
	}

	// Create connector instance.
	connector, err := h.newSocialConnector(provider, cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}

	// Generate state for CSRF protection.
	state := uuid.New().String()

	// Build callback URI. The IdP must redirect back to the auth service's
	// own callback endpoint, so only an explicit config override wins; the
	// browser's redirect_uri is the post-login destination, never the
	// OAuth callback (passing it here sent Google to the console and broke
	// the code exchange).
	callbackURI := cfg.RedirectURI
	if callbackURI == "" {
		callbackURI = socialCallbackURL(r, provider)
	}

	// The post-login destination travels as a query parameter. It was never
	// read here before (parseSocialPath only looks at the path), which left
	// the allowlist check below as dead code and every sign-in landing on a
	// relative "/auth/callback" on the API host. Read it explicitly.
	q := r.URL.Query()
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))

	// OAuth mode: validate what can be validated now and carry the rest in
	// the server-side state entry.
	oauthParams, err := parseSocialOAuthParams(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if oauthParams != nil {
		// This endpoint never sends the browser to redirect_uri in OAuth mode:
		// it sends it to /oauth/authorize on this host, which checks redirect_uri
		// against the client's registration. Only the syntax is checked here.
		if err := validateSocialOAuthRedirectURI(redirectURI); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		oauthParams.RedirectURI = redirectURI
	} else if redirectURI != "" && !isAllowedRedirectURI(redirectURI) {
		// Legacy mode sends the browser to redirect_uri with the access token in
		// the fragment, so the destination itself has to be trusted.
		writeError(w, http.StatusBadRequest, "redirect_uri not allowed")
		return
	}

	// Store state for CSRF protection (5 min TTL).
	socialStates.Set(state, &socialState{
		TenantID:    tenantID,
		Provider:    provider,
		RedirectURI: redirectURI,
		OAuth:       oauthParams,
		ConfigScope: scope,
		CreatedAt:   time.Now(),
	}, 5*time.Minute)

	authURL, err := connector.GetAuthURL(r.Context(), state, callbackURI)
	if err != nil {
		slog.Error("social login: get auth URL", "provider", provider, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to generate authorization URL")
		return
	}

	slog.Info("social login: redirecting", "provider", provider, "tenant", tenantID)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// handleSocialCallback completes the OAuth flow: validates state, exchanges
// the code, finds or provisions the user, and issues the code ticket.
// GET|POST /api/v1/auth/social/{provider}/callback?code=...&state=...
func (h *Handler) handleSocialCallback(w http.ResponseWriter, r *http.Request) {
	provider, _, err := parseSocialPath(r.URL.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Providers return the code in the query string by default. One that asks
	// for response_mode=form_post - Sign in with Apple does - sends it in the
	// body of a POST instead, together with the name and email that are only
	// transmitted on the first authorisation. The gateway rejects bodies it
	// has no decoder for, so the form is parsed here and not via Decode.
	code, state := r.URL.Query().Get("code"), r.URL.Query().Get("state")
	var form url.Values
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		form = r.PostForm
		if code == "" {
			code = form.Get("code")
		}
		if state == "" {
			state = form.Get("state")
		}
	}
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "missing code or state parameter")
		return
	}

	// Validate state.
	st, ok := socialStates.Get(state)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid or expired state")
		return
	}
	socialStates.Delete(state)

	if st.Provider != provider {
		writeError(w, http.StatusBadRequest, "provider mismatch in state")
		return
	}

	// Load the connector the sign-in started with: the app's own when the
	// state says so, else the tenant's. An app's entry deleted in between is
	// "not configured", not a switch to other credentials.
	cfg, err := h.loadSocialConfigAt(r.Context(), st.TenantID, st.oauthClientID(), provider, st.ConfigScope)
	if err != nil {
		writeSocialConfigErrorAt(w, provider, err, st.ConfigScope)
		return
	}

	connector, err := h.newSocialConnector(provider, cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}

	// Build callback URI (same as in handleSocialLogin).
	callbackURI := cfg.RedirectURI
	if callbackURI == "" {
		callbackURI = socialCallbackURL(r, provider)
	}

	// Exchange code for user info. A connector that was handed a form_post
	// gets the whole form, because the first-authorisation name and email
	// travel only there.
	var userInfo *social.UserInfo
	if fc, ok := connector.(social.FormCallbackConnector); ok && form != nil {
		userInfo, err = fc.HandleFormCallback(r.Context(), form, callbackURI)
	} else {
		userInfo, err = connector.HandleCallback(r.Context(), code, state, callbackURI)
	}
	if err != nil {
		slog.Error("social callback: exchange", "provider", provider, "err", err)
		writeError(w, http.StatusBadGateway, "failed to exchange authorization code")
		return
	}

	// Set tenant context for downstream calls.
	tc := &tenant.Context{
		TenantID:       st.TenantID,
		IsolationLevel: tenant.IsolationShared,
	}
	r = r.WithContext(tenant.WithContext(r.Context(), tc))

	// Find or create the user, or stop at the account choice.
	userID, choose, err := h.settleSocialUser(r.Context(), st, userInfo, cfg.AccountLinkingPrompt)
	if err != nil {
		slog.Error("social callback: JIT provision", "provider", provider, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to provision user")
		return
	}
	if choose {
		h.renderAccountLinkingPage(w, r, st, userInfo)
		return
	}
	h.completeSocialSignIn(w, r, st, userID, provider)
}

// settleSocialUser maps a verified provider identity to a user, the way the
// account-linking setting decides. With the prompt on, an identity that
// belongs to no user leads to a choice instead of a silent sign-up: create a
// new account, or sign in to an existing one once and bind the identity to
// it. choose is then true and the caller offers that choice. An error is a
// provisioning failure the caller answers.
func (h *Handler) settleSocialUser(ctx context.Context, st *socialState, info *social.UserInfo, prompt bool) (userID uuid.UUID, choose bool, err error) {
	if prompt && h.socialUserProvisioner == nil {
		userID, known := h.resolveSocialUser(ctx, st.TenantID, info)
		if !known {
			return uuid.Nil, true, nil
		}
		return userID, false, nil
	}

	userID, err = h.jitProvisionUser(ctx, st.TenantID, info)
	if stderrors.Is(err, service.ErrIdentityConflict) {
		// The address belongs to an account that has not verified it. The
		// sign-in was therefore not matched to that account, and no account
		// can be made for the address either. This one case is what the
		// choice answers even where the prompt is off: signing in to the
		// account is what links, and nothing is decided for the person.
		return uuid.Nil, true, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return userID, false, nil
}

// completeSocialSignIn finishes a social sign-in for a settled user by
// redirecting the browser to what socialSignInRedirect returns.
func (h *Handler) completeSocialSignIn(w http.ResponseWriter, r *http.Request, st *socialState, userID uuid.UUID, provider string) {
	redirectURL, err := h.socialSignInRedirect(r.Context(), st, userID, provider)
	if err != nil {
		slog.Error("social callback: finish sign-in", "provider", provider, "err", err)
		var si *socialSignInError
		if stderrors.As(err, &si) {
			writeError(w, si.Status, si.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to issue token")
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// socialSignInError is a failure of socialSignInRedirect with the status and
// text the browser is answered with.
type socialSignInError struct {
	Status  int
	Message string
	Err     error
}

func (e *socialSignInError) Error() string { return e.Err.Error() }

func (e *socialSignInError) Unwrap() error { return e.Err }

// socialSignInRedirect records the sign-in and returns where the browser
// continues: the code ticket for /oauth/authorize (OAuth mode) or the legacy
// redirect with the auth-service JWT in its fragment (legacy mode).
//
// OAuth mode: the ticket is minted only here, after the provider exchange and
// provisioning succeeded, and is bound to this user and tenant. /oauth/authorize
// consumes it (single-use), performs the consent check and issues a code
// for the same client / redirect URI / PKCE challenge / nonce / state.
func (h *Handler) socialSignInRedirect(ctx context.Context, st *socialState, userID uuid.UUID, provider string) (string, error) {
	h.publishAuditEvent("user.social_login", "success", st.TenantID, userID)

	if st.OAuth != nil {
		ticket, err := h.issueSocialTicket(ctx, st.TenantID, userID, strings.Fields(st.OAuth.Scope))
		if err != nil {
			return "", &socialSignInError{Status: http.StatusServiceUnavailable, Message: "failed to issue auth ticket", Err: err}
		}
		return socialAuthorizeURL(st.OAuth, ticket), nil
	}

	// Legacy mode: issue an auth-service JWT and return it in the fragment.
	token, err := h.issueSocialToken(ctx, st.TenantID, userID, provider)
	if err != nil {
		return "", &socialSignInError{Status: http.StatusInternalServerError, Message: "failed to issue token", Err: err}
	}
	// Token in the URL fragment, not a query parameter, so it stays out of logs.
	return socialLegacyRedirectURL(st.RedirectURI, token, provider), nil
}

// jitProvisionUser finds an existing user by external identity or creates a new one.
func (h *Handler) jitProvisionUser(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
	if h.socialUserProvisioner != nil {
		return h.socialUserProvisioner(ctx, tenantID, info)
	}
	if userID, known := h.resolveSocialUser(ctx, tenantID, info); known {
		return userID, nil
	}
	userID, err := h.createSocialUser(ctx, tenantID, info)
	if err != nil {
		return uuid.Nil, err
	}
	// The new account belongs to this provider identity from now on, so
	// the next sign-in is recognised at the first lookup instead of having
	// to fall back to a match on the email address.
	if err := h.linkExternalIdentity(ctx, tenantID, userID, info); err != nil {
		slog.Warn("social JIT: link new account to its identity", "provider", info.Provider, "err", err)
	}
	return userID, nil
}

// resolveSocialUser maps a provider identity to an existing user of the
// tenant, linking the identity when it is matched by email. known is false
// when the identity belongs to no user yet and nothing was written.
func (h *Handler) resolveSocialUser(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (userID uuid.UUID, known bool) {
	// users and user_external_identities are under row-level security: a
	// statement only sees the tenant's rows when the transaction names the
	// tenant (beginTenantTx). On a bare pooled connection every lookup below
	// answers "nobody", and every such sign-in then tries to create a second
	// account for the same person.
	tx, err := h.beginTenantTx(ctx, tenantID)
	if err != nil {
		slog.Warn("social JIT: open tenant transaction", "err", err)
		return uuid.Nil, false
	}
	defer tx.Rollback(ctx)

	// 1. Check if external identity already linked. An account that was
	// deleted is nobody's: its link may still exist (accounts deleted before
	// the link was purged with the account), and it must not sign in.
	var userIDStr string
	err = tx.QueryRow(ctx,
		`SELECT user_id::text FROM user_external_identities
		 WHERE provider = $1 AND external_id = $2
		 AND user_id IN (SELECT id FROM users WHERE tenant_id = $3 AND deleted_at IS NULL)`,
		info.Provider, info.ExternalID, tenantID).Scan(&userIDStr)
	if err == nil {
		if id, perr := uuid.Parse(userIDStr); perr == nil {
			return id, true
		}
		return uuid.Nil, false
	}

	// 2. Check if the email is the verified address of an existing user of the
	// tenant.
	// Both sides must have established that the address is the person's: the
	// IdP for the one signing in (P2-13: without that, a social account
	// registered with somebody else's address took that account over), and
	// the existing account for itself. An account registered with an address
	// it never verified can be anybody's - an attacker's registration with
	// the victim's address - and signing the victim into it would hand over
	// everything they store from then on to whoever knows its password
	// (pre-account hijacking). Such a sign-in goes to the account-linking
	// page instead, where signing in to the account is a deliberate act.
	if info.Email != "" && info.EmailVerified {
		err := tx.QueryRow(ctx,
			`SELECT id::text FROM users WHERE lower(email) = lower($1) AND tenant_id = $2 AND email_verified AND deleted_at IS NULL -- (#250 R100)`,
			info.Email, tenantID).Scan(&userIDStr)
		if err == nil {
			if id, perr := uuid.Parse(userIDStr); perr == nil {
				if err := insertExternalIdentity(ctx, tx, id, info); err != nil {
					slog.Warn("link external identity", "err", err)
				}
				if err := tx.Commit(ctx); err != nil {
					slog.Warn("social JIT: commit link", "err", err)
				}
				return id, true
			}
			return uuid.Nil, false
		}
	}

	// If email is not verified and matches no external identity, create a new
	// account instead of merging — prevents account takeover via unverified email.
	if !info.EmailVerified && info.Email != "" {
		slog.Warn("social JIT: email not verified by IdP, creating new account instead of merging",
			"provider", info.Provider, "email", pii.MaskEmail(info.Email))
	}
	return uuid.Nil, false
}

// beginTenantTx starts a transaction that names the tenant for PostgreSQL's
// row-level security. The identity tables (users, user_emails,
// user_external_identities) only show a tenant's rows to a transaction that
// has set app.tenant_id; a plain pooled connection sees none of them and its
// writes are refused. tenantID is taken explicitly rather than from ctx, so
// the caller's tenant is what counts.
func (h *Handler) beginTenantTx(ctx context.Context, tenantID uuid.UUID) (pgx.Tx, error) {
	if h.pool == nil {
		return nil, stderrors.New("database not available")
	}
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set tenant for row-level security: %w", err)
	}
	return tx, nil
}

// insertExternalIdentity records that a provider identity belongs to a user.
// tx must name the tenant (beginTenantTx): the table is under row-level
// security.
//
// The unique constraint is on (provider, external_id), so an identity has one
// row. When that row still names an account that was deleted - the link was
// not purged with the account - the identity moves to the user given here:
// a deleted account is nobody's, and the person signing in with it is
// starting over. An identity linked to a live account is left alone and
// reports success: the caller that needs to know (the account choice) asks
// externalIdentityOwner first.
func insertExternalIdentity(ctx context.Context, tx pgx.Tx, userID uuid.UUID, info *social.UserInfo) error {
	metaJSON, _ := json.Marshal(info.RawClaims)
	_, err := tx.Exec(ctx,
		`INSERT INTO user_external_identities (id, user_id, provider, external_id, metadata)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (provider, external_id) DO UPDATE
		 SET user_id = EXCLUDED.user_id, metadata = EXCLUDED.metadata, linked_at = NOW()
		 WHERE user_external_identities.user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)`,
		uuid.New(), userID, info.Provider, info.ExternalID, metaJSON)
	return err
}

// linkExternalIdentity binds a provider identity to a user of the tenant.
// It reports an error when the link could not be saved; a sign-in may still
// continue without it, but a sign-in that exists to create the link (the
// account-linking page) must not pretend to have succeeded. Without a
// database there is nothing to write against, and nothing is reported.
func (h *Handler) linkExternalIdentity(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) error {
	if h.pool == nil {
		return nil
	}
	tx, err := h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := insertExternalIdentity(ctx, tx, userID, info); err != nil {
		return fmt.Errorf("insert external identity: %w", err)
	}
	return tx.Commit(ctx)
}

// issueSocialJWT signs a JWT for the social-login user.
func (h *Handler) issueSocialJWT(ctx context.Context, tenantID, userID uuid.UUID, provider string) (string, error) {
	kp := h.authSvc.KeyProvider()
	if kp == nil {
		return "", fmt.Errorf("key provider not available")
	}

	meta := kp.Metadata()
	now := time.Now()
	// (sa-130 residual, landed R56) was context.Background() - no
	// deadline: if identity hung, this goroutine waited forever inside
	// the social-login request. Bounded to 10s via the request context.
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	roles, permissions := h.authSvc.GetUserScopesAndPermissions(sctx, tenantID, userID)

	claims := jwt.MapClaims{
		"iss":         h.authSvc.JWTIssuer(),
		"aud":         h.authSvc.JWTAudience(),
		"sub":         userID.String(),
		"tenant_id":   tenantID.String(),
		"roles":       roles,
		"permissions": permissions,
		"amr":         []string{"social", provider},
		"acr":         "AAL1",
		"iat":         now.Unix(),
		"exp":         now.Add(h.authSvc.JWTTTL()).Unix(),
		"jti":         uuid.New().String(),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = meta.KeyID

	signed, err := token.SignedString(kp.Signer())
	if err != nil {
		return "", fmt.Errorf("sign JWT: %w", err)
	}
	return signed, nil
}

// errSocialProviderNotConfigured is returned by loadSocialConfig when the
// tenant has no enabled config row for the provider.
var errSocialProviderNotConfigured = stderrors.New("social provider not configured for tenant")

// writeSocialConfigError maps loadSocialConfig failures to HTTP. An unconfigured
// provider is a client-side condition and MUST be 4xx: a 5xx here is counted by
// the gateway circuit breaker as an auth-backend failure, and a few clicks on a
// not-yet-set-up provider would trip it for every user.
func writeSocialConfigError(w http.ResponseWriter, provider string, err error) {
	if stderrors.Is(err, errSocialProviderNotConfigured) {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("social provider %q is not configured for this tenant", provider),
		})
		return
	}
	slog.Error("social login: load config", "provider", provider, "err", err)
	writeError(w, http.StatusServiceUnavailable, "social login temporarily unavailable")
}

// loadSocialConfig reads the IdP configuration from the database.
func (h *Handler) loadSocialConfig(ctx context.Context, tenantID uuid.UUID, provider string) (*socialLoginConfig, error) {
	if h.socialConfigLoader != nil {
		return h.socialConfigLoader(ctx, tenantID, provider)
	}
	if h.pool == nil {
		return nil, fmt.Errorf("database not available")
	}

	var configJSON string
	err := h.pool.QueryRow(ctx,
		`SELECT config_json FROM tenant_idp_configs
		 WHERE tenant_id = $1 AND idp_type = 'oidc' AND name = $2 AND enabled = true`,
		tenantID, provider).Scan(&configJSON)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: %q", errSocialProviderNotConfigured, provider)
	}
	if err != nil {
		return nil, fmt.Errorf("load social provider %q: %w", provider, err)
	}

	var cfg socialLoginConfig
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return nil, fmt.Errorf("invalid config JSON for %q: %w", provider, err)
	}
	// The identity service seals client_secret at rest ("enc:" prefix,
	// AES-256-GCM under GGID_ENCRYPTION_KEY) when a config is written through
	// /api/v1/tenants/{id}/idp-config. Unseal before handing it to the
	// connector; a plain value (legacy row) is used as-is.
	if err := unsealClientSecret(&cfg); err != nil {
		return nil, fmt.Errorf("unseal secrets for %q: %w", provider, err)
	}
	if !cfg.hasCredentials() {
		return nil, fmt.Errorf("incomplete config for %q: client_id and client_secret required (Apple: client_id with the team key)", provider)
	}
	return &cfg, nil
}

// sealedSecretPrefix marks a secret sealed at rest by the identity
// service's idp-config store (pkg/crypto encryptedPrefix).
const sealedSecretPrefix = "enc:"

// unsealClientSecret decrypts cfg.ClientSecret and cfg.PrivateKey when they
// carry the sealed prefix. Plain (legacy or manually inserted) values pass
// through unchanged.
func unsealClientSecret(cfg *socialLoginConfig) error {
	if cfg == nil {
		return nil
	}
	for _, secret := range []*string{&cfg.ClientSecret, &cfg.PrivateKey} {
		if !strings.HasPrefix(*secret, sealedSecretPrefix) {
			continue
		}
		plain, err := ggidcrypto.DecryptTOTPSecret(*secret)
		if err != nil {
			return err
		}
		*secret = plain
	}
	return nil
}
func parseSocialPath(path string) (provider string, callbackURI string, err error) {
	prefix := "/api/v1/auth/social/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", fmt.Errorf("invalid social login path")
	}
	rest := strings.TrimPrefix(path, prefix)
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		return "", "", fmt.Errorf("provider not specified")
	}
	return parts[0], "", nil
}

// socialCallbackURL builds the externally-facing OAuth callback URL for a
// social provider. TLS terminates at the gateway, which strips
// X-Forwarded-Proto and never re-sets it (router.go R89), so r.TLS is
// always nil in production and a transport-derived scheme yielded
// a plain-http URL which the IdP rejects against its registered
// https:// redirect URI. The callback always targets an external IdP, so
// https is the default; plain http is only correct for loopback/dev hosts.
// SOCIAL_CALLBACK_BASE_URL pins the full base (e.g. https://auth.example.com)
// for non-standard deployments, mirroring OAUTH_ISSUER_URL.
func socialCallbackURL(r *http.Request, provider string) string {
	base := os.Getenv("SOCIAL_CALLBACK_BASE_URL")
	if base == "" {
		base = socialCallbackScheme(r) + "://" + r.Host
	}
	return strings.TrimRight(base, "/") + "/api/v1/auth/social/" + provider + "/callback"
}

// socialCallbackScheme returns the public scheme for the social callback.
func socialCallbackScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".local") {
		return "http"
	}
	return "https"
}

// consoleCallbackURL is the web console's own callback page: it reads the
// access token from the URL fragment. CONSOLE_BASE_URL is the deployment's
// public console origin; without it the legacy relative path is kept.
func consoleCallbackURL() string {
	base := strings.TrimRight(os.Getenv("CONSOLE_BASE_URL"), "/")
	if base == "" {
		return "/auth/callback"
	}
	return base + "/auth/callback"
}

// socialLegacyRedirectURL builds the legacy (fragment) landing URL. The
// destination is the validated redirect_uri from the start request, or the
// console callback page when the caller did not send one.
func socialLegacyRedirectURL(redirectURI, token, provider string) string {
	if redirectURI == "" {
		redirectURI = consoleCallbackURL()
	}
	return fmt.Sprintf("%s#access_token=%s&token_type=Bearer&provider=%s", redirectURI, token, provider)
}

// resolveSocialTenant extracts tenant ID from header or query param.
func resolveSocialTenant(r *http.Request) (uuid.UUID, error) {
	idStr := r.Header.Get("X-Tenant-ID")
	if idStr == "" {
		idStr = r.URL.Query().Get("tenant_id")
	}
	if idStr == "" {
		return uuid.Nil, fmt.Errorf("missing tenant context")
	}
	return uuid.Parse(idStr)
}

// newSocialConnector creates the provider connector, honouring the test seam.
func (h *Handler) newSocialConnector(provider string, cfg *socialLoginConfig) (social.Connector, error) {
	if h.socialConnectorFactory != nil {
		return h.socialConnectorFactory(provider, cfg)
	}
	return createSocialConnector(provider, cfg)
}

// issueSocialTicket mints the auth_ticket of an OAuth-mode sign-in (see
// socialAuthorizeURL), honouring the test seam.
func (h *Handler) issueSocialTicket(ctx context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error) {
	if h.socialTicketIssuer != nil {
		return h.socialTicketIssuer(ctx, tenantID, userID, scopes)
	}
	return h.issueAuthTicket(ctx, tenantID, userID, scopes)
}

// issueSocialToken mints the auth-service JWT of a legacy-mode sign-in (it
// travels in the URL fragment), honouring the test seam.
func (h *Handler) issueSocialToken(ctx context.Context, tenantID, userID uuid.UUID, provider string) (string, error) {
	if h.socialLegacyTokenIssuer != nil {
		return h.socialLegacyTokenIssuer(ctx, tenantID, userID, provider)
	}
	return h.issueSocialJWT(ctx, tenantID, userID, provider)
}

// createSocialConnector creates a connector instance for the given provider.
func createSocialConnector(provider string, cfg *socialLoginConfig) (social.Connector, error) {
	switch strings.ToLower(provider) {
	case "google":
		return social.NewGoogleConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "github":
		return social.NewGitHubConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "discord":
		return social.NewDiscordConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "microsoft":
		return social.NewMicrosoftConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "gitlab":
		return social.NewGitLabConnector(cfg.ClientID, cfg.ClientSecret, "https://gitlab.com"), nil
	case "linkedin":
		return social.NewLinkedInConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "apple":
		if cfg.PrivateKey != "" {
			return social.NewAppleConnectorWithKey(cfg.ClientID, cfg.TeamID, cfg.KeyID, cfg.PrivateKey)
		}
		return social.NewAppleConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "slack":
		return social.NewSlackConnector(cfg.ClientID, cfg.ClientSecret), nil
	// China providers: fixed endpoints, same two-value credential shape.
	case "wechat":
		return social.NewWeChatConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "qq":
		return social.NewQQConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "dingtalk":
		return social.NewDingTalkConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "feishu":
		return social.NewFeishuConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "douyin":
		return social.NewDouyinConnector(cfg.ClientID, cfg.ClientSecret), nil
	case "weibo":
		return social.NewWeiboConnector(cfg.ClientID, cfg.ClientSecret), nil
	default:
		return nil, fmt.Errorf("unsupported social provider: %s", provider)
	}
}

// socialProviderSlugs is the closed set of provider names the social login
// flow (createSocialConnector) and the console Quick setup share. A tenant
// IdP config is only surfaced as a login button when its name is one of
// these slugs; other oidc rows are generic OIDC IdPs and never match.
var socialProviderSlugs = []string{"google", "github", "discord", "microsoft", "gitlab", "linkedin", "apple", "slack", "wechat", "qq", "dingtalk", "feishu", "douyin", "weibo"}

// socialProviderDisplayName humanises a provider slug for the login button.
func socialProviderDisplayName(slug string) string {
	switch slug {
	case "google":
		return "Google"
	case "github":
		return "GitHub"
	case "discord":
		return "Discord"
	case "microsoft":
		return "Microsoft"
	case "gitlab":
		return "GitLab"
	case "linkedin":
		return "LinkedIn"
	case "apple":
		return "Apple"
	case "slack":
		return "Slack"
	case "wechat":
		return "WeChat 微信"
	case "qq":
		return "QQ"
	case "dingtalk":
		return "DingTalk 钉钉"
	case "feishu":
		return "Feishu 飞书"
	case "douyin":
		return "Douyin 抖音"
	case "weibo":
		return "Weibo 微博"
	}
	return slug
}

// Ensure ggidcrypto import is used (referenced in issueSocialJWT via kp.Metadata()).
var _ ggidcrypto.KeyProvider = (ggidcrypto.KeyProvider)(nil)
