package router

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

// postureHTTPClient is used for identity service device posture lookups.
var postureHTTPClient = &http.Client{Timeout: 10 * time.Second}

// ProtectedApp represents a ZTNA-protected application loaded into the gateway.
type ProtectedApp struct {
	ID              string           `json:"id"`
	TenantID        string           `json:"tenant_id"`
	Name            string           `json:"name"`
	Slug            string           `json:"slug"`
	UpstreamURL     string           `json:"upstream_url"`
	AuthMode        string           `json:"auth_mode"`
	AccessPolicy    map[string]any   `json:"access_policy"`
	InjectHeaders   []map[string]any `json:"inject_headers"`
	HealthStatus    string           `json:"health_status"`
	RateLimitPerMin int              `json:"rate_limit_per_min"`
}

// AppAccessLogEntry records a single proxied request.
type AppAccessLogEntry struct {
	AppID          string
	TenantID       string
	UserID         string
	UserName       string
	Method         string
	Path           string
	StatusCode     int
	ResponseTimeMs int64
	IPAddress      string
	UserAgent      string
	PDPDecision    string
	PDPReason      string
}

// ProtectedAppRouter manages dynamic routes for ZTNA protected apps.
// Routes are matched by /app/{slug}/* prefix and proxied to upstream_url
// after PDP evaluation and header injection.
type ProtectedAppRouter struct {
	mu           sync.RWMutex
	apps         map[string]*ProtectedApp          // slug → app
	proxies      map[string]*httputil.ReverseProxy // slug → reverse proxy
	auditPub     middleware.AuditPublisher         // NATS publisher for access logs
	postureCache sync.Map                          // tenantID:deviceID → postureCacheEntry
}

func NewProtectedAppRouter() *ProtectedAppRouter {
	r := &ProtectedAppRouter{
		apps:    make(map[string]*ProtectedApp),
		proxies: make(map[string]*httputil.ReverseProxy),
	}
	// (#960 R59) bound the posture cache: re-registered devices mint new
	// deviceIDs whose entries would otherwise accumulate forever. One
	// sweep goroutine per process (the router is a process singleton).
	startPostureCacheJanitor(r)
	return r
}

// SetAuditPublisher injects a NATS publisher for persisting access logs.
func (r *ProtectedAppRouter) SetAuditPublisher(pub middleware.AuditPublisher) {
	r.auditPub = pub
}

// RegisterApp adds or updates a protected app route.
func (r *ProtectedAppRouter) RegisterApp(app *ProtectedApp) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.apps[app.Slug] = app

	// Create reverse proxy for upstream.
	upstream, err := url.Parse(app.UpstreamURL)
	if err != nil {
		slog.Error("ZTNA: failed to parse upstream URL", "upstream_url", app.UpstreamURL, "error", err)
		return
	}

	proxy := httputil.NewSingleHostReverseProxy(upstream)
	// (#76 R35) Hardened Transport (was raw http.DefaultTransport: no
	// ResponseHeaderTimeout/TLSHandshakeTimeout/IdleConnTimeout tuning,
	// no per-host connection cap). ZTNA has no per-route timeout map, so
	// fixed defaults mirror guardedTransport's shape; the 30s request
	// context in HandleRequest bounds the overall call.
	proxy.Transport = &http.Transport{
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   64,
		MaxConnsPerHost:       100, // prevent upstream pool exhaustion
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		// Strip /app/{slug} prefix before forwarding.
		path := strings.TrimPrefix(req.URL.Path, "/app/"+app.Slug)
		if path == "" {
			path = "/"
		}
		req.URL.Path = path
		// Set Host to upstream host.
		req.Host = upstream.Host
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		slog.Error("ZTNA proxy error", "app", app.Slug, "error", err)
		middleware.WriteError(w, req, http.StatusBadGateway, "unavailable", "upstream unavailable")
	}

	r.proxies[app.Slug] = proxy
	slog.Info("ZTNA: registered app", "slug", app.Slug, "upstream", app.UpstreamURL)
}

// UnregisterApp removes a protected app route.
func (r *ProtectedAppRouter) UnregisterApp(slug string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.apps, slug)
	delete(r.proxies, slug)
	slog.Info("ZTNA: unregistered app", "slug", slug)
}

// GetApp returns the protected app for a slug.
func (r *ProtectedAppRouter) GetApp(slug string) (*ProtectedApp, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	app, ok := r.apps[slug]
	return app, ok
}

// ListApps returns all registered apps.
func (r *ProtectedAppRouter) ListApps() []*ProtectedApp {
	r.mu.RLock()
	defer r.mu.RUnlock()
	apps := make([]*ProtectedApp, 0, len(r.apps))
	for _, app := range r.apps {
		apps = append(apps, app)
	}
	return apps
}

