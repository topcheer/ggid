// Package router implements the HTTP reverse proxy router for the API Gateway.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ggidhttputil "github.com/ggid/ggid/pkg/httputil"
	pkgmiddleware "github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/posture"
	"github.com/ggid/ggid/pkg/shutdown"
	"github.com/ggid/ggid/pkg/sysconfig"
	"github.com/ggid/ggid/services/gateway/internal/config"
	"github.com/ggid/ggid/services/gateway/internal/healthcheck"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
	"github.com/google/uuid"
)

// publicPaths are paths that skip JWT verification.
var publicPaths = []string{
	"/api/v1/auth/login",
	"/api/v1/auth/verify",
	"/api/v1/auth/register",
	// (R279) an anonymous device session starts before anyone has signed
	// in: the device holds no token yet.
	"/api/v1/auth/anonymous",
	// The verification mail is the only way to finish a sign-up while the
	// email-verification switch is on: sign-in waits for the link, so the
	// browser that opens it holds no token yet. The link, its JSON form and
	// the request for a new mail are therefore anonymous - the token in the
	// link is what authorises the verification, and the resend answers the
	// same whether or not the address exists (rate-limited in the auth
	// service). Until r265 none of them was listed and the mailed link
	// answered 401 at the gateway.
	"/api/v1/auth/verify-email",
	"/api/v1/auth/email/verify",
	"/api/v1/auth/send-verification",
	"/api/v1/auth/email/resend",
	"/api/v1/auth/password/forgot",
	"/api/v1/auth/password/reset",
	"/api/v1/auth/password/strength",
	"/api/v1/auth/mfa/verify",
	"/api/v1/auth/mfa/challenge",
	"/api/v1/auth/mfa/radius/verify",
	"/api/v1/auth/mfa/yubikey/verify",
	"/api/v1/auth/mfa/methods",
	"/api/v1/auth/otp/send",                  // Passwordless OTP (SMS/Email)
	"/api/v1/auth/otp/verify",                // Passwordless OTP verification
	"/api/v1/auth/sms-otp/",                  // Backward compat OTP paths
	"/api/v1/auth/email-otp/",                // Backward compat OTP paths
	"/api/v1/auth/webauthn/login/begin",      // Passkey login (no JWT yet)
	"/api/v1/auth/webauthn/login/finish",     // Passkey login completion
	"/api/v1/identity/tenants/self-register", // B2B onboarding (R1-01)
	"/api/v1/auth/social/",                   // Social login OAuth flow (R1-02)
	"/api/v1/providers/status",               // Provider availability check (pre-auth)
	"/api/v1/oauth/clients/gcid-console",     // Console client auth_methods (pre-auth, read-only)
	"/api/v1/healthz",
	"/healthz",
	"/api/v1/identity/healthz",
	"/api/v1/auth/healthz",
	"/api/v1/oauth/healthz",
	"/api/v1/policy/healthz",
	"/api/v1/org/healthz",
	"/api/v1/audit/healthz",
	"/api/v1/system/initialized",
	"/api/v1/system/bootstrap",
	"/api/v1/system/status",
	"/api/v1/tenants/resolve",
	"/api/v1/health",
	"/api/v1/oauth/jwks",
	"/api/v1/oauth/.well-known/",
	"/api/v1/oauth/token",
	"/api/v1/oauth/authorize",
	"/api/v1/oauth/revoke",
	"/api/v1/oauth/introspect",
	"/api/v1/oauth/device",
	// RFC 8628 device authorization, anonymous by definition: the device has
	// no credentials yet. Only the request is public - /device/approve and
	// /device/verify, which turn a pending code into a token, stay behind
	// the JWT. Until r263 only the first of the three names the OAuth service
	// answers was listed, so the name the discovery document advertises and
	// the RFC name the CLI posts to both answered 401 and no device could
	// start the flow.
	"/api/v1/oauth/device_authorization",
	"/api/v1/oauth/device_authorize",
	"/api/v1/oauth/register",
	"/api/v1/oauth/backchannel",
	"/api/v1/oauth/userinfo",
	"/api/v1/auth/saml/",
	"/scim/v2/", // SCIM 2.0 uses its own bearer token, not JWT
	// SECURITY: /oauth/ prefix was too broad - it exposed admin endpoints
	// like /oauth/clients, /oauth/sessions, /oauth/config to unauthenticated
	// access. Replaced with specific public OAuth paths.
	"/oauth/authorize",
	"/oauth/token",
	"/oauth/revoke",
	"/oauth/introspect",
	"/oauth/device",
	"/oauth/register",
	"/oauth/jwks",
	"/oauth/.well-known/",
	"/oauth/consent",
	"/saml/metadata",     // SAML SP metadata (public)
	"/saml/acs",          // SAML Assertion Consumer Service (public, receives IdP responses)
	"/saml/login",        // SAML login redirect (public, starts SP-initiated flow)
	"/saml/sso",          // SAML SP-initiated SSO entry point (public)
	"/saml/idp/sso",      // SAML IdP SSO handler (public, renders login for SAML auth)
	"/saml/idp/metadata", // SAML IdP metadata (public)
	// SECURITY: /saml/config and /saml/ are NOT public — require admin auth.
	"/.well-known/",
	"/mcp", // (#950 R56) MCP self-authenticates (JWT + constant-time API key, #800) - gateway JWTAuth would 401 API-key MCP clients; chain layers BEFORE JWTAuth (RateLimiter/BotDetect/HostValidation/SecurityHeaders/BodyLimit) still apply
	"/docs",
	"/api-docs",
	"/login",
	"/register",
	"/forgot-password",
	"/reset-password",
	"/device",
}

// publicExactPaths (#164 R66): publicPaths entries that do NOT end in '/'
// are single-path public endpoints and must match EXACTLY - the old bare
// prefix match let management subpaths of the RFC-defined oauth endpoints
// (/api/v1/oauth/jwks/rotate, /introspect/batch, /token-events/stream,
// /device/approve, /introspection/stats...) skip JWT auth. Derived from the
// same list at init so the two can never drift; tree entries stay in the
// slice and keep prefix semantics.
var publicExactPaths = func() map[string]bool {
	m := make(map[string]bool)
	for _, pp := range publicPaths {
		if !strings.HasSuffix(pp, "/") {
			m[pp] = true
		}
	}
	return m
}()

// Gateway is the API Gateway HTTP handler.
// parseTrustedProxies (#394 R202) parses the configured CIDR/IP list once.
// Invalid entries are skipped loudly (a typo must not silently widen trust).
func parseTrustedProxies(cidrs []string) (out []*net.IPNet) {
	for _, c := range cidrs {
		if !strings.Contains(c, "/") {
			c += "/32"
		}
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		} else {
			slog.Warn("gateway: invalid trusted_proxies entry ignored", "entry", c, "error", err)
		}
	}
	return out
}

func atomicPointerTo(nets []*net.IPNet) (p *[]*net.IPNet) { return &nets }

// loadTrustedProxies snapshots the current trust list for a Director call.
func (gw *Gateway) loadTrustedProxies() []*net.IPNet {
	if p := gw.trustedProxies.Load(); p != nil {
		return *p
	}
	return nil
}

// rederiveClientIP (#394 R202) restores the trusted-proxy contract the R25
// strip broke: unconditionally strip client-supplied X-Real-IP/XFF (anti-
// spoof), then re-inject a value ONLY the gateway vouches for - the honest
// peer IP, or the peer-provided X-Real-IP when that peer is a configured
// trusted reverse proxy (nginx sets it faithfully; deploy/nginx/nginx.conf).
// Downstream auth clientIP() keys the password-reset cooldown on this
// value; without re-injection every tenant shared one gateway-pod key.
func rederiveClientIP(req *http.Request, trusted []*net.IPNet) string {
	peer := req.RemoteAddr
	if host, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
		peer = host
	}
	ip := net.ParseIP(peer)
	for _, n := range trusted {
		if ip != nil && n.Contains(ip) {
			// Peer is a trusted proxy: the X-Real-IP IT set (captured before
			// the Director strips the header) is the real client.
			if xri := req.Header.Get("X-Real-IP"); xri != "" && net.ParseIP(xri) != nil {
				return xri
			}
			// (pentest 2026-12 S2-4) Traefik-style ingress (the ggid.dev k3s
			// deployment) never sets X-Real-IP - it only appends X-Forwarded-
			// For, and it REPLACES any client-supplied X-Forwarded-* by default
			// (forwardedHeaders.insecure=false). With only the X-Real-IP branch
			// every public client collapsed onto the ingress pod IP: one shared
			// limiter bucket per route for the whole internet (trivial login/
			// register lockout DoS) and pod-IP attribution in auth sessions.
			// Rightmost entry = appended by the trusted peer itself.
			if xff := req.Header.Get("X-Forwarded-For"); xff != "" {
				parts := strings.Split(xff, ",")
				for i := len(parts) - 1; i >= 0; i-- {
					if e := strings.TrimSpace(parts[i]); e != "" && net.ParseIP(e) != nil {
						return e
					}
				}
			}
		}
	}
	return peer
}

