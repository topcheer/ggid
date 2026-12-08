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

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// socialState holds the OAuth state context for CSRF protection.
type socialState struct {
	TenantID    uuid.UUID
	Provider    string
	RedirectURI string
	CreatedAt   time.Time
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
}

// handleSocialLogin initiates the OAuth flow for a social provider.
// GET /api/v1/auth/social/{provider}?redirect_uri=https://console.ggid.iot2.win/auth/callback
func (h *Handler) handleSocialLogin(w http.ResponseWriter, r *http.Request) {
	provider, redirectURI, err := parseSocialPath(r.URL.Path)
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

	// Load connector config from DB.
	cfg, err := h.loadSocialConfig(r.Context(), tenantID, provider)
	if err != nil {
		writeSocialConfigError(w, provider, err)
		return
	}

	// Create connector instance.
	connector, err := createSocialConnector(provider, cfg)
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

	// P2-11 fix: Validate redirect_uri against allowlist to prevent open redirect.
	if redirectURI != "" && !isAllowedRedirectURI(redirectURI) {
		writeError(w, http.StatusBadRequest, "redirect_uri not allowed")
		return
	}

	// Store state for CSRF protection (5 min TTL).
	socialStates.Set(state, &socialState{
		TenantID:    tenantID,
		Provider:    provider,
		RedirectURI: redirectURI,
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

// handleSocialCallback handles the IdP callback, exchanges the code for user
// info, JIT-provisions or links the user, and issues a JWT.
// GET /api/v1/auth/social/{provider}/callback?code=...&state=...
func (h *Handler) handleSocialCallback(w http.ResponseWriter, r *http.Request) {
	provider, _, err := parseSocialPath(r.URL.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}

	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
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

	// Load connector config.
	cfg, err := h.loadSocialConfig(r.Context(), st.TenantID, provider)
	if err != nil {
		writeSocialConfigError(w, provider, err)
		return
	}

	connector, err := createSocialConnector(provider, cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}

	// Build callback URI (same as in handleSocialLogin).
	callbackURI := cfg.RedirectURI
	if callbackURI == "" {
		callbackURI = socialCallbackURL(r, provider)
	}

	// Exchange code for user info.
	userInfo, err := connector.HandleCallback(r.Context(), code, state, callbackURI)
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

	// JIT provision: find or create user.
	userID, err := h.jitProvisionUser(r.Context(), st.TenantID, userInfo)
	if err != nil {
		slog.Error("social callback: JIT provision", "provider", provider, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to provision user")
		return
	}

	// Issue JWT.
	token, err := h.issueSocialJWT(r.Context(), st.TenantID, userID, provider)
	if err != nil {
		slog.Error("social callback: issue JWT", "provider", provider, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to issue token")
		return
	}

	// Audit: social login success.
	h.publishAuditEvent("user.social_login", "success", st.TenantID, userID)

	// Redirect to frontend with token in URL fragment (not query param — avoids logging).
	frontendURL := st.RedirectURI
	if frontendURL == "" {
		frontendURL = "/auth/callback"
	}
	redirectURL := fmt.Sprintf("%s#access_token=%s&token_type=Bearer&provider=%s", frontendURL, token, provider)
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// jitProvisionUser finds an existing user by external identity or creates a new one.
func (h *Handler) jitProvisionUser(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
	// 1. Check if external identity already linked.
	if h.pool != nil {
		var userIDStr string
		err := h.pool.QueryRow(ctx,
			`SELECT user_id::text FROM user_external_identities
			 WHERE provider = $1 AND external_id = $2
			 AND user_id IN (SELECT id FROM users WHERE tenant_id = $3)`,
			info.Provider, info.ExternalID, tenantID).Scan(&userIDStr)
		if err == nil {
			return uuid.Parse(userIDStr)
		}
	}

	// 2. Check if email matches an existing user in the tenant.
	// P2-13 fix: Only merge by email when the IdP has verified the email ownership.
	// Without this, an attacker can register a social account with a victim's email
	// and gain access to the victim's existing account (account takeover).
	if h.pool != nil && info.Email != "" && info.EmailVerified {
		var userIDStr string
		err := h.pool.QueryRow(ctx,
			`SELECT id::text FROM users WHERE lower(email) = lower($1) AND tenant_id = $2 -- (#250 R100)`,
			info.Email, tenantID).Scan(&userIDStr)
		if err == nil {
			userID, _ := uuid.Parse(userIDStr)
			h.linkExternalIdentity(ctx, tenantID, userID, info)
			return userID, nil
		}
	}

	// If email is not verified and matches no external identity, create a new
	// account instead of merging — prevents account takeover via unverified email.
	if !info.EmailVerified && info.Email != "" {
		slog.Warn("social JIT: email not verified by IdP, creating new account instead of merging",
			"provider", info.Provider, "email", pii.MaskEmail(info.Email))
	}

	// 3. Create new user via identity client (JIT provisioning).
	username := info.Email
	if username == "" {
		username = fmt.Sprintf("%s_%s", info.Provider, info.ExternalID)
	}
	displayName := info.Name
	if displayName == "" {
		displayName = username
	}

	user, err := h.authSvc.IdentityClient().CreateUserFromSocial(
		ctx, tenantID, username, info.Email, displayName,
		info.Provider, info.ExternalID, info.RawClaims,
	)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create user from social: %w", err)
	}

	return user.ID, nil
}

// linkExternalIdentity inserts a record into user_external_identities.
func (h *Handler) linkExternalIdentity(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) {
	if h.pool == nil {
		return
	}
	metaJSON, _ := json.Marshal(info.RawClaims)
	_, err := h.pool.Exec(ctx,
		`INSERT INTO user_external_identities (id, user_id, provider, external_id, metadata)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (provider, external_id) DO NOTHING`,
		uuid.New(), userID, info.Provider, info.ExternalID, metaJSON)
	if err != nil {
		slog.Warn("link external identity", "err", err)
	}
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
		return nil, fmt.Errorf("unseal client_secret for %q: %w", provider, err)
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, fmt.Errorf("incomplete config for %q: client_id and client_secret required", provider)
	}
	return &cfg, nil
}

// sealedSecretPrefix marks a client_secret sealed at rest by the identity
// service's idp-config store (pkg/crypto encryptedPrefix).
const sealedSecretPrefix = "enc:"

// unsealClientSecret decrypts cfg.ClientSecret when it carries the sealed
// prefix. Plain (legacy or manually inserted) values pass through unchanged.
func unsealClientSecret(cfg *socialLoginConfig) error {
	if cfg == nil || !strings.HasPrefix(cfg.ClientSecret, sealedSecretPrefix) {
		return nil
	}
	plain, err := ggidcrypto.DecryptTOTPSecret(cfg.ClientSecret)
	if err != nil {
		return err
	}
	cfg.ClientSecret = plain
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