// HandleRequest processes a /app/{slug}/* request:
// 1. Extract slug from path
// 2. Look up protected app
// 3. Evaluate access policy (PDP)
// 4. Inject headers (clear forged + inject GGID identity)
// 5. Proxy to upstream
// Returns true if handled, false if not an /app/ path.
func (r *ProtectedAppRouter) HandleRequest(w http.ResponseWriter, req *http.Request) bool {
	if !strings.HasPrefix(req.URL.Path, "/app/") {
		return false
	}

	// Extract slug from /app/{slug}/...
	pathParts := strings.SplitN(strings.TrimPrefix(req.URL.Path, "/app/"), "/", 2)
	slug := pathParts[0]
	if slug == "" {
		return false
	}

	r.mu.RLock()
	app, appOK := r.apps[slug]
	proxy := r.proxies[slug]
	r.mu.RUnlock()

	if !appOK || proxy == nil {
		middleware.WriteError(w, req, http.StatusNotFound, "not_found", "application not found")
		return true
	}

	// SECURITY (R185): Verify app belongs to caller's tenant.
	// SECURITY (#198 R77): fail closed on a tenant-less caller token. The
	// old three-way condition skipped the cross-tenant check whenever EITHER
	// side was empty - a token without a tid claim (legacy/service forms)
	// could reach any tenant's app.
	callerTenantID, hasTenantClaim := middleware.TenantIDFromRequest(req)
	if !hasTenantClaim {
		// The chain's tenant middleware is not the only authoritative
		// source: signature-verified claims carry the same tid.
		if claims := middleware.ClaimsFromContext(req.Context()); claims.TenantID != "" {
			callerTenantID, hasTenantClaim = claims.TenantID, true
		}
	}
	if !hasTenantClaim {
		middleware.WriteError(w, req, http.StatusForbidden, "permission_denied", "tenant claim required for protected app access")
		return true
	}
	if app.TenantID != "" && app.TenantID != callerTenantID {
		middleware.WriteError(w, req, http.StatusForbidden, "permission_denied", "cross-tenant application access denied")
		return true
	}

	start := time.Now()

	// --- PDP: Evaluate access policy ---
	decision := r.evaluatePolicy(app, req)
	if decision.Decision == "deny" {
		r.logAccess(app, req, http.StatusForbidden, time.Since(start), "deny", decision.Reason)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{
			"error":  "access denied",
			"reason": decision.Reason,
		})
		return true
	}
	if decision.Decision == "stepup" {
		r.logAccess(app, req, http.StatusPaymentRequired, time.Since(start), "stepup", decision.Reason)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Require-MFA", "true")
		w.WriteHeader(http.StatusPaymentRequired)
		json.NewEncoder(w).Encode(map[string]string{
			"error":  "additional authentication required",
			"reason": decision.Reason,
		})
		return true
	}

	// --- Header injection: clear forged headers + inject identity ---
	// (#76 R35) Unconditional forged-header strip BEFORE proxying:
	// previously X-Is-Admin / X-User-Role (singular) / X-Device-Trusted /
	// X-Device-ID / X-Device-JWT-ID were NOT in the strip list, and apps
	// without an access_policy skipped evaluatePolicy's clear entirely -
	// client-supplied values reached the third-party upstream verbatim.
	// (#861 R61) the identity vocabulary now comes from the shared list in
	// spoofable_headers.go (same source as the main director) - this ZTNA
	// leg previously missed 6 of them (X-Impersonated, X-Tenant-Verified,
	// X-User-Scopes, X-User-Name, X-Tier, X-API-Key) and forwarded client
	// forgeries to third-party upstreams that trust GGID headers.
	stripSpoofableIdentityHeaders(req.Header)
	for _, h := range []string{
		"X-Device-Trusted", "X-Device-ID", "X-Device-JWT-ID",
	} {
		req.Header.Del(h)
	}
	r.injectHeaders(app, req)

	// --- Proxy to upstream ---
	// (#67 R32) Bound the upstream call: third-party app upstreams have no
	// per-route timeout map, so apply a fixed guard instead of letting a
	// hung upstream pin the client connection indefinitely.
	proxyCtx, cancelProxy := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancelProxy()
	// (#76 R35) Capture the real upstream status: previously logAccess
	// hardcoded http.StatusOK, so upstream 5xx and ErrorHandler 502 were
	// persisted to app_access_logs as 200 (systematically wrong metrics).
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	proxy.ServeHTTP(rec, req.WithContext(proxyCtx))

	r.logAccess(app, req, rec.status, time.Since(start), "allow", "")
	return true
}