// isPrivateNetworkIP reports whether ip belongs to the cluster-internal
// address space (loopback, RFC1918/ULA, link-local). Pod-direct scrapers and
// in-cluster callers always fall in here; public clients never do.
func isPrivateNetworkIP(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// callerIsInCluster decides whether an operator-only endpoint (/metrics, the
// detailed health bodies) may be served (pentest 2026-12 S2-5, S2-6). It is
// satisfied only by a caller that looks like an in-cluster client (the
// ServiceMonitor, kubelet): the trusted-proxy-resolved client IP is private
// AND, when the peer is not a configured trusted proxy, the request carries no
// forwarding headers (a pod-direct scrape never does; a request relayed by an
// unrecognised proxy does - covering a misconfigured trusted_proxies list
// without re-opening the public scrape surface).
// NOTE: a public ingress that SNATs the client before the gateway defeats this
// heuristic (S2-5 retest), so every endpoint using it is ALSO opt-in and the
// default (off) is the safe production posture.
func (gw *Gateway) callerIsInCluster(r *http.Request) bool {
	if ip := net.ParseIP(rederiveClientIP(r, gw.loadTrustedProxies())); !isPrivateNetworkIP(ip) {
		return false
	}
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	if !isTrustedProxyPeer(peer, gw.loadTrustedProxies()) {
		return r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Real-IP") == ""
	}
	return true
}

// metricsExposeEnabled reports whether /metrics is switched on at all
// (GGID_METRICS_EXPOSE=true). Default off: exposure is an explicit operator
// decision taken only once an in-cluster ServiceMonitor exists.
func (gw *Gateway) metricsExposeEnabled() bool {
	if gw.cfg == nil {
		return false
	}
	gw.mu.RLock()
	defer gw.mu.RUnlock()
	return gw.cfg.MetricsExpose
}

// deepHealthExposeEnabled reports whether the detailed health bodies
// (/healthz/deep, and the per-service detail of /healthz/ready) are switched on
// at all (GGID_DEEP_HEALTH_EXPOSE=true). Default off (external pentest 2026-12
// S2-6): the bodies enumerate every backend the gateway proxies to, which is
// an internal inventory leak when served to the public internet.
func (gw *Gateway) deepHealthExposeEnabled() bool {
	if gw.cfg == nil {
		return false
	}
	gw.mu.RLock()
	defer gw.mu.RUnlock()
	return gw.cfg.DeepHealthExpose
}

// detailedHealthAllowed reports whether the caller may see per-service health
// detail. The aggregated status code is always served (kubelet and external
// load balancers only need it); only the body is withheld otherwise.
func (gw *Gateway) detailedHealthAllowed(r *http.Request) bool {
	return gw.deepHealthExposeEnabled() && gw.callerIsInCluster(r)
}

// isTrustedProxyPeer reports whether the raw peer address is covered by the
// configured trusted_proxies list.
func isTrustedProxyPeer(peer string, trusted []*net.IPNet) bool {
	ip := net.ParseIP(peer)
	if ip == nil {
		return false
	}
	for _, n := range trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

type Gateway struct {
	cfg  *config.Config
	jwks *middleware.JWKSClient
	// (#394 R202 / R204 residue) parsed trust list; atomic because
	// Directors read it on request goroutines OUTSIDE gw.mu while a
	// reload swaps it - a bare slice-header field would be a data race.
	trustedProxies atomic.Pointer[[]*net.IPNet]
	proxies        map[string]*httputil.ReverseProxy
	timeouts       map[string]time.Duration
	healthChecker  *healthcheck.Checker
	// (#718 R75) multiDimLimiter field removed with the dead 5-dim endpoints.
	rateLimiter *middleware.TenantBucketLimiter
	// accessLog is the request log file, opened once however often the handler is built.
	accessLogOnce   sync.Once
	accessLog       *middleware.AccessLog
	postureEngine   *posture.Engine
	postureDropFn   func(ctx context.Context, tenantID, userID string, score int)
	reloadFunc      ReloadFunc
	routeVersion    int64
	stats           *middleware.StatsCollector
	graphql         *middleware.GraphQLResolver
	sessionMgr      *middleware.SessionManager
	sysconfigStore  sysconfig.Store
	internalSecret  []byte
	caeCheck        func(http.Handler) http.Handler
	appRouter       *ProtectedAppRouter
	circuitRegistry *middleware.CircuitRegistry
	apiKeyValidator *middleware.DBAPIKeyValidator
	mu              sync.RWMutex
}

// SetAPIKeyValidator injects the DB-backed API key validator.
func (gw *Gateway) SetAPIKeyValidator(v *middleware.DBAPIKeyValidator) {
	gw.apiKeyValidator = v
}

// SetCAECheck injects the CAE (Continuous Access Evaluation) middleware.
func (gw *Gateway) SetCAECheck(cae func(http.Handler) http.Handler) {
	gw.caeCheck = cae
}

// (#718 R75) SetMultiDimRateLimiter removed: zero callers ever injected
// the limiter - the field stayed nil and every /rate-limits endpoint
// answered 503 forever.

// New creates a new API Gateway handler.
func New(cfg *config.Config, jwks *middleware.JWKSClient) *Gateway {
	// Public paths bypass dynamic RBAC handling (ADR-dynamic-rbac); the
	// static fallback also never gated them.
	middleware.SetRBACExemptPrefixes(publicPaths)

	gw := &Gateway{
		cfg:  cfg,
		jwks: jwks,

		proxies:         make(map[string]*httputil.ReverseProxy),
		timeouts:        make(map[string]time.Duration),
		rateLimiter:     middleware.NewTenantBucketLimiter(middleware.DefaultBucketRateLimitConfig()),
		circuitRegistry: middleware.NewCircuitRegistry(middleware.DefaultCircuitConfig()),
		appRouter:       NewProtectedAppRouter(),
		// (#233 R93) relay signature secret: same GGID_INTERNAL_SECRET the
		// backend services verify with (LoadInternalSecrets honors the
		// current + previous pair for rotation).
		internalSecret: func() []byte {
			cur, _ := pkgmiddleware.LoadInternalSecrets()
			return cur
		}(),
	}
	// (#394 R202 / R204) atomic.Pointer cannot be set in a struct literal.
	gw.trustedProxies.Store(atomicPointerTo(parseTrustedProxies(cfg.TrustedProxies)))
	gw.buildProxies()
	gw.buildHealthChecker()
	// Start background cleanup for rate limiter buckets (10min interval, 30min maxAge).
	gw.rateLimiter.StartCleanup(10*time.Minute, 30*time.Minute)
	return gw
}

// StopRateLimiterCleanup gracefully stops the rate limiter cleanup goroutine.
func (gw *Gateway) StopRateLimiterCleanup() {
	gw.rateLimiter.StopCleanup()
}

// CloseAccessLog releases the request log file at shutdown.
func (gw *Gateway) CloseAccessLog() {
	gw.accessLog.Close()
}

// requestLogFile opens the request log file (GATEWAY_ACCESS_LOG) the first time
// a handler is built. It is nil when no file is configured, or when the file
// could not be opened; then the reason is printed and requests go to stderr only,
// which is what the gateway did before the file existed.
func (gw *Gateway) requestLogFile() *middleware.AccessLog {
	gw.accessLogOnce.Do(func() {
		cfg := middleware.AccessLogConfigFromEnv()
		a, err := middleware.NewAccessLog(cfg)
		if err != nil {
			middleware.GatewayLogger().Error("request log file not opened; requests are logged to stderr only",
				"path", cfg.Path, "error", err)
			return
		}
		if a != nil {
			middleware.GatewayLogger().Info("request log file enabled",
				"path", cfg.Path, "max_size_mb", cfg.MaxSizeMB, "max_age_days", cfg.MaxAgeDays, "compress", cfg.Compress)
		}
		gw.accessLog = a
	})
	return gw.accessLog
}

// SetHealthChecker allows injecting a pre-configured health checker.
func (gw *Gateway) SetHealthChecker(hc *healthcheck.Checker) {
	gw.healthChecker = hc
}

// SetSessionManager allows injecting a session manager for timeout enforcement.
func (gw *Gateway) SetSessionManager(sm *middleware.SessionManager) {
	gw.sessionMgr = sm
}

// SetSysconfigStore injects the system configuration store for hot-reloadable settings.
func (gw *Gateway) SetSysconfigStore(store sysconfig.Store) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.sysconfigStore = store
	if gw.rateLimiter != nil {
		gw.rateLimiter.SetSysconfigStore(store)
	}
	if gw.sessionMgr != nil {
		gw.sessionMgr.SetSysconfigStore(store)
	}
}

// SetTenantPlanResolver injects the tenants.plan resolver (#718 F2 R34).
func (gw *Gateway) SetTenantPlanResolver(pr middleware.TenantPlanResolver) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if gw.rateLimiter != nil {
		gw.rateLimiter.SetTenantPlanResolver(pr)
	}
}

func (gw *Gateway) buildHealthChecker() {
	services := make(map[string]string)
	for prefix, backendURL := range gw.cfg.Routes {
		// Convert route prefix to service name for health check
		name := strings.TrimPrefix(prefix, "/api/v1/")
		if name == "" {
			name = strings.TrimPrefix(prefix, "/")
		}
		// (#361 R171) probe READINESS, not liveness: /healthz on the
		// backends is an unconditional 200 (process alive) while their
		// /readyz pings the DB - probing /healthz made the gateway report
		// ready during DB outages, routing traffic to dead instances.
		services[name] = backendURL + "/readyz"
	}
	gw.healthChecker = healthcheck.NewChecker(services)
}

func (gw *Gateway) buildProxies() {
	for prefix, backendURL := range gw.cfg.Routes {
		parsed, err := url.Parse(backendURL)
		if err != nil {
			slog.Error("invalid backend URL", "backend_url", backendURL, "error", err)
			continue
		}
		proxy := httputil.NewSingleHostReverseProxy(parsed)

		// Optimized connection pooling Transport
		// Per-route timeout configuration
		to := gw.cfg.GetRouteTimeout(prefix)
		proxy.Transport = guardedTransport(to)

		originalDirector := proxy.Director
		proxy.Director = func(req *http.Request) {
			originalDirector(req)
			// Forward resolved identity headers to the backend service
			if requestID, ok := req.Context().Value(middleware.RequestIDKey).(string); ok {
				req.Header.Set("X-Request-ID", requestID)
				// (#170 R68) relayed client traffic carries NO internal
				// signature: the old blanket SignInternalRequest(req,
				// "gateway", ...) made every proxied tenant request pass
				// InternalAuth gates (audit's billing ingest among them).
			}
			// Security: always overwrite X-User-ID — set verified value from JWT,
			// or clear any client-supplied value to prevent spoofing.
			if userID, ok := middleware.UserIDFromRequest(req); ok {
				req.Header.Set("X-User-ID", userID.String())
			} else {
				req.Header.Del("X-User-ID")
			}
			// SECURITY (P0): unconditionally strip ALL client-supplied
			// identity headers before re-deriving them from verified JWT
			// claims. Previously only X-User-ID was cleared — a client
			// could spoof X-Scopes/X-User-Role/X-Is-Admin straight through
			// to backend authorization checks.
			// (#861 R61) the list now lives in spoofable_headers.go, shared
			// with the ZTNA protected-app proxy so the two legs cannot drift
			// again (the ZTNA leg was missing 6 of these headers).
			stripSpoofableIdentityHeaders(req.Header)
			// (#599 R34) provenance header: a client-forged X-Tenant-Verified
			// must never survive to upstreams - the verdict below is set only
			// from the cryptographically-verified context flag.
			// (stripped by the shared list above)
			// Forward JWT scopes so backend services can check admin authorization.
			jwtClaims := middleware.ExtractJWTClaims(req)
			if len(jwtClaims.Scopes) > 0 {
				req.Header.Set("X-Scopes", strings.Join(jwtClaims.Scopes, ","))
				for _, s := range jwtClaims.Scopes {
					sl := strings.ToLower(s)
					// SECURITY: Only standard OAuth scopes grant admin (consistent with rbac.go).
					if sl == "platform:admin" || sl == "tenant:admin" {
						req.Header.Set("X-User-Role", s)
						req.Header.Set("X-Is-Admin", "true")
						break
					}
				}
			}
			// SECURITY (P1): X-Tenant-ID too — only the JWT-derived value may
			// reach backends (same spoofing class as the X-Scopes fix).
			// (#861 R61) now stripped by the shared list above.
			// (#394 R202) capture the gateway-vouched client IP BEFORE the
			// strip block deletes the headers it may legitimately come from.
			clientIP := rederiveClientIP(req, gw.loadTrustedProxies())
			// SECURITY: rate-limiting dimension headers - spoofing prevention
			// (#861 R61) X-Tier/X-API-Key now stripped by the shared list above.
			req.Header.Del("X-Real-IP")
			// SECURITY (R25 P1): strip X-Forwarded-For to prevent IP spoofing.
			req.Header.Del("X-Forwarded-For")
			// SECURITY (#224 R89): strip X-Forwarded-Host/X-Forwarded-Proto -
			// oauth's discovery issuer override trusts them verbatim and the
			// gateway never legitimately sets either, so a client-forged
			// value poisoned the OIDC discovery endpoints' issuer/endpoint
			// URLs per-response.
			req.Header.Del("X-Forwarded-Host")
			req.Header.Del("X-Forwarded-Proto")
			// (#394 R202) strip-then-rederive: re-inject the vouched client
			// IP so downstream auth clientIP() (password-reset cooldown,
			// login/MFA/audit attribution) is per-client, not per-pod.
			req.Header.Set("X-Real-IP", clientIP)
			if tenantID, ok := middleware.TenantIDFromRequest(req); ok {
				req.Header.Set("X-Tenant-ID", tenantID)
				// (#599 R34) mark provenance: 'true' only when the tenant came
				// from a signature-verified JWT / API key; 'false' means the
				// value is an anonymous client hint kept for pre-auth flows
				// (MFA verify). Backends gate state changes on this, not on
				// X-Tenant-ID presence.
				if middleware.TenantVerifiedFromRequest(req) {
					req.Header.Set("X-Tenant-Verified", "true")
				} else {
					req.Header.Set("X-Tenant-Verified", "false")
				}
				// SECURITY: always overwrite client-provided tenant_id query param
				// with the JWT-validated value. Never trust client-supplied tenant_id.
				q := req.URL.Query()
				q.Set("tenant_id", tenantID)
				req.URL.RawQuery = q.Encode()
				// Inject into JSON body for POST/PUT/PATCH requests
				injectTenantIntoBody(req, tenantID, gw.maxBodySize())
			}
			// (#233 R93) sign every RELAYED request with the reserved relay
			// identity, method+path-bound. Unlike the #170 blanket "gateway"
			// signature, InternalAuth REJECTS this identity outright - it can
			// only ever satisfy RelayAuthPathOnly gates on non-/internal/
			// admin surfaces, where it proves the request transited this
			// gateway (JWT-verified, identity headers re-derived) instead of
			// a direct in-cluster port call with forged headers.
			if len(gw.internalSecret) > 0 {
				pkgmiddleware.SignRelayRequest(req, gw.internalSecret)
			}
		}
		proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			// (#48 R21) An oversized body aborted by MaxBytesReader surfaces
			// here as *http.MaxBytesError (raw - net/http unwraps the
			// requestBodyReadError before the handler). Mapping it to 413
			// instead of the generic 502 keeps client retry logic from
			// mistaking a rejected body for a backend outage.
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				slog.Warn("proxy rejected oversized body", "host", parsed.Host, "path", r.URL.Path)
				// (#460 R252) flat envelope -> WriteError family (nested +
				// request_id + X-Request-ID), matching input_validation.go.
				middleware.WriteError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the configured limit")
				return
			}
			slog.Error("proxy error", "host", parsed.Host, "path", r.URL.Path, "error", err)
			middleware.WriteError(w, r, http.StatusBadGateway, "unavailable", "backend service unavailable")
		}
		proxy.ModifyResponse = func(resp *http.Response) error {
			if resp.ContentLength > 0 && resp.Header.Get("Content-Length") == "" {
				resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
			}
			return nil
		}
		gw.proxies[prefix] = proxy
		// Store per-route read timeout for context-based timeout in ServeHTTP
		if to.Read > 0 {
			gw.timeouts[prefix] = to.Read
		}
	}
}