// statusRecorder captures the status code actually written by the proxy
// (or its ErrorHandler) for access logging (#76 R35).
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Flush forwards to the underlying writer (sa-39): without it the embedded
// interface hides the concrete writer's Flusher, so ReverseProxy skips its
// immediate-flush path for chunked/SSE upstreams and events buffer.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the underlying writer (sa-39) so http.ResponseController
// and type assertions can reach Flusher/Hijacker on the real connection.
func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// evaluatePolicy performs simplified ABAC evaluation for the app.
// When $security.device_trusted or $security.compliance_score conditions
// are present, queries the identity service device posture API (cached 5min).
func (r *ProtectedAppRouter) evaluatePolicy(app *ProtectedApp, req *http.Request) PDPResult {
	if len(app.AccessPolicy) == 0 {
		return PDPResult{Decision: "allow"}
	}

	conditions, ok := app.AccessPolicy["conditions"].(map[string]any)
	if !ok {
		return PDPResult{Decision: "allow"}
	}

	andConds, ok := conditions["and"].([]any)
	if !ok {
		return PDPResult{Decision: "allow"}
	}

	// SECURITY (R187): Clear ALL identity headers before evaluating policy.
	// These are set by gateway JWT middleware — but ZTNA route may not
	// have JWT middleware in chain, so client can forge them.
	forgedPolicyHeaders := []string{
		"X-Device-Trusted", "X-Device-ID", "X-Device-JWT-ID", "X-User-Role",
		"X-User-ID", "X-User-Email", "X-User-Roles", "X-Scopes", "X-Tenant-ID",
	}
	for _, h := range forgedPolicyHeaders {
		req.Header.Del(h)
	}

	// Re-derive identity from JWT claims stored in context by JWTAuth's
	// buildVerifiedClaims (the claims funnel; JWTClaimExtraction was removed
	// in #752 - it had never been mounted).
	jwtClaims := middleware.ExtractJWTClaims(req)
	userID := jwtClaims.Subject
	userRole := ""
	// (#462 R258) bare "admin" claim dropped: role keys are tenant-
	// controllable (rbac.go:318 rationale), so a tenant role keyed "admin"
	// must not satisfy the ZTNA admin derivation. platform:admin (scope
	// vocabulary) keeps mapping to the local "admin"; downstream $user.role
	// policy semantics unchanged.
	if jwtClaims.Permissions != nil {
		for _, s := range jwtClaims.Permissions {
			if s == "platform:admin" {
				userRole = "admin"
				break
			}
		}
	}
	if userRole == "" && jwtClaims.Roles != nil {
		for _, s := range jwtClaims.Roles {
			if s == "platform:admin" {
				userRole = "admin"
				break
			}
		}
	}
	tenantID := jwtClaims.TenantID

	// Re-set headers from verified JWT for downstream use.
	if userID != "" {
		req.Header.Set("X-User-ID", userID)
	}
	if tenantID != "" {
		req.Header.Set("X-Tenant-ID", tenantID)
	}
	if len(jwtClaims.Scopes) > 0 {
		req.Header.Set("X-Scopes", strings.Join(jwtClaims.Scopes, ","))
	}
	// Resolve device posture from identity service (cached 5min).
	deviceID := ""         // R186 P2: no middleware injects X-Device-JWT-ID yet — posture disabled by default
	deviceTrusted := false // SECURITY: default deny — never trust client header
	complianceScore := 0

	// If device ID present, query posture API for real-time trust.
	if deviceID != "" && tenantID != "" {
		posture := r.resolveDevicePosture(tenantID, deviceID)
		if posture != nil {
			deviceTrusted = posture.Compliant
			complianceScore = posture.PostureScore
		}
	}

	for _, cond := range andConds {
		condMap, ok := cond.(map[string]any)
		if !ok {
			continue
		}
		for key, expected := range condMap {
			switch key {
			case "$user.role":
				if fmt.Sprintf("%v", expected) != userRole {
					return PDPResult{Decision: "deny", Reason: "role mismatch: required " + fmt.Sprintf("%v", expected)}
				}
			case "$security.device_trusted":
				if expected == true && !deviceTrusted {
					return PDPResult{Decision: "stepup", Reason: "trusted device required"}
				}
			case "$user.id":
				if fmt.Sprintf("%v", expected) != userID {
					return PDPResult{Decision: "deny", Reason: "user mismatch"}
				}
			case "$security.compliance_score":
				// Support $gte operator: {"$security.compliance_score": {"$gte": 70}}
				if expMap, ok := expected.(map[string]any); ok {
					if gte, has := expMap["$gte"]; has {
						if minScore, ok := toInt(gte); ok && complianceScore < minScore {
							return PDPResult{Decision: "stepup", Reason: fmt.Sprintf("device compliance score %d < required %d", complianceScore, minScore)}
						}
					}
				} else if minScore, ok := toInt(expected); ok {
					if complianceScore < minScore {
						return PDPResult{Decision: "stepup", Reason: fmt.Sprintf("device compliance score %d < required %d", complianceScore, minScore)}
					}
				}
			}
		}
	}

	return PDPResult{Decision: "allow"}
}