// ServeHTTP routes the request to the appropriate backend service.
func (gw *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// --- Scope-based route guard ---
	// After JWT validation, check if user has required scope for this path.
	if !gw.checkRouteScope(w, r) {
		return // 403 already written
	}

	// --- Liveness probe (Kubernetes: process alive, no backend check) ---
	if r.URL.Path == "/healthz/live" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "alive"})
		return
	}

	// --- Readiness probe (Kubernetes: checks all backends) ---
	// SECURITY (external pentest 2026-12 S2-6): the readiness body carries the
	// full per-service map (every backend route + its URL/latency/error). That
	// is an internal inventory when served to the public internet, so callers
	// that are not demonstrably in-cluster (and without the operator opt-in)
	// get the SAME status code with an aggregate-only body; probes keep working.
	if r.URL.Path == "/healthz/ready" || r.URL.Path == "/readyz" {
		if gw.healthChecker != nil {
			if gw.detailedHealthAllowed(r) {
				gw.healthChecker.ReadyHandler().ServeHTTP(w, r)
			} else {
				gw.healthChecker.SummaryHandler().ServeHTTP(w, r)
			}
		} else {
			// SECURITY: Fail-closed when healthChecker not configured.
			// Don't report Ready without backend checks.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "not ready", "error": "health checker not configured"})
		}
		return
	}

	// --- Deep health check (aggregated from all backends with latency) ---
	// SECURITY (external pentest 2026-12 S2-6): /healthz/deep is NOT a probe -
	// it is an operator diagnostic that enumerates every backend route. It is
	// served only to in-cluster callers with the operator opt-in, and is a
	// plain 404 for everyone else (same posture as /metrics).
	if r.URL.Path == "/healthz/deep" {
		if !gw.detailedHealthAllowed(r) {
			http.NotFound(w, r)
			return
		}
		if gw.healthChecker != nil {
			gw.healthChecker.DeepHandler().ServeHTTP(w, r)
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		}
		return
	}

	// --- Basic health check ---
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}

	// Prometheus metrics
	if r.URL.Path == "/metrics" {
		// SECURITY (external pentest 2026-12 S2-5): the public ingress forwarded
		// /metrics to anonymous callers, exposing the full route inventory
		// (admin/internal paths included), business counters and raw object IDs
		// in un-normalised path labels. Scrapes come from the in-cluster
		// ServiceMonitor (pod-direct, private peer, no forwarding headers).
		// Anything that resolved to a public client IP, or that arrived through
		// an untrusted proxy carrying forwarding headers (misconfigured
		// trusted_proxies), is refused with a plain 404.
		// S2-5 retest (2026-12): the ggid.dev ingress SNATs the client to a
		// node IP before the gateway, so a forwarded PUBLIC request carried a
		// private XFF and passed the caller heuristic. The handler is therefore
		// opt-in (GGID_METRICS_EXPOSE=true); off by default it is a plain 404
		// for everyone, and the heuristic still applies once enabled.
		if !gw.metricsExposeEnabled() || !gw.callerIsInCluster(r) {
			http.NotFound(w, r)
			return
		}
		middleware.MetricsHandler().ServeHTTP(w, r)
		return
	}

	// JWKS endpoint with caching headers (KB-295)
	if r.URL.Path == "/.well-known/jwks.json" {
		// Set Cache-Control for downstream caching (1 hour, stale-while-revalidate 5 min).
		w.Header().Set("Cache-Control", "public, max-age=3600, stale-while-revalidate=300")
		// ETag support for conditional requests.
		if etag := gw.jwks.ETag(); etag != "" {
			if match := r.Header.Get("If-None-Match"); match == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
		}
		gw.jwks.JWKSHandler()(w, r)
		return
	}

	// API documentation (Swagger UI)
	if r.URL.Path == "/docs" || r.URL.Path == "/docs/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(swaggerHTML))
		return
	}

	resolveTenant := func(r *http.Request) string {
		// SECURITY: middleware context (JWT-validated) takes precedence over
		// client-supplied query params to prevent tenant spoofing.
		if tid, ok := middleware.TenantIDFromRequest(r); ok {
			return tid
		}
		// Fallback for unauthenticated pages (login/register): use query param
		// SECURITY: validate as UUID to prevent XSS via template injection.
		if tid := r.URL.Query().Get("tenant_id"); tid != "" {
			if _, err := uuid.Parse(tid); err == nil {
				return tid
			}
			// Not a valid UUID — reject to prevent script injection
			return ""
		}
		// Default fallback (configurable via env, no hardcoded tenant).
		// (#517 R301) canonical name first, legacy names kept as logged fallback
		// so the gateway-documented GGID_DEFAULT_TENANT_ID now reaches backends.
		if tid := ggidhttputil.DefaultTenantIDFromEnv(); tid != "" {
			return tid
		}
		return ""
	}

	// Hosted login page (served by Gateway — any app can redirect here)
	if r.URL.Path == "/login" {
		// CSRF protection for POST to hosted login form
		if r.Method == http.MethodPost {
			if !middleware.ValidateCSRF(r) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":"CSRF token mismatch"}`))
				return
			}
		}
		middleware.SetCSRFCookie(w)
		html := strings.ReplaceAll(hostedLoginHTML, "__TENANT_ID__", resolveTenant(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	// Hosted registration page
	if r.URL.Path == "/register" {
		html := strings.ReplaceAll(hostedRegisterHTML, "__TENANT_ID__", resolveTenant(r))
		html = strings.ReplaceAll(html, "__NEXT__", hostedNextURL(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	// Password reset page
	if r.URL.Path == "/forgot-password" {
		html := strings.ReplaceAll(hostedForgotPasswordHTML, "__TENANT_ID__", resolveTenant(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	// Password reset page — user arrives here via email link with ?token=xxx
	if r.URL.Path == "/reset-password" {
		html := strings.ReplaceAll(hostedResetPasswordHTML, "__TENANT_ID__", resolveTenant(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	// Device code approval page (RFC 8628) — used by CLI and other device flows
	if r.URL.Path == "/device" {
		html := strings.ReplaceAll(hostedDeviceApproveHTML, "__TENANT_ID__", resolveTenant(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}

	// Hosted OAuth authorize: if no user_id in query (no session), show login page.
	// The frontend JS posts credentials to /api/v1/auth/verify, gets user_id,
	// then redirects back to /oauth/authorize?user_id=xxx which proxies to OAuth service.
	if r.URL.Path == "/oauth/authorize" && r.Method == http.MethodGet {
		// Proxy to OAuth service which renders dynamic login page based on
		// client.AuthMethods (password/passkey/sms_otp/email_otp).
		// The OAuth service also handles auth_ticket verification.
		// Only fall through (proxy) — do not serve static HTML here.
	}

	// OpenAPI JSON spec
	if r.URL.Path == "/api-docs" {
		serveOpenAPISpec(w, r)
		return
	}

	// --- Admin API (requires admin scope) ---
	if strings.HasPrefix(r.URL.Path, "/api/v1/admin/") {
		// SECURITY (R226 P0): the admin API previously ran before JWTAuth
		// and relied on ExtractJWTClaims' unsigned JWT parsing, letting a
		// forged token with scope=platform:admin reach admin handlers.
		// Run JWTAuth here so hasAdminScope reads signature-verified
		// context claims only (fail-closed: invalid/missing token → 403).
		if gw.jwks == nil {
			// No verification key configured — fail closed rather than panic.
			middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "admin scope required")
			return
		}
		// (#399 R206) snapshot issuer/audience under the reload lock:
		// bare gw.cfg field reads race handleReloadRoutes' pointer swap
		// (same family as the timeouts fix above; values stay valid
		// across reloads but the race is detectable under -race).
		gw.mu.RLock()
		issuer, audience := gw.cfg.JWTIssuer, gw.cfg.JWTAudience
		gw.mu.RUnlock()
		jwtMW := middleware.JWTAuth(gw.jwks, false, issuer, audience)
		jwtMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gw.hasPlatformAdminScope(r) {
				middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required")
				return
			}
			if r.URL.Path == "/api/v1/admin/routes" && r.Method == http.MethodGet {
				gw.handleAdminRoutes(w, r)
				return
			}
			if r.URL.Path == "/api/v1/admin/stats" && r.Method == http.MethodGet {
				gw.handleAdminStats(w, r)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/toggle") && r.Method == http.MethodPost {
				gw.handleAdminToggleRoute(w, r)
				return
			}
			middleware.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
		})).ServeHTTP(w, r)
		return
	}

	// --- Gateway management API ---
	// (#389 R195 sa-157/sa-158) GET /gateway/routes + /gateway/middleware
	// ran ungated in this pre-auth dispatch: any anonymous caller could dump
	// the full route table (in-cluster backend URLs, per-route timeouts) and
	// the middleware chain description. The R47 (#110) fix below gated only
	// /routes/reload - these two GET siblings now share the exact JWTAuth +
	// platform:admin posture.
	if (r.URL.Path == "/api/v1/gateway/routes" && r.Method == http.MethodGet) ||
		(r.URL.Path == "/api/v1/gateway/middleware" && r.Method == http.MethodGet) ||
		(r.URL.Path == "/api/v1/gateway/stats" && r.Method == http.MethodGet) {
		if gw.jwks == nil {
			middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required")
			return
		}
		// (#399 R206) snapshot issuer/audience under the reload lock:
		// bare gw.cfg field reads race handleReloadRoutes' pointer swap
		// (same family as the timeouts fix above; values stay valid
		// across reloads but the race is detectable under -race).
		gw.mu.RLock()
		issuer, audience := gw.cfg.JWTIssuer, gw.cfg.JWTAudience
		gw.mu.RUnlock()
		jwtMW := middleware.JWTAuth(gw.jwks, false, issuer, audience)
		jwtMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gw.hasPlatformAdminScope(r) {
				middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required")
				return
			}
			if r.URL.Path == "/api/v1/gateway/routes" {
				gw.handleGetRoutes(w, r)
				return
			}
			if r.URL.Path == "/api/v1/gateway/stats" {
				if gw.stats != nil {
					gw.stats.StatsHandler().ServeHTTP(w, r)
				} else {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]string{"status": "stats not configured"})
				}
				return
			}
			middleware.MiddlewareChainHandler().ServeHTTP(w, r)
		})).ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/api/v1/gateway/routes/reload" && r.Method == http.MethodPost {
		// (#110 R47) SECURITY: this dispatch ran before buildAuthChain with
		// no gate (unlike the admin block above) - any unauthenticated
		// caller could force a live route-table reload. Same JWTAuth +
		// platform:admin posture as sibling admin endpoints.
		if gw.jwks == nil {
			middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required")
			return
		}
		// (#399 R206) snapshot issuer/audience under the reload lock:
		// bare gw.cfg field reads race handleReloadRoutes' pointer swap
		// (same family as the timeouts fix above; values stay valid
		// across reloads but the race is detectable under -race).
		gw.mu.RLock()
		issuer, audience := gw.cfg.JWTIssuer, gw.cfg.JWTAudience
		gw.mu.RUnlock()
		jwtMW := middleware.JWTAuth(gw.jwks, false, issuer, audience)
		jwtMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gw.hasPlatformAdminScope(r) {
				middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required")
				return
			}
			gw.handleReloadRoutes(w, r)
		})).ServeHTTP(w, r)
		return
	}
	// Dashboard aggregate stats
	if r.URL.Path == "/api/v1/dashboard/stats" && r.Method == http.MethodGet {
		gw.handleDashboardStats(w, r)
		return
	}
	// Health overview for frontend
	if r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/health/services" {
		if r.Method == http.MethodGet {
			gw.handleHealthOverview(w, r)
			return
		}
	}
	// KB-294: Integration convenience endpoints.
	if r.URL.Path == "/api/v1/system/health" && r.Method == http.MethodGet {
		gw.handleSystemHealth(w, r)
		return
	}
	if r.URL.Path == "/api/v1/system/quickstart" && r.Method == http.MethodPost {
		gw.handleQuickstart(w, r)
		return
	}
	if r.URL.Path == "/api/v1/system/status" && r.Method == http.MethodGet {
		gw.handleSystemStatus(w, r)
		return
	}
	if r.URL.Path == "/api/v1/system/bootstrap" && r.Method == http.MethodPost {
		gw.handleSystemBootstrap(w, r)
		return
	}
	if r.URL.Path == "/api/v1/webhooks/events/catalog" && r.Method == http.MethodGet {
		gw.handleWebhookCatalog(w, r)
		return
	}
	// Tenant list/create handled by identity service via proxy route /api/v1/tenants
	if strings.HasPrefix(r.URL.Path, "/api/v1/tenants/") && !strings.HasPrefix(r.URL.Path, "/api/v1/tenants/resolve") && (r.Method == http.MethodGet || r.Method == http.MethodDelete) {
		// (#67 R32) Hand-routed rewrites previously invoked the proxy with
		// the raw request context, bypassing the per-route timeout and the
		// circuit breaker that the canonical proxy path applies.
		if proxy, prefix := gw.matchBackend("/api/v1/identity/tenants/"); proxy != nil {
			r2 := r.Clone(r.Context())
			r2.URL.Path = r.URL.Path
			gw.serveProxiedWithGuards(w, r2, prefix, proxy)
			return
		}
		gw.handleTenantDetail(w, r)
		return
	}
	// (#718 R75) the 5-dimensional rate-limit endpoints (GET/PUT
	// /api/v1/gateway/rate-limits*) were removed: the limiter was never
	// injected (SetMultiDimRateLimiter had zero callers) and had no
	// enforcement entry - the dashboard managed a limiter that never ran.
	// Device posture endpoints.
	if r.URL.Path == "/api/v1/devices/posture/evaluate" && r.Method == http.MethodPost {
		gw.handlePostureEvaluate(w, r)
		return
	}
	if r.URL.Path == "/api/v1/devices/posture/policies" && r.Method == http.MethodGet {
		gw.handlePostureGetPolicy(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/devices/posture/policies/") && r.Method == http.MethodPut {
		// SECURITY (#466 R260 P1): rewriting the tenant device compliance
		// policy is admin-only - the handler's tenant-context check alone let
		// ANY authenticated tenant user lower thresholds / drop block actions.
		// Same stance as the R227 rate-limits gate.
		if !gw.hasAdminScope(r) {
			middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "admin scope required")
			return
		}
		gw.handlePostureUpdatePolicy(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/devices/posture/") && r.Method == http.MethodGet {
		gw.handlePostureGet(w, r)
		return
	}
	if r.URL.Path == "/graphql" && r.Method == http.MethodPost {
		if gw.graphql != nil {
			gw.graphql.GraphQLHandler().ServeHTTP(w, r)
		} else {
			middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "GraphQL not configured")
		}
		return
	}

	// OpenAPI spec + Swagger UI.
	if r.URL.Path == "/swagger.json" && r.Method == http.MethodGet {
		middleware.OpenAPISpecHandler().ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/docs" && r.Method == http.MethodGet {
		middleware.SwaggerUIHandler().ServeHTTP(w, r)
		return
	}

	// Provisioning requests are proxied to the ggid-operator API server
	// (registered in cfg.Routes as /api/v1/provisioning). No stub fallback:
	// if the operator is unreachable the proxy returns 502, which is more
	// honest than fake empty data.

	// --- ZTNA Access Broker: /app/{slug}/* dynamic routing ---
	if gw.appRouter != nil {
		if gw.appRouter.HandleRequest(w, r) {
			return
		}
	}

	// Find matching backend by longest prefix
	backend, prefix := gw.matchBackend(r.URL.Path)
	if backend == nil {
		middleware.WriteError(w, r, http.StatusNotFound, "not_found", "no route for this path")
		return
	}

	// Path rewriting: map frontend API paths to backend service paths
	// Frontend calls /api/v1/mfa/status but auth service expects /api/v1/auth/mfa/status
	if prefix == "/api/v1/mfa" || prefix == "/api/v1/tokens" || prefix == "/api/v1/login-security" ||
		prefix == "/api/v1/password-history" || prefix == "/api/v1/delegation" ||
		prefix == "/api/v1/account-linking" || prefix == "/api/v1/consent" ||
		// (#281 R113) notifications now routes to identity - the auth
		// rewrite broke both /log and /rules subpaths (404).
		prefix == "/api/v1/introspection" ||
		prefix == "/api/v1/device-bindings" ||
		prefix == "/api/v1/api-keys" || prefix == "/api/v1/access-keys" ||
		prefix == "/api/v1/sessions" {
		// Rewrite /api/v1/<feature>/... -> /api/v1/auth/<feature>/...
		r.URL.Path = strings.Replace(r.URL.Path, "/api/v1/"+strings.TrimPrefix(prefix, "/api/v1/")+"/", "/api/v1/auth/"+strings.TrimPrefix(prefix, "/api/v1/")+"/", 1)
		r.URL.Path = strings.Replace(r.URL.Path, "/api/v1/"+strings.TrimPrefix(prefix, "/api/v1/"), "/api/v1/auth/"+strings.TrimPrefix(prefix, "/api/v1/"), 1)
	}

	// Identity rewrites: /api/v1/<feature>/... -> /api/v1/identity/<feature>/...
	if prefix == "/api/v1/dashboard" || prefix == "/api/v1/groups" || prefix == "/api/v1/flows" {
		r.URL.Path = strings.Replace(r.URL.Path, "/api/v1/"+strings.TrimPrefix(prefix, "/api/v1/"), "/api/v1/identity/"+strings.TrimPrefix(prefix, "/api/v1/"), 1)
	}

	// Audit rewrites: /api/v1/<feature>/... -> /api/v1/audit/<feature>/...
	if prefix == "/api/v1/access-reviews" || prefix == "/api/v1/activity" || prefix == "/api/v1/exports" {
		r.URL.Path = strings.Replace(r.URL.Path, "/api/v1/"+strings.TrimPrefix(prefix, "/api/v1/"), "/api/v1/audit/"+strings.TrimPrefix(prefix, "/api/v1/"), 1)
	}

	// (#950 R56) MCP strip rewrite: the mcp service mux registers /mcp and
	// /mcp/audit (NOT /api/v1/mcp), so the un-rewritten forward was a
	// guaranteed 404 - the gateway route existed but was dead, and the
	// only working MCP path was the protocol-advertised direct connection
	// to mcp:9060, bypassing this entire middleware chain. Rewrite
	// /api/v1/mcp/... -> /mcp/...
	if prefix == "/api/v1/mcp" {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v1")
	}

	// (#399 R206) snapshot the timeout under the reload lock: this bare
	// read raced handleReloadRoutes' map swap - concurrent map read is a
	// runtime FATAL that kills the whole gateway. serveProxiedWithGuards
	// (#245 R97) fixed the same race on its path; the canonical dispatch
	// path was missed.
	gw.mu.RLock()
	to, ok := gw.timeouts[prefix]
	gw.mu.RUnlock()
	if ok && to > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), to)
		defer cancel()
		r = r.WithContext(ctx)
	}
	// Wrap with circuit breaker: fail-fast 503 if backend is down
	h := middleware.CircuitMiddleware(prefix, gw.circuitRegistry, backend)
	// If this is an API key deletion, intercept the response to invalidate
	// the gateway's API key cache so revoked keys are rejected immediately.
	if gw.apiKeyValidator != nil && r.Method == http.MethodDelete &&
		(strings.Contains(r.URL.Path, "/api-keys/") || strings.Contains(r.URL.Path, "/access-keys/")) {
		h = middleware.APIKeyCacheInvalidator(gw.apiKeyValidator)(h)
	}
	h.ServeHTTP(w, r)
}

// serveProxiedWithGuards applies the per-route timeout and the circuit
// breaker to a hand-routed proxy invocation (#67 R32), mirroring the
// canonical proxy path's guards (see the matchBackend dispatch above).
func (gw *Gateway) serveProxiedWithGuards(w http.ResponseWriter, r *http.Request, prefix string, backend http.Handler) {
	// (#245 R97) snapshot the timeout under the reload lock: reading
	// gw.timeouts bare races handleReloadRoutes' map swap (concurrent map
	// read is a runtime FATAL). matchBackend below already RLocks - mirror it.
	gw.mu.RLock()
	to, ok := gw.timeouts[prefix]
	gw.mu.RUnlock()
	if ok && to > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), to)
		defer cancel()
		r = r.WithContext(ctx)
	}
	middleware.CircuitMiddleware(prefix, gw.circuitRegistry, backend).ServeHTTP(w, r)
}

// matchBackend returns the proxy and its prefix for the given path.
func (gw *Gateway) matchBackend(path string) (*httputil.ReverseProxy, string) {
	gw.mu.RLock()
	defer gw.mu.RUnlock()

	var bestMatch string
	for prefix := range gw.proxies {
		if strings.HasPrefix(path, prefix) {
			if len(prefix) > len(bestMatch) {
				bestMatch = prefix
			}
		}
	}
	if bestMatch == "" {
		return nil, ""
	}
	return gw.proxies[bestMatch], bestMatch
}