// DevicePosture is the cached posture response from identity service.
type DevicePosture struct {
	Compliant    bool `json:"compliant"`
	PostureScore int  `json:"posture_score"`
}

// resolveDevicePosture queries identity service with 5min cache.
// (#960 R59) failures are negative-cached with a short TTL: without it,
// an identity outage turned every protected-app request into a fresh
// +10s serial dial (N requests = N x 10s amplification).
const (
	postureCacheTTL         = 5 * time.Minute
	postureCacheNegativeTTL = 15 * time.Second
)

func (r *ProtectedAppRouter) resolveDevicePosture(tenantID, deviceID string) *DevicePosture {
	cacheKey := tenantID + ":" + deviceID

	// Check cache.
	if cached, ok := r.postureCache.Load(cacheKey); ok {
		if entry, ok := cached.(postureCacheEntry); ok {
			ttl := postureCacheTTL
			if entry.posture == nil {
				ttl = postureCacheNegativeTTL // bounded retry backoff
			}
			if time.Since(entry.fetchedAt) < ttl {
				return entry.posture
			}
		}
	}

	// SECURITY: Escape deviceID to prevent path traversal (e.g. ../users/admin).
	url := "http://localhost:8081/api/v1/identity/devices/" + url.PathEscape(deviceID) + "/posture"
	httpReq, _ := http.NewRequest("GET", url, nil)
	httpReq.Header.Set("X-Tenant-ID", tenantID)
	resp, err := postureHTTPClient.Do(httpReq)
	if err != nil || resp == nil {
		// (#960 R59) negative entry: storms stop re-dialing a down
		// identity service for the backoff window.
		r.postureCache.Store(cacheKey, postureCacheEntry{posture: nil, fetchedAt: time.Now()})
		return nil
	}
	defer resp.Body.Close()

	// (#960 residual, sa-109) identity "alive but DB down" answers 500
	// with a JSON error body that decodes into a zero-value posture -
	// without this check that fail-denies devices for a full 5min
	// positive TTL instead of the 15s negative backoff.
	if resp.StatusCode != http.StatusOK {
		r.postureCache.Store(cacheKey, postureCacheEntry{posture: nil, fetchedAt: time.Now()})
		return nil
	}

	var dp DevicePosture
	if json.NewDecoder(resp.Body).Decode(&dp) != nil {
		r.postureCache.Store(cacheKey, postureCacheEntry{posture: nil, fetchedAt: time.Now()})
		return nil
	}

	// Cache result.
	r.postureCache.Store(cacheKey, postureCacheEntry{posture: &dp, fetchedAt: time.Now()})
	return &dp
}

type postureCacheEntry struct {
	posture   *DevicePosture
	fetchedAt time.Time
}

// sweepPostureCache deletes entries past twice their TTL: stale positive
// entries older than 2x postureCacheTTL and negative entries older than
// 2x postureCacheNegativeTTL (#960 R59). Extracted as a method so tests
// can drive it deterministically.
func (r *ProtectedAppRouter) sweepPostureCache(now time.Time) {
	r.postureCache.Range(func(k, v any) bool {
		entry, ok := v.(postureCacheEntry)
		if !ok {
			r.postureCache.Delete(k)
			return true
		}
		maxAge := 2 * postureCacheTTL
		if entry.posture == nil {
			maxAge = 2 * postureCacheNegativeTTL
		}
		if now.Sub(entry.fetchedAt) > maxAge {
			r.postureCache.Delete(k)
		}
		return true
	})
}

var postureJanitorOnce sync.Once

// startPostureCacheJanitor runs the single per-process sweep loop.
func startPostureCacheJanitor(r *ProtectedAppRouter) {
	postureJanitorOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for now := range ticker.C {
				// (#960 family, R60) per-tick recover per the #464/#484
				// canon: the sync.Once means a single panicked sweep would
				// permanently kill the janitor and the cache would grow
				// unbounded again (#960's original disease).
				func() {
					defer func() {
						if rec := recover(); rec != nil {
							slog.Error("posture cache janitor: sweep panicked", "panic", rec)
						}
					}()
					r.sweepPostureCache(now)
				}()
			}
		}()
	})
}