// Handler returns an http.Handler with all middleware applied in the correct order.
// Public paths (login, register, healthz, .well-known) skip JWT verification.
// All other paths require a valid JWT Bearer token.
func (gw *Gateway) Handler() http.Handler {
	// Inner handler: JWT enforcement + gateway routing
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// (#11/#17) SECURITY: cap the buffered body before ReadAll. Uses the
		// CONFIGURED limit (GATEWAY_MAX_BODY_SIZE_BYTES / max_body_size yaml,
		// default 10MB) - the previous hardcoded 10<<20 silently clamped any
		// configured raise, deadening the knob.
		r.Body = http.MaxBytesReader(w, r.Body, gw.maxBodySize())
		// Check if this is a public path
		isPublic := false
		// (#164 R66) exact-or-tree matching: single-path public entries are
		// matched EXACTLY and tree entries must end in '/'. The old bare
		// strings.HasPrefix matched management subpaths of the RFC-defined
		// oauth endpoints (/api/v1/oauth/jwks/rotate, /introspect/batch,
		// /token-events/stream, /device/approve...) and skipped JWT auth for
		// them - anonymous key rotation and a token oracle.
		if publicExactPaths[r.URL.Path] {
			isPublic = true
		} else {
			for _, pp := range publicPaths {
				if !strings.HasSuffix(pp, "/") {
					// defensive: single-path entries must live in the exact set
					continue
				}
				if strings.HasPrefix(r.URL.Path, pp) {
					isPublic = true
					break
				}
			}
		}
		// Health check and JWKS are always public
		if r.URL.Path == "/healthz" || r.URL.Path == "/healthz/live" || r.URL.Path == "/healthz/ready" || r.URL.Path == "/readyz" || r.URL.Path == "/healthz/deep" || r.URL.Path == "/.well-known/jwks.json" || r.URL.Path == "/metrics" {
			isPublic = true
		}

		// Build the auth middleware chain. Public paths use JWTAuth(required=false);
		// protected paths use JWTAuth(required=true). The rest of the chain is identical.
		jwtRequired := !isPublic
		gw.buildAuthChain(jwtRequired).ServeHTTP(w, r)
	})

	// Apply outer middleware: PanicRecovery → RequestID → SecurityHeaders → CORS → RateLimit → StructuredLogging → BotDetect → TenantResolver → Timeout → MaxBodySize → RouteBodySize → InputValidation → Metering → inner
	// RequestID must be first (after recovery) so all downstream middleware have request_id in logs.
	logger := middleware.NewStructuredLogger("ggid-gateway")
	// The request log file keeps every request for the retention period.
	logger.AttachAccessLog(gw.requestLogFile())
	// (#162 R65) body-related middleware order: InputValidation used to be
	// OUTERMOST, fully buffering up to 10MB pre-auth BEFORE RouteBodySize
	// (1KB/2KB route limits) and MaxBodySize enforced - the configured tight
	// limits only engaged after the amplification window. Now the limits
	// wrap OUTSIDE so InputValidation reads a body already bounded by them.
	handler := middleware.InputValidationMiddleware(inner)
	handler = middleware.RouteBodySizeMiddleware(middleware.NewRouteBodySizeConfig())(handler)
	handler = middleware.MaxBodySize(gw.maxBodySize())(handler)
	// (#162 R65) keep the validator's internal read cap in sync with the
	// configured global limit (it was hardcoded 10MB while everything else
	// followed gw.maxBodySize() - SetInputValidationConfig had zero callers).
	if vcfg := middleware.GetInputValidationConfig(); vcfg.MaxBodySize != gw.maxBodySize() {
		vcfg.MaxBodySize = gw.maxBodySize()
		middleware.SetInputValidationConfig(vcfg)
	}
	handler = middleware.TimeoutMiddleware(middleware.DefaultTimeoutConfig())(handler)
	handler = middleware.TenantResolver(gw.cfg.DomainSuffix)(handler)
	handler = middleware.BotDetect(handler)
	handler = middleware.ContentTypeValidator(handler)
	// (#347 R162) APIMetering moved INSIDE buildAuthChain (after JWTAuth):
	// out here it ran pre-auth and keyed every record (401s included) off
	// the client-forgeable X-Tenant-ID header.
	handler = middleware.Gzip(handler)
	handler = middleware.CORS(handler)
	// SECURITY: RateLimiter must be outside CORS so OPTIONS preflight
	// requests are also counted. Previously CORS was outside RateLimiter,
	// allowing unlimited OPTIONS-based DoS.
	handler = gw.rateLimiter.Middleware(handler)
	handler = middleware.HostValidation(gw.hostValidationConfig())(handler)
	// (#562 R321) RequestLogger moved OUTSIDE HostValidation/RateLimiter
	// (used to sit between ContentTypeValidator and Gzip, i.e. INSIDE the
	// reject layers in execution order): every 400/403 HostValidation and
	// 429 RateLimiter short-circuit bypassed the access logger - host
	// access-control violations and rate-limit blocks were invisible
	// server-side (no access-log, no metrics). Execution order is now
	// SecurityHeaders -> RequestLogger -> HostValidation -> RateLimiter.
	// Shutdown: return 503 during graceful drain so k8s/load balancer
	// stops sending traffic before the process exits.
	// (#474 R265) wrapped BEFORE RequestID/PanicRecovery so the drain 503
	// carries an X-Request-ID and is panic-protected too (it was previously
	// the only short-circuit outside RequestID - untraceable + unprotected).
	// (#679 R62) applied FIRST here (innermost of this group) so execution
	// order is RequestLogger -> SecurityHeaders -> Shutdown: the drain 503
	// now flows back through the access logger (visible server-side, #562
	// rationale extended to drain) and carries security headers (HSTS).
	handler = shutdown.HealthCheckMiddleware(handler)
	handler = middleware.RequestLogger(logger)(handler)
	handler = middleware.SecurityHeadersConfigurable(middleware.DefaultSecurityHeadersConfig())(handler)
	// SECURITY: RequestID must be outermost so PanicRecovery has request_id
	// available when logging panics. Execution order: RequestID → PanicRecovery → ...
	handler = middleware.PanicRecovery(logger)(handler)
	// (#988 R69) RED metrics were dead-wired: MetricsMiddleware is the sole
	// writer of ggid_http_requests_total/ggid_http_duration_seconds and had
	// ZERO production references — /metrics only ever exposed go_* runtime
	// gauges while every ggid_* business series stayed empty and every
	// business alert rule evaluated on an empty set. Mounted between RequestID
	// and PanicRecovery in execution order (built here after PanicRecovery,
	// before RequestID) so 429/403/503-drain AND recovered 500s are all
	// counted; it self-excludes /metrics (middleware/metrics.go).
	handler = middleware.MetricsMiddleware(handler)
	handler = middleware.RequestID(handler)

	return handler
}

// buildAuthChain constructs the authentication middleware chain for a request.
// jwtRequired controls whether JWTAuth rejects missing tokens (protected paths)
// or passes through (public paths). JWTAuth itself accepts client-audience
// access tokens (aud = OAuth client_id) on every route; RequireAdminScope and
// the dynamic RBAC resolver decide what an authenticated caller may do. All
// other middleware layers are identical.
func (gw *Gateway) buildAuthChain(jwtRequired bool) http.Handler {
	// (#399 R206 sa-11 follow-up) the 4th per-request jwtMW build: snapshot
	// issuer/audience under the reload lock like the three in Handler()
	// (bare gw.cfg field reads race handleReloadRoutes' pointer swap).
	gw.mu.RLock()
	issuer, audience := gw.cfg.JWTIssuer, gw.cfg.JWTAudience
	gw.mu.RUnlock()
	jwtMW := middleware.JWTAuth(gw.jwks, jwtRequired, issuer, audience)
	h := middleware.RequireAdminScope(gw)
	h = middleware.CheckConsent(gw.cfg.DatabaseURL)(h)
	if gw.caeCheck != nil {
		h = gw.caeCheck(h)
	}
	// (#123 R51) stage-2 rate limiting: keyed by VERIFIED tenant+user
	// claims. Wrap BEFORE jwtMW so it runs INSIDE (after) JWTAuth - wrapped
	// after jwtMW it would execute before JWTAuth sets TenantIDKey and be a
	// no-op for all JWT traffic (sa-114 residual).
	h = gw.rateLimiter.TenantMiddleware(h)
	// (#347 R162) API metering runs INSIDE (after) JWTAuth so usage records
	// key off the VERIFIED tenant claim (TenantIDKey) instead of the raw
	// client X-Tenant-ID header. Wrapped BEFORE jwtMW per the same
	// wrap-order rule as TenantMiddleware above (R51 sa-114 residual).
	if gw.cfg.DatabaseURL != "" {
		h = middleware.APIMetering(gw.cfg.DatabaseURL, middleware.DefaultMeteringConfig())(h)
	}
	// (#670 R58/#1007 R80) HONEST STATE: session timeout enforcement is NOT
	// wired. SetSessionManager has zero production callers (main.go never
	// constructs a SessionManager), so gw.sessionMgr is always nil and the
	// branch below never runs - the R58 comment previously claimed a live
	// mount that did not exist. Wiring requires the data foundation first:
	// (1) login must persist ggid:session:{sid}/activity/created keys (all
	// three key families currently have zero writers - the only writes live
	// in dead code), (2) JWTAuth must seed SessionIDKey from verified claims
	// (zero seeders today). Mounting SessionManager.Middleware before that
	// would 401 every client presenting an X-Session-ID header (redis.Nil on
	// a key nobody writes), and SessionTimeoutMiddleware only reads the
	// always-empty context key, so it would idle-pass forever.
	authNext := h
	if gw.sessionMgr != nil {
		authNext = gw.sessionMgr.Middleware(
			gw.sessionMgr.SessionTimeoutMiddleware(middleware.DefaultSessionTimeoutConfig())(authNext),
		)
	}
	h = jwtMW(authNext)
	if gw.apiKeyValidator != nil {
		h = middleware.WithDBAPIKeyAuth(gw.apiKeyValidator)(h)
	}
	return h
}

// maxBodySize returns the configured maximum request body size.

// AdminOnlyPaths are paths that require tenant:admin or platform:admin scope.
// Exported so middleware package can check if a path is admin-only.
var AdminOnlyPaths = []string{
	"/api/v1/users", "/api/v1/roles", "/api/v1/audit",
	"/api/v1/policies", "/api/v1/policy/", "/api/v1/sod", "/api/v1/webhooks", "/api/v1/oauth/clients",
	"/api/v1/settings/", "/api/v1/admin/", "/api/v1/identity/dashboard",
	// (#9) "/api/v1/tenants" removed from AdminOnlyPaths: the wired fallback
	// handler + rbac platformOnlyPaths both gate on platform:admin; requiring
	// tenant:admin here made the endpoint demand BOTH scopes in one token.
	"/api/v1/impersonate", "/api/v1/auth/impersonate",
	"/api/v1/api-keys", "/api/v1/access-keys",
	"/api/v1/admin/secrets", "/api/v1/auth/credentials/rotation", // (#35) real rotation routes (old key-rotation/backup entries were dead)
	// Admin-level management endpoints (self-service MFA setup/verify are in publicPaths)
	"/api/v1/auth/mfa/factors",          // MFA factor configuration (admin)
	"/api/v1/auth/mfa/admin/",           // Admin MFA management for other users
	"/api/v1/auth/credentials/",         // Credential vault (admin access)
	"/api/v1/auth/credential-stuffing/", // Credential stuffing config (admin)
	"/api/v1/mdm/devices",               // MDM device management
	"/api/v1/identity/devices/",         // Device posture management
	"/api/v1/auth/saml/config",          // #387 R193: SAML trust config read/write admin-only
	"/api/v1/identity/vc",               // #388 R193: VC mint/revoke is a platform signing primitive
	// Paths rewritten to /api/v1/audit/* before proxying — RBAC runs first.
	"/api/v1/access-reviews", // → /api/v1/audit/access-reviews
	"/api/v1/activity",       // → /api/v1/audit/activity
	"/api/v1/exports",        // → /api/v1/audit/exports
	// (#131 R54) dashboard-stats original path: publicPaths exemption +
	// post-rewrite admin classification left ANY authenticated user able
	// to read tenant-wide admin aggregates.
	"/api/v1/dashboard", // → /api/v1/identity/dashboard/stats
	// Bare OAuth management endpoints (no /api/v1 prefix in proxy route)
	"/oauth/clients",
}

// (#16) platform-only enforcement reuses middleware.IsPlatformOnlyPath -
// this file previously declared its own divergent platformOnlyPaths copy
// (missing /admin/secrets etc. while the middleware copy missed org paths).
// checkRouteScope verifies the user has the required scope for the request path.
// Returns true if access is allowed, false if 403 was written.
func (gw *Gateway) checkRouteScope(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path

	// Get scopes from JWT claims
	claims := middleware.ExtractJWTClaims(r)
	// If there's no JWT subject at all, let auth middleware handle (401).
	// But if there IS a JWT (subject present) with empty roles/scope, the
	// user is authenticated but has no admin privileges — must still go
	// through RBAC checks below. Only completely anonymous requests skip.
	if claims.Subject == "" {
		return true // no JWT — let auth middleware handle
	}

	// Admin indicators may arrive as legacy scope strings (auth-service JWT)
	// or as role names/keys in the roles claim (OAuth-issued JWT, OAuth 2.1
	// style where scope = openid/profile/email only). Check both so either
	// token style grants admin routes.
	//
	// Security: role names and loose scope strings are forgeable by tenant
	// admins (they can create a role named "Administrator" in their own
	// tenant). Platform-level grants therefore only apply when the token
	// belongs to the platform tenant; tenant-level grants apply within the
	// caller's own tenant, where tenant admins are already sovereign.
	// Dynamic: detect platform tenant by checking if JWT has platform:admin
	// scope or Administrator role. We accept the display name "Administrator"
	// because that's what the DB roles.name column stores (JWT roles claim
	// uses display names). The tenant boundary enforcement in JWTAuth
	// prevents cross-tenant privilege escalation.
	isPlatformTenant := false
	for _, sc := range claims.Scopes {
		if sc == "platform:admin" {
			isPlatformTenant = true
			break
		}
	}
	if !isPlatformTenant {
		// SECURITY: Do NOT check roles claim for platform:admin. Tenant admins
		// can create roles with arbitrary names including "platform:admin",
		// which would grant platform access. Platform status comes ONLY from
		// the scopes claim (set by oauth service, not forgeable by tenant admins).
	}

	hasPlatform := false
	hasTenant := false
	// SECURITY: Only check scopes for platform:admin, not roles.
	// Roles are tenant-controlled and can be forged.
	for _, sc := range claims.Scopes {
		scl := strings.ToLower(sc)
		if scl == "platform:admin" {
			if isPlatformTenant {
				hasPlatform = true
			}
			// Platform admin does NOT auto-inherit tenant admin.
			// Tenant access requires explicit tenant:admin role.
		}
		if scl == "tenant:admin" {
			hasTenant = true
		}
	}

	// Check platform-only paths (#16: shared list in middleware)
	if middleware.IsPlatformOnlyPath(path) && !hasPlatform {
		writeGatewayJSONError(w, r, http.StatusForbidden, "platform admin access required")
		return false
	}

	// (#171 R68) single-source the admin gate: this loop used to be a THIRD
	// hand-kept copy (AdminOnlyPaths) with UNANCHORED HasPrefix - the same
	// copy-drift class the R66 publicPaths fix closed. Anchored matching now
	// comes from middleware.IsAdminEndpoint (defaultAdminPrefixes);
	// AdminOnlyPaths above is retained only for the regression-membership
	// tests.
	if middleware.IsAdminEndpoint(path) && !hasTenant {
		// Platform-ONLY paths are governed by the platform gate above; a
		// platform:admin must not additionally hold tenant:admin for them
		// (tenant-level admin paths below still require tenant:admin -
		// platform does not auto-inherit tenant scope).
		if hasPlatform && middleware.IsPlatformOnlyPath(path) {
			return true
		}
		// Allow whitelisted self-service paths (exact match only)
		if middleware.SelfServicePaths[path] {
			return true
		}
		// Allow /api/v1/tenants/resolve (public lookup) - exact match
		// only (R186 whitelistMatch family): bare HasPrefix also treated
		// /tenants/resolveX and /tenants/resolve/<sub> as public.
		if path == "/api/v1/tenants/resolve" {
			return true
		}
		// (#980 R66) removed a dead "permission-key bypass": the condition
		// required !IsAdminEndpoint(path) inside a block entered only when
		// IsAdminEndpoint(path) — never satisfiable. The real fine-grained
		// permission gate lives in RequireAdminScope (middleware rbac.go),
		// which keeps admin endpoints behind admin scope regardless of
		// permissions.
		writeGatewayJSONError(w, r, http.StatusForbidden, "admin access required")
		return false
	}

	return true
}

// maxBodySize returns the configured maximum request body size.
// Defaults to 10 MiB; override via GATEWAY_MAX_BODY_SIZE_BYTES env var.
func (gw *Gateway) maxBodySize() int64 {
	const defaultMax = 10 * 1024 * 1024
	// (#245 R97) snapshot cfg under the reload lock - bare gw.cfg read races
	// handleReloadRoutes' swap.
	gw.mu.RLock()
	cfg := gw.cfg
	gw.mu.RUnlock()
	if cfg != nil && cfg.MaxBodySize > 0 {
		return cfg.MaxBodySize
	}
	if v := os.Getenv("GATEWAY_MAX_BODY_SIZE_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return defaultMax
}

// hostValidationConfig returns the Host header validation config.
// Allowed hosts can be set via GATEWAY_ALLOWED_HOSTS (comma-separated).
// Empty allowlist disables validation (allow all), which is the safe default for development.
func (gw *Gateway) hostValidationConfig() middleware.HostValidationConfig {
	cfg := middleware.HostValidationConfig{}
	if gw.cfg != nil && len(gw.cfg.AllowedHosts) > 0 {
		cfg.AllowedHosts = gw.cfg.AllowedHosts
		return cfg
	}
	if v := os.Getenv("GATEWAY_ALLOWED_HOSTS"); v != "" {
		cfg.AllowedHosts = strings.Split(v, ",")
		for i := range cfg.AllowedHosts {
			cfg.AllowedHosts[i] = strings.TrimSpace(cfg.AllowedHosts[i])
		}
	}
	return cfg
}

// injectTenantIntoBody injects tenant_id into the JSON body of POST/PUT/PATCH requests.
// It only modifies flat JSON objects and preserves the original body if it's not JSON
// or already contains a tenant_id field.
// Defense-in-depth (#11): caps its own buffering at 10MB on top of the
// server-wide MaxBytesReader wired in Handler().
func injectTenantIntoBody(req *http.Request, tenantID string, limit int64) {
	if req.Body == nil || tenantID == "" {
		return
	}
	// Only modify JSON bodies for write methods
	if req.Method != http.MethodPost && req.Method != http.MethodPut && req.Method != http.MethodPatch {
		return
	}
	ct := req.Header.Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		return
	}

	// (#11) SECURITY: cap the buffered body before ReadAll. Without this a
	// client streaming a multi-GB JSON body to any proxied write endpoint
	// exhausts gateway memory (server deliberately omits ReadTimeout for
	// HTTP/2, and BodyLimit middleware was never wired anywhere).
	// (#47 R20) The cap is the CALLER's configured gw.maxBodySize() - a
	// hardcoded 10<<20 silently destroyed (closed without restore) any
	// proxied write body in (10MB, configured limit] the moment an operator
	// raised GATEWAY_MAX_BODY_SIZE_BYTES, deadening the knob for proxied
	// writes. With the cap tied to the same knob the server-wide
	// MaxBytesReader enforces, the overflow branch below is genuinely
	// unreachable in-chain (kept as defense-in-depth for out-of-chain use).
	maxProxyBody := limit
	bodyBytes, err := io.ReadAll(io.LimitReader(req.Body, maxProxyBody+1))
	req.Body.Close()
	if err != nil {
		return // unreadable body: let downstream surface the error
	}
	if int64(len(bodyBytes)) > maxProxyBody {
		// Unreachable when the server-wide MaxBytesReader is wired; kept as
		// defense-in-depth so this helper can never buffer unbounded memory
		// even if called outside the gateway chain.
		return
	}
	// Restore body if anything fails
	restore := func() {
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	var bodyMap map[string]any
	if json.Unmarshal(bodyBytes, &bodyMap) != nil {
		restore()
		return
	}
	// SECURITY (R26 P1): Always overwrite client-provided tenant_id with
	// the JWT-validated value. Previously skipped injection if tenant_id
	// was already present in the body — a client could send a different
	// tenant_id to bypass JWT-validated tenant isolation.
	bodyMap["tenant_id"] = tenantID
	newBody, err := json.Marshal(bodyMap)
	if err != nil {
		restore()
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(newBody))
	req.ContentLength = int64(len(newBody))
	req.Header.Set("Content-Length", strconv.Itoa(len(newBody)))
}

// PrintRoutes logs the configured routes at startup.
func (gw *Gateway) PrintRoutes() {
	slog.Info("API Gateway routes:")
	for prefix, backend := range gw.cfg.Routes {
		slog.Info("route", "prefix", prefix, "backend", backend)
	}
	slog.Info("route", "prefix", "/docs", "backend", "Swagger UI")
	slog.Info("route", "prefix", "/api-docs", "backend", "OpenAPI JSON spec")
}

// --- Gateway Admin API ---

// RouteInfo describes a single route in the gateway.
type RouteInfo struct {
	Prefix      string `json:"prefix"`
	Backend     string `json:"backend"`
	HasTimeout  bool   `json:"has_timeout"`
	ReadTimeout string `json:"read_timeout,omitempty"`
}

// RoutesResponse is the response for GET /api/v1/gateway/routes.
type RoutesResponse struct {
	Routes  []RouteInfo `json:"routes"`
	Version int64       `json:"version"`
}

// ReloadResponse is the response for POST /api/v1/gateway/routes/reload.
type ReloadResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Version int64  `json:"version"`
}

// ReloadFunc is a callback to reload the configuration at runtime.
// If nil, reload returns an error.
type ReloadFunc func() (*config.Config, error)

// handleGetRoutes returns the current route table as JSON.
func (gw *Gateway) handleGetRoutes(w http.ResponseWriter, _ *http.Request) {
	// (#714 R74 sa-40 F1) build the payload under RLock, Encode outside -
	// a stalled admin client used to block inside Encode while holding
	// RLock, starving gw.mu writers (reload/toggle/SetSysconfigStore) -
	// same writer-starvation family as #693/#690.
	gw.mu.RLock()
	routes := make([]RouteInfo, 0, len(gw.cfg.Routes))
	for prefix, backend := range gw.cfg.Routes {
		ri := RouteInfo{
			Prefix:  prefix,
			Backend: backend,
		}
		if to, ok := gw.timeouts[prefix]; ok && to > 0 {
			ri.HasTimeout = true
			ri.ReadTimeout = to.String()
		}
		routes = append(routes, ri)
	}
	version := gw.routeVersion
	gw.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RoutesResponse{
		Routes:  routes,
		Version: version,
	})
}