// toInt safely converts any to int.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

// PDPResult is the policy decision for a ZTNA request.
type PDPResult struct {
	Decision string // allow, deny, stepup
	Reason   string
}

// injectHeaders clears forged inbound headers and injects GGID identity headers.
func (r *ProtectedAppRouter) injectHeaders(app *ProtectedApp, req *http.Request) {
	// SECURITY (R187): Clear ALL inbound identity headers — both GGID and legacy.
	forgedHeaders := []string{
		"X-GGID-User", "X-GGID-Roles", "X-GGID-Tenant",
		"X-WebAuth-User", "X-WebAuth-Roles", "X-Forwarded-User",
		"X-Step-Up-Token",
		"X-User-ID", "X-User-Email", "X-User-Roles", "X-Scopes", "X-Tenant-ID",
		// (#469 leg e R265) oauth2-proxy ecosystem vocabulary - ZTNA
		// protected apps commonly ALSO read these (the comment above
		// promises "trusted by upstream apps"); only X-Forwarded-User was
		// cleared, so a forged X-Forwarded-Email / Remote-Groups /
		// X-Auth-Request-* sailed straight through to app authz.
		"X-Forwarded-Email", "X-Forwarded-Groups", "X-Forwarded-Preferred-Username",
		"Remote-User", "Remote-Groups", "Remote-Email", "Remote-Name",
		"X-Auth-Request-User", "X-Auth-Request-Groups", "X-Auth-Request-Email",
	}
	for _, h := range forgedHeaders {
		req.Header.Del(h)
	}

	// Re-derive identity from verified JWT claims only.
	jwtClaims := middleware.ExtractJWTClaims(req)
	userID := jwtClaims.Subject
	tenantID := jwtClaims.TenantID

	// Inject GGID identity headers (trusted by upstream apps).
	if userID != "" {
		req.Header.Set("X-GGID-User", userID)
	}
	if tenantID != "" {
		req.Header.Set("X-GGID-Tenant", tenantID)
	}
	if len(jwtClaims.Roles) > 0 {
		req.Header.Set("X-GGID-Roles", strings.Join(jwtClaims.Roles, ","))
	}

	// Apply app-specific custom header injection config.
	for _, hdr := range app.InjectHeaders {
		name, _ := hdr["name"].(string)
		value, _ := hdr["value"].(string)
		if name == "" {
			continue
		}
		// Template substitution: $user.email → actual email.
		value = strings.ReplaceAll(value, "$user.email", jwtClaims.Email)
		value = strings.ReplaceAll(value, "$user.id", userID)
		value = strings.ReplaceAll(value, "$user.roles_csv", strings.Join(jwtClaims.Roles, ","))
		req.Header.Set(name, value)
	}
}

// logAccess records an access log entry via NATS (consumed by identity service → app_access_logs table).
func (r *ProtectedAppRouter) logAccess(app *ProtectedApp, req *http.Request, statusCode int, duration time.Duration, decision, reason string) {
	// R191: X-User-ID may be stripped by injectHeaders; derive from JWT.
	userID := req.Header.Get("X-User-ID")
	if userID == "" {
		jwtClaims := middleware.ExtractJWTClaims(req)
		userID = jwtClaims.Subject
	}

	// Log to stdout (always).
	slog.Info("ZTNA access", "app", app.Slug, "user", userID, "method", req.Method, "path", req.URL.Path, "status", statusCode, "decision", decision, "duration_ms", duration.Milliseconds())

	// Publish to NATS for DB persistence (app_access_logs table).
	if r.auditPub != nil {
		event := &middleware.AuditEvent{
			Timestamp:  time.Now(),
			Method:     req.Method,
			Path:       req.URL.Path,
			StatusCode: statusCode,
			LatencyMs:  float64(duration.Milliseconds()),
			TenantID:   app.TenantID,
			UserID:     userID,
			ClientIP:   req.RemoteAddr,
			UserAgent:  req.UserAgent(),
			// (#554 E5 R318) clamp before persisting into app_access_logs -
			// the raw header used to ride verbatim into the audit store.
			RequestID: middleware.SanitizeRequestID(req.Header.Get("X-Request-ID")),
		}
		// (#873 R70) a dropped access-log event is invisible - warn.
		if err := r.auditPub.Publish(event); err != nil {
			slog.Warn("ZTNA: access-log publish failed", "path", req.URL.Path, "error", err)
		}
	}
}