// handleReloadRoutes triggers a route reload from the config source.
func (gw *Gateway) handleReloadRoutes(w http.ResponseWriter, _ *http.Request) {
	if gw.reloadFunc == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(ReloadResponse{
			Status:  "error",
			Message: "reload not configured",
		})
		return
	}

	newCfg, err := gw.reloadFunc()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(ReloadResponse{
			Status:  "error",
			Message: "route reload failed",
		})
		return
	}

	gw.mu.Lock()
	gw.cfg = newCfg
	// (#394 residue, R204) rebuild the parsed trust list so a reload picks
	// up trusted_proxies changes instead of requiring a restart (same
	// lock discipline as the rest of the swap; Directors read the field
	// under RLock-protected request paths).
	gw.trustedProxies.Store(atomicPointerTo(parseTrustedProxies(newCfg.TrustedProxies)))
	gw.proxies = make(map[string]*httputil.ReverseProxy)
	gw.timeouts = make(map[string]time.Duration)
	gw.buildProxiesLocked()
	gw.buildHealthChecker()
	gw.routeVersion++
	gw.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ReloadResponse{
		Status:  "ok",
		Message: "routes reloaded",
		Version: gw.routeVersion,
	})
}

// SetReloadFunc sets the callback used by the reload endpoint.
func (gw *Gateway) SetReloadFunc(fn ReloadFunc) {
	gw.reloadFunc = fn
}

// --- Admin API Handlers ---

// AdminRouteInfo describes a route for the admin API, including enabled state.
type AdminRouteInfo struct {
	Prefix  string `json:"prefix"`
	Backend string `json:"backend"`
	Enabled bool   `json:"enabled"`
	Timeout string `json:"timeout,omitempty"`
}

// AdminStatsResponse holds per-backend statistics.
type AdminStatsResponse struct {
	Backends map[string]*BackendStats `json:"backends"`
}

// BackendStats holds statistics for a single backend.
type BackendStats struct {
	RequestCount int64   `json:"request_count"`
	ErrorCount   int64   `json:"error_count"`
	ErrorRate    float64 `json:"error_rate"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
	P99LatencyMs float64 `json:"p99_latency_ms"`
}

// handleAdminRoutes returns all route configurations with enabled state.
// hasAdminScope checks if the request has admin scope in JWT claims.
// (#463 R260) delegates to the middleware canonical helper - this 4th
// hand-rolled copy had drifted case-sensitive while the helpers normalize.
func (gw *Gateway) hasAdminScope(r *http.Request) bool {
	return middleware.HasAdminScope(middleware.ExtractJWTClaims(r).Scopes)
}

// hasPlatformAdminScope checks for platform:admin only - used for operations
// that affect the entire platform (route toggling, system config) where
// tenant:admin must not have access.
func (gw *Gateway) hasPlatformAdminScope(r *http.Request) bool {
	return middleware.HasPlatformAdminScope(middleware.ExtractJWTClaims(r).Scopes)
}

func (gw *Gateway) handleAdminRoutes(w http.ResponseWriter, _ *http.Request) {
	// (#714 R74 sa-40 F1) snapshot under RLock, Encode outside (values are
	// plain strings/bools - no pointers into guarded state).
	gw.mu.RLock()
	routes := make([]AdminRouteInfo, 0, len(gw.cfg.Routes))
	for prefix, backend := range gw.cfg.Routes {
		ri := AdminRouteInfo{
			Prefix:  prefix,
			Backend: backend,
			Enabled: true,
		}
		if _, exists := gw.proxies[prefix]; !exists {
			ri.Enabled = false
		}
		if to, ok := gw.timeouts[prefix]; ok && to > 0 {
			ri.Timeout = to.String()
		}
		routes = append(routes, ri)
	}
	version := gw.routeVersion
	gw.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"routes":  routes,
		"version": version,
	})
}

// handleAdminStats returns aggregated per-backend statistics.
func (gw *Gateway) handleAdminStats(w http.ResponseWriter, _ *http.Request) {
	// (#714 R74 sa-40 F1) snapshot under RLock, Encode outside. The stats
	// collector Snapshot() takes only its own lock (no gw.mu acquisition),
	// so calling it under RLock is safe; the built response owns its
	// *BackendStats pointers (freshly allocated, values copied).
	gw.mu.RLock()
	resp := &AdminStatsResponse{
		Backends: make(map[string]*BackendStats),
	}

	for prefix := range gw.cfg.Routes {
		resp.Backends[prefix] = &BackendStats{
			RequestCount: 0,
			ErrorCount:   0,
			ErrorRate:    0,
			AvgLatencyMs: 0,
			P99LatencyMs: 0,
		}
	}

	// If stats collector is configured, merge real data
	if gw.stats != nil {
		snap := gw.stats.Snapshot()
		for prefix, rs := range snap.Routes {
			if bs, ok := resp.Backends[prefix]; ok {
				bs.RequestCount = int64(rs.Requests)
				bs.ErrorCount = int64(rs.Errors)
				if rs.Requests > 0 {
					bs.ErrorRate = float64(rs.Errors) / float64(rs.Requests)
				}
			}
		}
	}
	gw.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// handleAdminToggleRoute enables or disables a route by prefix.
func (gw *Gateway) handleAdminToggleRoute(w http.ResponseWriter, r *http.Request) {
	// Extract route prefix from URL: /api/v1/admin/routes/{prefix}/toggle
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/routes/")
	prefix := strings.TrimSuffix(path, "/toggle")
	if prefix == "" {
		middleware.WriteError(w, r, http.StatusBadRequest, "invalid_argument", "route prefix required")
		return
	}

	gw.mu.Lock()
	backendURL, exists := gw.cfg.Routes[prefix]
	if !exists {
		gw.mu.Unlock()
		middleware.WriteError(w, r, http.StatusNotFound, "not_found", "route not found")
		return
	}

	// (#714 R74 sa-43 residue) same snapshot discipline as the three sibling
	// admin handlers: a stalled admin client must never block inside Encode
	// while holding gw.mu - this one held the WRITE lock, starving every
	// reader and writer. Mutate under Lock, Encode after Unlock.
	var resp map[string]any
	if _, proxied := gw.proxies[prefix]; proxied {
		// Disable: remove proxy
		delete(gw.proxies, prefix)
		resp = map[string]any{
			"prefix":  prefix,
			"enabled": false,
		}
	} else {
		// Enable: recreate proxy
		parsed, err := url.Parse(backendURL)
		if err != nil {
			gw.mu.Unlock()
			middleware.WriteError(w, r, http.StatusInternalServerError, "internal", "invalid backend URL")
			return
		}
		// (#69 R33) Enable must use the same hardened construction as
		// buildProxies/buildProxiesLocked - the previous raw
		// NewSingleHostReverseProxy here shipped the DEFAULT Director
		// (forwards client-supplied X-User-ID/X-Scopes/X-Is-Admin verbatim
		// to header-trusting backends = privilege escalation) and the
		// DEFAULT Transport (no timeouts, no internal signing).
		gw.proxies[prefix] = gw.newGuardedProxy(parsed, prefix)
		resp = map[string]any{
			"prefix":  prefix,
			"enabled": true,
		}
	}
	gw.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// guardedTransport is THE single hardened backend Transport literal
// (#75 R35). buildProxies and newGuardedProxy previously carried two
// hand-copied literals that drifted (the reload-built copy silently lost
// MaxConnsPerHost, re-opening backend pool exhaustion after any admin
// reload/toggle). One constructor, zero drift.
func guardedTransport(to config.RouteTimeout) *http.Transport {
	return &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 64,
		MaxConnsPerHost:     100, // prevent backend pool exhaustion
		IdleConnTimeout:     to.Idle,
		DialContext: (&net.Dialer{
			Timeout:   to.Dial,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:   false,
		TLSHandshakeTimeout: 5 * time.Second,
		// (#232 R92) parity with protected_app_router's transport: bound
		// time-to-response-headers so a stalled backend cannot hold
		// connections relying on ctx timeouts alone.
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// newGuardedProxy builds a reverse proxy with the full hardening stack:
// bounded Transport, identity-header hygiene Director (strip/re-derive
// X-User-ID/X-Scopes/X-User-Role/X-Is-Admin/X-Tenant-ID, internal request
// signing, request ID), JSON error handler, and Content-Length preserve.
// Used by buildProxies, buildProxiesLocked, and the admin route toggle
// (#69 R33 - the toggle previously re-enabled routes with a RAW proxy).
// Caller must hold gw.mu.
func (gw *Gateway) newGuardedProxy(parsed *url.URL, prefix string) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(parsed)

	to := gw.cfg.GetRouteTimeout(prefix)
	proxy.Transport = guardedTransport(to)

	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		if requestID, ok := req.Context().Value(middleware.RequestIDKey).(string); ok {
			req.Header.Set("X-Request-ID", requestID)
			// (#170 R68) no blanket "gateway" signature here; the relay
			// signature is added below (#233 R93) - identical posture to
			// the primary Director.
		}
		// (#233 R93, sa-95 GAP A1) this director serves the route-reload and
		// admin-toggle proxies: without the relay signature, any route
		// reload silently stripped the HMAC and RelayAuthPathOnly 403'd
		// every /api/v1/* relay until restart.
		if len(gw.internalSecret) > 0 {
			pkgmiddleware.SignRelayRequest(req, gw.internalSecret)
		}
		// Security: always overwrite X-User-ID — set verified value from JWT,
		// or clear any client-supplied value to prevent spoofing.
		if userID, ok := middleware.UserIDFromRequest(req); ok {
			req.Header.Set("X-User-ID", userID.String())
		} else {
			req.Header.Del("X-User-ID")
		}
		// SECURITY (P0): same identity-header hygiene as the primary
		// Director — this reload-built proxy must also strip
		// client-supplied X-Scopes/X-User-Role/X-Is-Admin.
		// (#861 R61 + sa-239 followup) the third inline copy of the strip
		// list now delegates to the shared helper in spoofable_headers.go,
		// same as the primary Director and the ZTNA leg - the #772 R500
		// drift happened precisely because this leg kept its own copy.
		stripSpoofableIdentityHeaders(req.Header)
		jwtClaims := middleware.ExtractJWTClaims(req)
		if len(jwtClaims.Scopes) > 0 {
			req.Header.Set("X-Scopes", strings.Join(jwtClaims.Scopes, ","))
			for _, s := range jwtClaims.Scopes {
				sl := strings.ToLower(s)
				// SECURITY: Only standard OAuth scopes grant admin (consistent with rbac.go).
				if sl == "platform:admin" || sl == "tenant:admin" {
					req.Header.Set("X-User-Role", s)
					req.Header.Set("X-Is-Admin", "true")
					break
				}
			}
		}
		// (#861 R61) X-Tenant-ID/X-Tier/X-API-Key stripped by the shared
		// list above (was a second inline copy here).
		// (#394 R202) capture BEFORE stripping (see primary Director).
		clientIP := rederiveClientIP(req, gw.loadTrustedProxies())
		req.Header.Del("X-Real-IP")
		// SECURITY (R25 P1): strip X-Forwarded-For to prevent IP spoofing.
		req.Header.Del("X-Forwarded-For")
		// SECURITY (#224 R89): same identity hygiene as the primary Director.
		req.Header.Del("X-Forwarded-Host")
		req.Header.Del("X-Forwarded-Proto")
		// (#394 R202) strip-then-rederive, twin of the primary Director.
		req.Header.Set("X-Real-IP", clientIP)
		if tenantID, ok := middleware.TenantIDFromRequest(req); ok {
			req.Header.Set("X-Tenant-ID", tenantID)
			// (#772 R500) mirror the primary Director's verified flag
			// (true/false, never client-supplied).
			if middleware.TenantVerifiedFromRequest(req) {
				req.Header.Set("X-Tenant-Verified", "true")
			} else {
				req.Header.Set("X-Tenant-Verified", "false")
			}
			// Match the primary Director: unconditionally overwrite the
			// client-provided tenant_id query param.
			q := req.URL.Query()
			q.Set("tenant_id", tenantID)
			req.URL.RawQuery = q.Encode()
			injectTenantIntoBody(req, tenantID, gw.maxBodySize())
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		// (#48 R21) An oversized body aborted by MaxBytesReader surfaces
		// here as *http.MaxBytesError (raw - net/http unwraps the
		// requestBodyReadError before the handler). Mapping it to 413
		// instead of the generic 502 keeps client retry logic from
		// mistaking a rejected body for a backend outage.
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			slog.Warn("proxy rejected oversized body", "host", parsed.Host, "path", r.URL.Path)
			// (#460 R252) flat envelope -> WriteError family (nested +
			// request_id + X-Request-ID), matching input_validation.go.
			middleware.WriteError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the configured limit")
			return
		}
		slog.Error("proxy error", "host", parsed.Host, "path", r.URL.Path, "error", err)
		middleware.WriteError(w, r, http.StatusBadGateway, "unavailable", "backend service unavailable")
	}
	// Preserve Content-Length from backend response so HTTP/2 clients
	// know exactly how many bytes to expect (prevents INTERNAL_ERROR on stream close).
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.ContentLength > 0 && resp.Header.Get("Content-Length") == "" {
			resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
		return nil
	}
	if to.Read > 0 {
		gw.timeouts[prefix] = to.Read
	}
	return proxy
}

// buildProxiesLocked builds proxies without acquiring the write lock.
// Caller must hold gw.mu.
func (gw *Gateway) buildProxiesLocked() {
	for prefix, backendURL := range gw.cfg.Routes {
		parsed, err := url.Parse(backendURL)
		if err != nil {
			slog.Error("invalid backend URL", "backend_url", backendURL, "error", err)
			continue
		}
		gw.proxies[prefix] = gw.newGuardedProxy(parsed, prefix)
	}
}

// serveSwaggerUI writes the Swagger UI HTML page.
func serveSwaggerUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerHTML))
}

// serveOpenAPISpec writes the OpenAPI 3.1 JSON spec (dynamically generated
// from route scanning + schema definitions).
func serveOpenAPISpec(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	spec := middleware.GenerateOpenAPISpec()
	_ = json.NewEncoder(w).Encode(spec)
}

// handleDashboardStats returns aggregate dashboard statistics.
// Proxies to identity service for real data.
func (gw *Gateway) handleDashboardStats(w http.ResponseWriter, r *http.Request) {
	// Use identity proxy for real stats
	// (#67 R32) Same timeout + circuit guards as the canonical proxy path
	// (previously a raw-context direct invocation that could hang forever
	// on a stuck upstream and never fed circuit telemetry).
	if proxy, prefix := gw.matchBackend("/api/v1/identity/dashboard/stats"); proxy != nil {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api/v1/identity/dashboard/stats"
		gw.serveProxiedWithGuards(w, r2, prefix, proxy)
		return
	}
	// Fallback
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"total_users":         0,
		"active_sessions":     0,
		"login_rate_per_hour": 0,
		"mfa_adoption_pct":    0,
	})
}

// handleHealthOverview returns service health for the frontend.
func (gw *Gateway) handleHealthOverview(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	services := []map[string]interface{}{}
	// Add gateway itself first
	services = append(services, map[string]interface{}{
		"name":   "gateway",
		"url":    "self",
		"status": "healthy",
	})
	if gw.healthChecker != nil {
		// Use real health checker results
		status := gw.healthChecker.CheckAll(context.Background())
		for _, svc := range status.Services {
			services = append(services, map[string]interface{}{
				"name":   svc.Name,
				"status": svc.Status,
			})
		}
	} else {
		// Fallback: list routes as healthy
		// (#399 R206 family R279) bare gw.cfg field read raced
		// handleReloadRoutes' pointer swap - the same snapshot fix was
		// applied to the other readers (616/666/709/1216); this fallback
		// branch was the straggler.
		gw.mu.RLock()
		routesSnapshot := gw.cfg.Routes
		gw.mu.RUnlock()
		for prefix, backendURL := range routesSnapshot {
			name := strings.TrimPrefix(prefix, "/api/v1/")
			if name == "" {
				name = strings.TrimPrefix(prefix, "/")
			}
			services = append(services, map[string]interface{}{
				"name":   name,
				"url":    backendURL,
				"status": "healthy",
			})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":   "ok",
		"services": services,
	})
}

// (#718 R75) the 5-dimensional rate-limit handler family (handleGetRateLimits /
// handleRateLimitStatus / handleUpdateRateLimit) and the multiDimLimiter field
// were removed: the limiter was constructible and administrable (three API
// endpoints) but had zero enforcement entry points - no Middleware wrapper,
// Check() had no callers, SetMultiDimRateLimiter was never invoked. Managing a
// limiter that never limits is a security-knob illusion; deleted per the
// dead-plane canon. Live per-tenant enforcement stays TenantBucketLimiter
// (router.go New) + sliding-window tiers.

// SetPostureEngine injects the device posture evaluation engine.
func (gw *Gateway) SetPostureEngine(engine *posture.Engine) {
	gw.postureEngine = engine
}

// SetPostureDropHandler injects a callback for posture-drop session revocation.
// When device posture drops below threshold, this callback triggers session invalidation
// via the auth service's internal revoke-user endpoint.
func (gw *Gateway) SetPostureDropHandler(fn func(ctx context.Context, tenantID, userID string, score int)) {
	gw.postureDropFn = fn
}

func (gw *Gateway) handlePostureEvaluate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if gw.postureEngine == nil {
		// (#371 R177) bare Encode without WriteHeader returned HTTP 200
		// with an error body - the live '200-masks-error' family.
		middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "posture engine not configured")
		return
	}
	var input posture.PostureInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		middleware.WriteError(w, r, http.StatusBadRequest, "invalid_argument", "invalid JSON")
		return
	}
	// SECURITY (R182): Use JWT-verified tenant context first, not client header.
	var tenantID string
	if ctxTid, ok := middleware.TenantIDFromRequest(r); ok {
		tenantID = ctxTid
	}
	if tenantID == "" {
		middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "authenticated tenant context required")
		return
	}
	result := gw.postureEngine.Evaluate(tenantID, input)
	// (#371 R177) the durable write is the ONLY audit/history record of
	// this evaluation - a swallowed failure meant 200 + sessions revoked +
	// no history row anywhere (double silence: the engine does not log
	// either). Surface it: log loudly and mark the response. The revocation
	// below is intentionally NOT gated on persist success - it is the
	// safety action; losing the record must not let a non-compliant device
	// keep its sessions.
	persistErr := gw.postureEngine.PersistResult(r.Context(), tenantID, result)
	if persistErr != nil {
		slog.Error("posture: persist result failed (history lost)", "error", persistErr, "tenant", tenantID, "device", result.DeviceID, "score", result.Score)
	}

	// Posture drop: when device is non-compliant or blocked, revoke sessions.
	if !result.Compliant || result.Action == "block" {
		if gw.postureDropFn != nil {
			// SECURITY (R18 P1): Use JWT-verified user ID, not the
			// client-supplied X-User-ID header (same-tenant DoS via
			// forged posture drop on other users).
			userID, ok := middleware.UserIDFromRequest(r)
			if ok {
				gw.postureDropFn(r.Context(), tenantID, userID.String(), result.Score)
			}
		}
	}

	resp := struct {
		posture.PostureResult
		Persisted bool `json:"persisted"`
	}{PostureResult: result, Persisted: persistErr == nil}
	_ = json.NewEncoder(w).Encode(resp)
}

func (gw *Gateway) handlePostureGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if gw.postureEngine == nil {
		// (#371 R177) bare Encode without WriteHeader returned HTTP 200
		// with an error body - the live '200-masks-error' family.
		middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "posture engine not configured")
		return
	}
	deviceID := strings.TrimPrefix(r.URL.Path, "/api/v1/devices/posture/")
	// SECURITY (R19 P1): Use JWT-verified tenant from context, not the
	// client-supplied X-Tenant-ID header (posture routes are local and
	// do not go through the proxy Director's header stripping).
	tenantID, ok := middleware.TenantIDFromRequest(r)
	if !ok || tenantID == "" {
		middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "tenant context required")
		return
	}
	result, gsErr := gw.postureEngine.GetLatestScore(r.Context(), tenantID, deviceID)
	if gsErr != nil {
		// (#371 R177) store failure is a 503, not a 404: masking an
		// outage as 'no data' kept 5xx metrics flat (monitoring blind).
		middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "posture store unavailable")
		return
	}
	if result == nil {
		middleware.WriteError(w, r, http.StatusNotFound, "not_found", "no posture data for device")
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

func (gw *Gateway) handlePostureGetPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if gw.postureEngine == nil {
		// (#371 R177) bare Encode without WriteHeader returned HTTP 200
		// with an error body - the live '200-masks-error' family.
		middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "posture engine not configured")
		return
	}
	// SECURITY (R19 P1): Use JWT-verified tenant from context.
	tenantID, ok := middleware.TenantIDFromRequest(r)
	if !ok || tenantID == "" {
		middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "tenant context required")
		return
	}
	_ = json.NewEncoder(w).Encode(gw.postureEngine.GetPolicy(tenantID))
}

func (gw *Gateway) handlePostureUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if gw.postureEngine == nil {
		middleware.WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "posture engine not configured")
		return
	}
	// SECURITY: Extract tenant from JWT-validated context, not URL path (prevents BOLA).
	tenantID, ok := middleware.TenantIDFromRequest(r)
	if !ok || tenantID == "" {
		middleware.WriteError(w, r, http.StatusForbidden, "permission_denied", "authenticated tenant context required")
		return
	}
	var policy posture.PosturePolicy
	if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
		middleware.WriteError(w, r, http.StatusBadRequest, "invalid_argument", "invalid JSON")
		return
	}
	gw.postureEngine.SetPolicy(tenantID, policy)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "updated", "tenant_id": tenantID})
}

// hostedNextURL returns the URL the hosted registration page continues to after
// a successful sign-up, as a JSON string literal for the page's <script>. Only a
// site-relative /oauth/authorize request is accepted (the OAuth hosted login
// page links here with ?next= so the user lands back in the authorize flow);
// anything else - foreign origins, protocol-relative URLs, other paths - falls
// back to "/login" so the page can never become an open redirect.
func hostedNextURL(r *http.Request) string {
	next := r.URL.Query().Get("next")
	if !strings.HasPrefix(next, "/oauth/authorize?") {
		return `"/login"`
	}
	// json.Marshal escapes <, > and & (e.g. a "</script>" payload) and quotes.
	encoded, err := json.Marshal(next)
	if err != nil {
		return `"/login"`
	}
	return string(encoded)
}
