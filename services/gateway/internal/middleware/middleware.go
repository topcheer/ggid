// Package middleware implements HTTP middleware for the API Gateway.
package middleware

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"

	"github.com/golang-jwt/jwt/v5"

	"github.com/google/uuid"
)

// --- Context Keys ---

type contextKey string

const (
	RequestIDKey contextKey = "request_id"
	UserIDKey    contextKey = "user_id"
	TenantIDKey  contextKey = "tenant_id"
	// (#599 R34) set ONLY when the identity was cryptographically verified
	// (signature-checked JWT or API key). TenantIDKey alone is NOT proof:
	// on anonymous public-path requests it carries the raw client
	// X-Tenant-ID hint (pre-auth MFA flows rely on it), so downstream
	// consumers must distinguish hint vs vouched via TenantVerifiedFromRequest.
	TenantVerifiedKey contextKey = "tenant_verified"
	JTIKey            contextKey = "jti"
	ImpKey            contextKey = "impersonated"
	ImpByKey          contextKey = "impersonated_by"
)

// --- Request ID ---

// sanitizeRequestID keeps a client-supplied correlation id only when it is
// a short printable-ASCII token (#469 leg c). Anything else (control
// characters, newlines, oversized values) is replaced with a fresh UUID so
// logs/audit trails cannot be forged or polluted via the header.
// SanitizeRequestID is the exported form (#554 R318): the protected-app
// audit router needs the clamp at read time, outside this middleware.
func SanitizeRequestID(id string) string {
	return sanitizeRequestID(id)
}

func sanitizeRequestID(id string) string {
	if len(id) == 0 || len(id) > 128 {
		return uuid.New().String()
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e { // no spaces, no control chars
			return uuid.New().String()
		}
	}
	return id
}

// RequestID injects a unique request ID into every request.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := sanitizeRequestID(r.Header.Get("X-Request-ID"))
		w.Header().Set("X-Request-ID", requestID)
		ctx := context.WithValue(r.Context(), RequestIDKey, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// --- Request Logging ---

type statusRecorder struct {
	http.ResponseWriter
	status int
	size   int
}

// Flush passes through to the underlying ResponseWriter for HTTP/2 streaming support.
// Without this, Go's HTTP/2 server cannot detect the Flusher interface and
// may close streams with INTERNAL_ERROR.
func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap returns the underlying ResponseWriter for HTTP/2 interface detection.
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	// Prevent Go http.Server from setting Connection: close on responses.
	// Multiple middleware wrappers can trigger this, causing HTTP/2 stream errors.
	sr.ResponseWriter.Header().Del("Connection")
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	n, err := sr.ResponseWriter.Write(b)
	sr.size += n
	return n, err
}

func Logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)
		requestID, _ := r.Context().Value(RequestIDKey).(string)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sr.status,
			"size", sr.size,
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", requestID)
	})
}

// --- CORS ---

// CORSConfig holds CORS configuration.
type CORSConfig struct {
	AllowedOrigins   []string // exact origins to allow; ["*"] for wildcard
	AllowCredentials bool     // allow cookies / Authorization header from browser
}

// DefaultCORSConfig returns a CORS config with strict-by-default origins.
// In production, set CORS_ALLOWED_ORIGINS env var (comma-separated origins).
// When no env var is set and not in dev mode, returns empty origins (CORS disabled).
// In dev mode, allows localhost origins.
// (#698 R69) security consent must NOT key on GIN_MODE: it is gin's logging
// knob, so a routine GIN_MODE=debug (verbosity tuning) silently unlocked
// credentialed localhost CORS in production. Aligned to the #687 canon.
func DefaultCORSConfig() CORSConfig {
	envOrigins := os.Getenv("CORS_ALLOWED_ORIGINS")
	if envOrigins != "" {
		origins := strings.Split(envOrigins, ",")
		for i, o := range origins {
			origins[i] = strings.TrimSpace(o)
		}
		return CORSConfig{
			AllowedOrigins:   origins,
			AllowCredentials: true,
		}
	}
	// Dev mode: allow localhost origins for development.
	if isDevMode() {
		slog.Info("[CORS] no explicit config; using localhost-only dev origins")
		return CORSConfig{
			AllowedOrigins:   devLocalhostOrigins(),
			AllowCredentials: true,
		}
	}
	// Production default: no origins allowed unless explicitly configured.
	slog.Warn("[CORS] WARNING: no CORS_ALLOWED_ORIGINS configured; CORS disabled")
	return CORSConfig{
		AllowedOrigins:   nil,
		AllowCredentials: false,
	}
}

// CORSWithConfig returns a CORS middleware with the given config.
// When AllowCredentials is true, the Origin header is echoed back instead of
// using a wildcard, and Access-Control-Allow-Credentials is set to true.
func CORSWithConfig(cfg CORSConfig) func(http.Handler) http.Handler {
	allowAll := false
	for _, o := range cfg.AllowedOrigins {
		if o == "*" {
			allowAll = true
		}
	}
	// Empty origins = no CORS allowed (strict default).
	if len(cfg.AllowedOrigins) == 0 {
		slog.Warn("[CORS] WARNING: CORSWithConfig called with no allowed origins; CORS disabled")
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")

			// SECURITY: When AllowCredentials is true, NEVER reflect arbitrary origins.
			// Reflecting any origin with credentials is worse than wildcard — it allows
			// any malicious site to make authenticated cross-origin requests.
			// Only allow explicit origin whitelist matches when credentials are enabled.
			if allowAll && cfg.AllowCredentials {
				// Wildcard + credentials is invalid AND dangerous. Use wildcard
				// without credentials instead.
				w.Header().Set("Access-Control-Allow-Origin", "*")
				// Do NOT set Access-Control-Allow-Credentials: true
			} else if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				// Echo the origin if it's in the allowed list
				for _, allowed := range cfg.AllowedOrigins {
					if subtle.ConstantTimeCompare([]byte(origin), []byte(allowed)) == 1 {
						w.Header().Set("Access-Control-Allow-Origin", origin)
						w.Header().Set("Vary", "Origin")
						// Only set credentials for explicit origin matches (not wildcard).
						if cfg.AllowCredentials {
							w.Header().Set("Access-Control-Allow-Credentials", "true")
						}
						break
					}
				}
			}

			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Tenant-ID, X-Request-ID, X-API-Key")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID, X-Tenant-ID")
			w.Header().Set("Access-Control-Max-Age", "3600")

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CORS is the default CORS middleware (backward-compatible with wildcard origin).
func CORS(next http.Handler) http.Handler {
	return CORSWithConfig(DefaultCORSConfig())(next)
}

// isDevMode returns true under explicit dev consent (#687 canon): GGID_ENV
// in {test,dev}, DEV_MODE=true, or GGID_DEV_MODE=true. GIN_MODE was removed
// (#698 R69) - it is a logging-verbosity knob, not a security opt-in.
func isDevMode() bool {
	switch os.Getenv("GGID_ENV") {
	case "test", "dev":
		return true
	}
	return os.Getenv("DEV_MODE") == "true" || os.Getenv("GGID_DEV_MODE") == "true"
}

// devLocalhostOrigins returns common localhost origins for development.
func devLocalhostOrigins() []string {
	return []string{
		"http://localhost:3000",
		"http://localhost:3001",
		"http://localhost:5173",
		"http://localhost:5174",
		"http://localhost:8080",
		"http://localhost:8081",
		"http://127.0.0.1:3000",
		"http://127.0.0.1:3001",
		"http://127.0.0.1:5173",
		"http://127.0.0.1:5174",
		"http://127.0.0.1:8080",
		"http://127.0.0.1:8081",
	}
}

// --- CSRF Protection (Double-Submit Cookie) ---

// CSRFProtect implements double-submit cookie CSRF protection.
// On safe requests (GET/HEAD/OPTIONS), it sets a csrf_token cookie.
// On unsafe requests (POST/PUT/PATCH/DELETE), it validates that the
// X-CSRF-Token header matches the csrf_token cookie.
func CSRFProtect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Safe methods don't need CSRF check, but we refresh the cookie
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			if !SetCSRFCookie(w) {
				writeForbidden(w, r, "failed to generate CSRF token")
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// For unsafe methods, validate the double-submit token
		cookieToken, err := r.Cookie("csrf_token")
		if err != nil || cookieToken.Value == "" {
			writeForbidden(w, r, "missing CSRF token")
			return
		}

		headerToken := r.Header.Get("X-CSRF-Token")
		if headerToken == "" {
			writeForbidden(w, r, "missing CSRF header")
			return
		}

		// Constant-time comparison to prevent timing attacks
		if subtle.ConstantTimeCompare([]byte(cookieToken.Value), []byte(headerToken)) != 1 {
			writeForbidden(w, r, "CSRF token mismatch")
			return
		}

		next.ServeHTTP(w, r)
	})
}

// SetCSRFCookie sets a CSRF token cookie on the response.
func SetCSRFCookie(w http.ResponseWriter) bool {
	token, err := generateCSRFToken()
	if err != nil {
		slog.Error("failed to generate CSRF token", "error", err)
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "csrf_token",
		Value:    token,
		Path:     "/",
		MaxAge:   3600,
		HttpOnly: false, // Must be readable by JavaScript for double-submit
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	return true
}

// ValidateCSRF checks the double-submit token for session-based requests.
// Returns true if valid or not applicable (no cookie = API request with Bearer token).
func ValidateCSRF(r *http.Request) bool {
	cookieToken, err := r.Cookie("csrf_token")
	if err != nil || cookieToken.Value == "" {
		return true // No cookie = Bearer token auth, CSRF not applicable
	}
	headerToken := r.Header.Get("X-CSRF-Token")
	return subtle.ConstantTimeCompare([]byte(cookieToken.Value), []byte(headerToken)) == 1
}

func generateCSRFToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is catastrophic — never generate a predictable token.
		slog.Error("crypto/rand failed for CSRF token generation", "error", err)
		return "", err
	}
	hash := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(hash[:]), nil
}

func writeForbidden(w http.ResponseWriter, r *http.Request, msg string) {
	// (#460 R255) delegate to the WriteError family: same nested shape plus
	// request_id envelope field + X-Request-ID header (4 CSRF callers gain
	// both for free).
	WriteError(w, r, http.StatusForbidden, "permission_denied", msg)
}

// --- Security Headers ---

// SecurityHeaders adds common security headers to all responses.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// --- Tenant Resolution ---

// TenantResolver extracts tenant ID from multiple sources in priority order:
// 1. JWT claim "tenant_id" (parsed without verification — verified later by JWTAuth)
// 2. X-Tenant-ID header (explicit, only used when JWT has no tenant claim)
// 3. Subdomain (acme.iam.com → tenant "acme", or UUID subdomain)
// SECURITY (R25 P0): JWT claim is now authoritative — the previous
// X-Tenant-ID-first priority let any client spoof a victim tenant by
// setting the header before JWTAuth ran. The Director (router.go:266)
// strips and re-derives X-Tenant-ID from context, so a spoofed header
// value written to context propagated through. JWT-first means the
// unverified-but-signed payload is used for routing context; JWTAuth
// will reject forged tokens downstream. The header is now only a
// fallback for tokens without a tenant_id claim (e.g. legacy/service
// tokens), where it will be overwritten by the Director if a verified
// claim materialises.
// The domainSuffix is used for subdomain extraction (e.g. ".iam.com").
func TenantResolver(domainSuffix string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var tenantID uuid.UUID

			// 1. JWT claim tenant_id first (user's home tenant — authoritative)
			if tidStr := extractTenantFromJWT(r); tidStr != "" {
				if id, err := uuid.Parse(tidStr); err == nil {
					tenantID = id
				}
			}

			// 2. Fallback to X-Tenant-ID header (only when JWT has no claim)
			if tenantID == uuid.Nil {
				if tidStr := r.Header.Get("X-Tenant-ID"); tidStr != "" {
					if id, err := uuid.Parse(tidStr); err == nil {
						tenantID = id
					}
				}
			}

			// 3. Fallback to subdomain extraction
			if tenantID == uuid.Nil && domainSuffix != "" {
				tenantID = extractTenantFromSubdomain(r.Host, domainSuffix)
			}

			if tenantID != uuid.Nil {
				tc := &tenant.Context{
					TenantID:       tenantID,
					IsolationLevel: tenant.IsolationShared,
				}
				ctx := tenant.WithContext(r.Context(), tc)
				ctx = context.WithValue(ctx, TenantIDKey, tenantID.String())
				noteRequestIdentity(r, "", tenantID.String()) // (#384) visible to the outer RequestLogger
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// extractTenantFromJWT parses the JWT from the Authorization header
// (without verifying the signature) and extracts the tenant_id claim.
// This is safe because JWTAuth will verify the token later — we're just
// reading metadata for routing context.
func extractTenantFromJWT(r *http.Request) string {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return ""
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	tokenStr := strings.TrimSpace(parts[1])
	// JWT format: header.payload.signature — we only need the payload
	tokenParts := strings.Split(tokenStr, ".")
	if len(tokenParts) < 2 {
		return ""
	}
	// Decode the payload (base64url, no padding)
	payload, err := base64.RawURLEncoding.DecodeString(tokenParts[1])
	if err != nil {
		return ""
	}
	// Parse claims
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	if tid, ok := claims["tenant_id"].(string); ok {
		return tid
	}
	return ""
}

// extractTenantFromSubdomain extracts a tenant UUID from the subdomain.
// For example: "acme.iam.com" with domainSuffix ".iam.com" → tries parsing "acme" as UUID.
// This only works if tenants use UUID-format subdomains.
func extractTenantFromSubdomain(host, domainSuffix string) uuid.UUID {
	// Strip port if present
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		host = host[:idx]
	}
	if !strings.HasSuffix(host, domainSuffix) {
		return uuid.Nil
	}
	sub := strings.TrimSuffix(host, domainSuffix)
	sub = strings.SplitN(sub, ".", 2)[0]
	if sub == "" || sub == "www" {
		return uuid.Nil
	}
	id, err := uuid.Parse(sub)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// --- JWT Verification ---

// JWKSClient manages JWT key verification with caching and optional JWKS endpoint refresh.
type JWKSClient struct {
	jwksURL         string
	missMu          sync.Mutex
	lastMissRefresh time.Time
	publicKey       *rsa.PublicKey
	keyID           string
	keys            map[string]*rsa.PublicKey
	keyProvider     crypto.KeyProvider
	mu              sync.RWMutex
	httpClient      *http.Client
}

// NewJWKSClient creates a JWKS client. If jwksURL is empty, uses the static public key.
func NewJWKSClient(jwksURL, publicKeyPath string) (*JWKSClient, error) {
	c := &JWKSClient{
		jwksURL: jwksURL,
		keys:    make(map[string]*rsa.PublicKey),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
				},
			},
		},
	}

	if publicKeyPath != "" {
		pub, kid, err := loadPublicKey(publicKeyPath)
		if err != nil {
			return nil, fmt.Errorf("load public key: %w", err)
		}
		c.publicKey = pub
		c.keyID = kid
		c.keys[kid] = pub
	}

	if jwksURL != "" {
		// Try initial JWKS fetch; fall back to static key on error
		if err := c.refreshJWKS(); err != nil {
			slog.Warn("initial JWKS fetch failed, using static key", "err", err)
		}
	}

	return c, nil
}

// StartRefresh starts a background goroutine to periodically refresh the JWKS.
func (c *JWKSClient) StartRefresh(ctx context.Context, interval time.Duration) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("goroutine panic", "location", "JWKS refresh", "error", r)
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// (#498 R286 pattern, sa-50 R44) per-iteration recover: the
				// top-level-only recover let a single panic kill the refresh
				// loop forever - the keyset froze and auth-side key rotation
				// broke token verification with no alert.
				func() {
					defer func() {
						if r := recover(); r != nil {
							slog.Error("JWKS refresh tick panicked (loop continues)", "error", r)
						}
					}()
					if err := c.refreshJWKS(); err != nil {
						slog.Error("JWKS refresh error", "err", err)
					}
				}()
			}
		}
	}()
}

func (c *JWKSClient) refreshJWKS() error {
	if c.jwksURL == "" {
		return nil
	}
	resp, err := c.httpClient.Get(c.jwksURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var jwks struct {
		Keys []struct {
			KTY string `json:"kty"`
			KID string `json:"kid"`
			Use string `json:"use"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &jwks); err != nil {
		return err
	}
	newKeys := make(map[string]*rsa.PublicKey)
	for _, k := range jwks.Keys {
		if k.KTY != "RSA" || k.Use != "sig" {
			continue
		}
		pub, err := jwkToRSAPublicKey(k.N, k.E)
		if err != nil {
			continue
		}
		newKeys[k.KID] = pub
	}
	c.mu.Lock()
	if len(newKeys) > 0 {
		c.keys = newKeys
	}
	c.mu.Unlock()
	return nil
}

// GetKey returns the RSA public key for the given key ID.
func (c *JWKSClient) GetKey(keyID string) (*rsa.PublicKey, error) {
	if key, ok := c.lookupKey(keyID); ok {
		return key, nil
	}
	// (R152, sa-323/325) kid miss after an issuer-side rotation previously
	// waited up to the 15m ticker: every gateway pod rejected all new-kid
	// tokens for that window. Standard RFC 7517 practice: on miss, fetch
	// once (rate-limited to one attempt per 30s) and retry the lookup.
	c.refreshOnMiss()
	if key, ok := c.lookupKey(keyID); ok {
		return key, nil
	}
	if c.publicKey != nil {
		return c.publicKey, nil
	}
	return nil, fmt.Errorf("key not found for kid: %s", keyID)
}

// lookupKey is the plain map read under RLock.
func (c *JWKSClient) lookupKey(keyID string) (*rsa.PublicKey, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	key, ok := c.keys[keyID]
	return key, ok
}

// refreshOnMiss triggers one immediate JWKS fetch per 30s window; failures
// are swallowed (the ticker remains the steady-state source).
func (c *JWKSClient) refreshOnMiss() {
	if c.jwksURL == "" {
		return
	}
	c.missMu.Lock()
	if time.Since(c.lastMissRefresh) < 30*time.Second {
		c.missMu.Unlock()
		return
	}
	c.lastMissRefresh = time.Now()
	c.missMu.Unlock()
	_ = c.refreshJWKS()
}

// UpdatePublicKey replaces the cached static public key.
func (c *JWKSClient) UpdatePublicKey(pub *rsa.PublicKey, keyID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.publicKey = pub
	c.keyID = keyID
	c.keys[keyID] = pub
}

// KeyID returns the current key identifier.
func (c *JWKSClient) KeyID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.keyID
}

// StaticPublicKey returns the cached static public key under RLock,
// safe for concurrent access during key rotation.
func (c *JWKSClient) StaticPublicKey() *rsa.PublicKey {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.publicKey
}

// JWKSHandler returns an http.HandlerFunc that serves the JWKS at /.well-known/jwks.json.
func (c *JWKSClient) JWKSHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.RLock()
		keys := make([]map[string]any, 0, len(c.keys)+1)
		for kid, pub := range c.keys {
			keys = append(keys, map[string]any{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": kid,
				"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			})
		}
		if c.keyProvider != nil {
			meta := c.keyProvider.Metadata()
			if key, err := publicKeyToJWK(meta.KeyID, c.keyProvider.Public()); err == nil {
				keys = append(keys, key)
			}
		}
		c.mu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}
}

// ETag returns a hash of the current key set for HTTP caching (KB-295).
func (c *JWKSClient) ETag() string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var h uint64 = 14695981039346656037
	for kid, pub := range c.keys {
		for _, b := range []byte(kid) {
			h ^= uint64(b)
			h *= 1099511628211
		}
		n := pub.N.Bytes()
		for _, b := range n {
			h ^= uint64(b)
			h *= 1099511628211
		}
	}
	if c.keyID != "" {
		for _, b := range []byte(c.keyID) {
			h ^= uint64(b)
			h *= 1099511628211
		}
	}
	return "\"" + fmt.Sprintf("%x", h) + "\""
}

// UserInfoPath / UserInfoMethod name the userinfo request shape (the first
// route the client-audience rule was enabled on, before it became global).
const (
	UserInfoPath   = "/api/v1/oauth/userinfo"
	UserInfoMethod = http.MethodGet
)

// isOAuthClientAuthEndpoint reports the endpoints where the OAuth client itself
// authenticates in the Authorization header - RFC 6749 §2.3.1 client_secret_basic
// on the token endpoint, RFC 7009 revocation, RFC 7662 introspection. A non-Bearer
// Authorization header there is the client's own credential, not a forged user
// token, and is passed through for the oauth service to validate.
func isOAuthClientAuthEndpoint(path string) bool {
	switch path {
	case "/oauth/token", "/oauth/revoke", "/oauth/introspect":
		return true
	}
	return false
}

// JWTAuth returns middleware that validates JWT Bearer tokens.
// If required is true, requests without a valid token get 401.
// If required is false, requests without a token pass through.
//
// Audience rule: when an audience is configured, a token is accepted when its
// aud contains that audience OR when it is an access token minted by the
// configured issuer for an OAuth client audience (aud = client_id), see
// isClientAudienceAccessToken. Access tokens handed to native apps and other
// OAuth clients carry aud = client_id, and those clients must be able to call
// their own end-user routes (/api/v1/auth/me, account deletion). Signature
// (JWKS kid + static fallback), algorithm allow-list, issuer, exp/nbf/iat and
// every fail-closed branch are unchanged; ID tokens are rejected. Which
// routes a caller may use is decided separately by RequireAdminScope.
func JWTAuth(jwks *JWKSClient, required bool, issuer, audience string) func(http.Handler) http.Handler {
	return jwtAuth(jwks, required, issuer, audience)
}

func jwtAuth(jwks *JWKSClient, required bool, issuer, audience string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// If API key already authenticated the request, skip JWT requirement.
			if IsAPIKeyRequest(r) && r.Context().Value(APIKeyScopesKey) != nil {
				// Enforce API key scopes at resource level (not just read/write).
				scopes, _ := r.Context().Value(APIKeyScopesKey).([]string)
				if !HasPermissionForRoute(r.URL.Path, r.Method, scopes) {
					// Fallback: wildcard or admin scopes bypass resource check
					hasWildcard := false
					hasPlatform := false
					for _, s := range scopes {
						if s == "*" || s == "platform:admin" || s == "tenant:admin" {
							hasWildcard = true
						}
						if s == "*" || s == "platform:admin" {
							hasPlatform = true
						}
					}
					if !hasWildcard {
						// (#460 R254) flat -> WriteError family (nested +
						// request_id + X-Request-ID).
						WriteError(w, r, http.StatusForbidden, "permission_denied", "API key lacks required scope for this resource")
						return
					}
					// (#20) SECURITY: on platform-only paths the wildcard fallback is
					// NOT sufficient for tenant:admin - unmapped routes (e.g.
					// /api/v1/org/tenants/*) previously let a tenant:admin API key
					// through the gateway, leaving enforcement solely to the backend.
					// Same single-source list as RequireAdminScope (rbac.go).
					if isPlatformOnlyPath(r.URL.Path) && !hasPlatform {
						WriteError(w, r, http.StatusForbidden, "permission_denied", "platform:admin scope required for this endpoint")
						return
					}
				}
				// (#599 R34) API-key identity is authenticated: mark verified so
				// the Director's provenance header distinguishes it from the
				// anonymous header-hint path.
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), TenantVerifiedKey, true)))
				return
			}
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				if required {
					writeUnauthorized(w, r, "missing Authorization header")
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			parts := strings.SplitN(authHeader, " ", 2)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				if required {
					writeUnauthorized(w, r, "invalid Authorization header format")
					return
				}
				// (R280) RFC 6749 §2.3.1 client_secret_basic: on the token, revoke
				// and introspect endpoints the OAuth CLIENT authenticates with an
				// `Authorization: Basic` header. That is not a bearer token, so the
				// forged-bearer strip below must not eat it: with the header gone
				// the oauth service saw neither credentials nor a form client_id,
				// could not resolve the tenant, and every confidential client using
				// Basic got "missing or invalid tenant context" (the discovery
				// document advertises the method). Pass the header through for
				// exactly these endpoints; the oauth service validates it. Any other
				// non-Bearer scheme on a public path keeps the old behaviour.
				if isOAuthClientAuthEndpoint(r.URL.Path) {
					next.ServeHTTP(w, r)
					return
				}
				// SECURITY (R226 P0): token present but invalid — clear the
				// Authorization header so the forged token never reaches the
				// backend, and record a failed-claims marker so downstream
				// ExtractJWTClaims never falls back to trusting it.
				// SECURITY (#188 R74): also clear the tenant/user identity the
				// pre-auth TenantResolver derived from this same unverified token
				// (or the raw header) — the Director must not re-inject a forged
				// tenant as a trusted gateway value on public paths.
				ctx := context.WithValue(r.Context(), claimsKey, JWTCClaims{})
				ctx = context.WithValue(ctx, TenantIDKey, "")
				ctx = context.WithValue(ctx, UserIDKey, "")
				r.Header.Del("Authorization")
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			tokenStr := strings.TrimSpace(parts[1])
			// With a configured audience the parser's own audience validator is
			// replaced by audienceAcceptable below (configured audience OR a
			// client-audience access token). Key lookup, alg allow-list, issuer
			// and exp/nbf/iat validation are unchanged.
			// Build validation options: jwt/v5 validates exp/nbf/iat by default
			// when claims are present. We add issuer and method restrictions.
			parseOpts := []jwt.ParserOption{
				jwt.WithValidMethods(crypto.SupportedAlgs()),
			}
			if issuer != "" {
				parseOpts = append(parseOpts, jwt.WithIssuer(issuer))
			}
			token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (any, error) {
				if !crypto.IsSupportedAlg(token.Method.Alg()) {
					return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
				}
				// Use kid to support key rotation.
				keyID, _ := token.Header["kid"].(string)
				if keyID != "" {
					if key, err := jwks.GetKey(keyID); err == nil && key != nil {
						return key, nil
					}
					// SECURITY: kid present but not found in JWKS — reject.
					// Falling back to static key would allow tokens signed with
					// rotated-out keys to remain valid indefinitely.
					return nil, fmt.Errorf("key not found for kid: %s", keyID)
				}
				// No kid in token header — use static key (backward compat
				// for tokens issued before key rotation was enabled).
				if key := jwks.StaticPublicKey(); key != nil {
					return key, nil
				}
				// No verification key configured — fail validation instead
				// of returning a nil key (which panics in jwt.Parse).
				return nil, fmt.Errorf("no verification key configured")
			}, parseOpts...)

			// Audience rule (every route): the token must contain the configured
			// audience or be a client-audience access token. The parser ran
			// without jwt.WithAudience, so the check is made here. Outside the
			// userinfo request the client-audience alternative is for user
			// access tokens only (isUserAccessToken): a client_credentials token
			// keeps the stock rule there, as before this rule left userinfo. A
			// miss is reported as the same error class jwt.WithAudience produces
			// and flows into the IDENTICAL fail-closed branch below (required ->
			// 401; otherwise strip Authorization and clear claims/tenant/user
			// context).
			if err == nil && token.Valid && audience != "" {
				if claims, ok := token.Claims.(jwt.MapClaims); ok {
					// Outside the userinfo request, a token that qualifies only
					// through the client-audience alternative must be a user
					// access token (isUserAccessToken). A token that carries the
					// configured audience is stock-valid whatever its subject.
					isUserInfoRequest := r.URL.Path == UserInfoPath && r.Method == UserInfoMethod
					if !audienceAcceptable(claims, audience) ||
						(!isUserInfoRequest && !hasConfiguredAudience(claims, audience) && !isUserAccessToken(claims)) {
						err = jwt.ErrTokenInvalidAudience
					}
				} else {
					err = errors.New("invalid token claims")
				}
			}

			if err != nil || !token.Valid {
				// (#R199 V2, sa-172/sa-174 P2) the client response stays
				// collapsed (no oracle) but the SERVER side must tell a
				// signature failure apart from ordinary expiry - forged
				// signature / kid-probe / alg-confusion attempts were
				// indistinguishable from token churn in ops output, with
				// zero log anywhere in the gateway.
				if errors.Is(err, jwt.ErrTokenSignatureInvalid) ||
					errors.Is(err, jwt.ErrTokenMalformed) ||
					errors.Is(err, jwt.ErrTokenUnverifiable) {
					slog.Warn("jwt signature-class validation failure", "error", err)
				}
				if required {
					writeUnauthorized(w, r, "invalid or expired token")
					return
				}
				// SECURITY (R226 P0): signature/validation failure — strip the
				// forged token before it reaches the backend and mark claims
				// context as failed (ExtractJWTClaims is fail-closed).
				// SECURITY (#188 R74): clear TenantResolver's unverified tenant
				// too — the payload's tenant_id claim was read WITHOUT signature
				// verification and must not survive as authoritative context.
				ctx := context.WithValue(r.Context(), claimsKey, JWTCClaims{})
				ctx = context.WithValue(ctx, TenantIDKey, "")
				ctx = context.WithValue(ctx, UserIDKey, "")
				r.Header.Del("Authorization")
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			claims, ok := token.Claims.(jwt.MapClaims)
			if !ok {
				if required {
					writeUnauthorized(w, r, "invalid token claims")
					return
				}
				// SECURITY (R226 P0): unparseable claims — same fail-closed
				// handling as other validation failures.
				// SECURITY (#188 R74): plus identity fail-clear (see above).
				ctx := context.WithValue(r.Context(), claimsKey, JWTCClaims{})
				ctx = context.WithValue(ctx, TenantIDKey, "")
				ctx = context.WithValue(ctx, UserIDKey, "")
				r.Header.Del("Authorization")
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// Issuer and audience are validated by jwt.Parse via parseOpts above.

			// Extract user ID and tenant ID from claims, inject into context
			ctx := r.Context()
			// (#599 R34) signature-verified token: the identity (including any
			// tenant derived from it) is gateway-vouched.
			ctx = context.WithValue(ctx, TenantVerifiedKey, true)
			if sub, _ := claims["sub"].(string); sub != "" {
				ctx = context.WithValue(ctx, UserIDKey, sub)
				noteRequestIdentity(r, sub, "") // (#384) visible to the outer RequestLogger
			}
			// Tenant boundary enforcement: if JWT has tenant_id and request
			// has X-Tenant-ID header, they must match unless the user is a
			// platform admin (cross-tenant access for admin operations).
			jwtTenantID, _ := claims["tenant_id"].(string)
			headerTenantID := r.Header.Get("X-Tenant-ID")
			if jwtTenantID != "" && headerTenantID != "" && jwtTenantID != headerTenantID {
				// Allow cross-tenant access only for verifiable platform:admin
				// scope in the OAuth scope claim — NOT the roles claim.
				// Roles are tenant-controlled and can be forged by tenant admins.
				// See SECURITY_AUDIT_FINDINGS.md for details.
				isPlatformAdmin := false
				if scopes, ok := claims["scope"].(string); ok {
					for _, sc := range strings.Fields(scopes) {
						if sc == "platform:admin" {
							isPlatformAdmin = true
							break
						}
					}
				}
				if !isPlatformAdmin {
					// P1-3 fix: Always reject tenant mismatch, even when required=false.
					// Silently allowing mismatched headers enables cross-tenant BOLA.
					writeUnauthorized(w, r, "tenant mismatch: token tenant does not match request tenant")
					return
				}
			}
			// R12 P0: JWT without a tenant claim (M2M client_credentials
			// etc.) — any tenant in context came from the CLIENT's
			// X-Tenant-ID header via TenantResolver, and the Director
			// would backfill it, undoing header stripping. Clear it
			// unless the caller is a verifiable platform:admin.
			if jwtTenantID == "" {
				isPlatformAdmin := false
				if scopes, ok := claims["scope"].(string); ok {
					for _, sc := range strings.Fields(scopes) {
						if sc == "platform:admin" {
							isPlatformAdmin = true
							break
						}
					}
				}
				if !isPlatformAdmin {
					ctx = context.WithValue(ctx, TenantIDKey, "")
				}
			}
			// Set tenant_id from JWT into context (preserve existing if set by TenantResolver).
			if jwtTenantID != "" {
				if existing, ok := ctx.Value(TenantIDKey).(string); !ok || existing == "" {
					ctx = context.WithValue(ctx, TenantIDKey, jwtTenantID)
				}
				noteRequestIdentity(r, "", jwtTenantID) // (#384) visible to the outer RequestLogger
			}
			if jti, _ := claims["jti"].(string); jti != "" {
				ctx = context.WithValue(ctx, JTIKey, jti)
			}
			// P0-2 fix: Extract impersonation claims for audit and enforcement.
			// The imp token's JTI is already in context; CAECheck will verify
			// it against Redis revocation list when the token is revoked.
			if imp, ok := claims["imp"].(bool); ok && imp {
				ctx = context.WithValue(ctx, ImpKey, true)
				if impBy, _ := claims["impersonated_by"].(string); impBy != "" {
					ctx = context.WithValue(ctx, ImpByKey, impBy)
				}
			}
			// Store verified claims struct so downstream ExtractJWTClaims
			// uses signature-verified values, not raw header re-parse.
			verifiedClaims := buildVerifiedClaims(claims)
			ctx = context.WithValue(ctx, claimsKey, verifiedClaims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// audienceAcceptable is the audience rule of JWTAuth: the stock rule (aud
// contains the configured audience, hasConfiguredAudience) OR the token is a
// client-audience access token (isClientAudienceAccessToken). This is what
// the userinfo request accepted before the rule applied to every route;
// outside it the client-audience alternative is additionally limited to user
// access tokens (see the audience check in JWTAuth).
func audienceAcceptable(claims jwt.MapClaims, audience string) bool {
	return hasConfiguredAudience(claims, audience) ||
		isClientAudienceAccessToken(claims, audienceClaim(claims))
}

// hasConfiguredAudience is the stock jwt.WithAudience comparison: "any token
// audience equals the configured one" (jwt/v5 verifyAudience with
// expectAllAud=false). With no configured audience stock JWTAuth performs no
// aud check at all (pre-existing behaviour, unchanged).
func hasConfiguredAudience(claims jwt.MapClaims, audience string) bool {
	if audience == "" {
		return true
	}
	for _, a := range audienceClaim(claims) {
		if a == audience {
			return true
		}
	}
	return false
}

// audienceClaim returns the token's non-empty audience list (RFC 7519
// §4.1.3: a string or an array of strings). Any other shape yields no
// audiences, which is fail-closed for the relaxed rule (the stock validator
// rejects such tokens outright).
func audienceClaim(claims jwt.MapClaims) []string {
	var raw []any
	switch v := claims["aud"].(type) {
	case string:
		raw = []any{v}
	case []string:
		raw = make([]any, 0, len(v))
		for _, s := range v {
			raw = append(raw, s)
		}
	case []any:
		raw = v
	default:
		return nil
	}
	aud := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok && s != "" {
			aud = append(aud, s)
		}
	}
	return aud
}

// isClientAudienceAccessToken reports whether a signature-verified token whose
// aud does NOT contain the configured audience may still be used as a BEARER
// token on the gateway's authenticated routes.
//
// Our oauth service mints access tokens with iss/sub/aud/iat/exp/jti/
// tenant_id/scope (issueAccessTokenWithAMR in oauth_service.go,
// grant_password.go, grant_client_credentials.go, grant_jwt_bearer.go, the
// RFC 8693 exchange) and for public clients aud IS the client_id - there is
// no client_id claim to bind against (only the device grant sets one). What
// tells them apart from ID tokens (issueIDToken):
//
//   - every access token carries `jti` (revocation / introspection key);
//     ID tokens never do;
//   - ID tokens always carry `nonce` (present even when the RP sent none,
//     i.e. empty string) and optionally at_hash / c_hash; access tokens
//     never do.
//
// So the token qualifies iff it names an audience, carries `jti`, carries no
// ID-token marker (nonce / at_hash / c_hash, or a token_use other than
// "access_token"), and - when it does self-identify a client - that client
// is among its audiences (the device-grant binding). Outside the userinfo request
// JWTAuth additionally requires a user subject (isUserAccessToken), which
// leaves client_credentials tokens to the stock audience rule.
// isUserAccessToken reports whether a signature-verified access token
// identifies a user. The oauth service signs client_credentials (M2M) tokens
// with the same claims as a user's access token except that `sub` is the nil
// UUID (issueClientAccessToken); those are not user tokens.
func isUserAccessToken(claims jwt.MapClaims) bool {
	sub, _ := claims["sub"].(string)
	return sub != "" && sub != uuid.Nil.String()
}

func isClientAudienceAccessToken(claims jwt.MapClaims, aud []string) bool {
	if len(aud) == 0 || hasIDTokenMarker(claims) {
		return false
	}
	if jti, _ := claims["jti"].(string); jti == "" {
		return false
	}
	// Device-grant binding: a token that self-identifies its client must name
	// that client among its audiences (rule 2a, applied where the claim exists).
	clientID, _ := claims["client_id"].(string)
	return clientID == "" || slices.Contains(aud, clientID)
}

// hasIDTokenMarker reports whether the claims carry a marker that identifies
// the token as an OIDC ID token - or at least as NOT an access token.
func hasIDTokenMarker(claims jwt.MapClaims) bool {
	for _, marker := range []string{"nonce", "at_hash", "c_hash"} {
		if _, ok := claims[marker]; ok {
			return true
		}
	}
	if use, exists := claims["token_use"]; exists {
		s, ok := use.(string)
		return !ok || s != "access_token"
	}
	return false
}

// JTIFromRequest extracts the JWT ID from the request context.
func JTIFromRequest(r *http.Request) (string, bool) {
	jti, ok := r.Context().Value(JTIKey).(string)
	return jti, ok
}

// IsImpersonated returns true if the request carries an impersonation token.
func IsImpersonated(r *http.Request) bool {
	imp, _ := r.Context().Value(ImpKey).(bool)
	return imp
}

// ImpersonatorFromRequest returns the impersonator's user ID, if applicable.
func ImpersonatorFromRequest(r *http.Request) (string, bool) {
	id, ok := r.Context().Value(ImpByKey).(string)
	return id, ok
}

// CAECheck checks if the JWT's jti has been revoked via Redis blocklist.
// Called after JWTAuth in the middleware chain.
// Graceful degradation: Redis unavailable → allow + warn.
func CAECheck(isRevoked func(ctx context.Context, jti string) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jti, ok := JTIFromRequest(r)
			if !ok || jti == "" {
				next.ServeHTTP(w, r) // no jti in token, allow
				return
			}
			if isRevoked(r.Context(), jti) {
				writeUnauthorized(w, r, "session revoked (CAE)")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CAECheckWatermark extends CAECheck with the issued-at revocation
// watermark (#120 R50): a RevokeUser racing a fresh login revoked the new
// session in the DB but never enumerated its JTI into the ZSET, so the
// minted token escaped the blocklist for its full TTL. Tokens with
// iat <= the user's watermark are rejected regardless of JTI.
// CAECheckWatermarkPipelined is the single-round-trip variant of
// CAECheckWatermark: the injected check performs the watermark GET and
// the jti ZScore in one pipelined Redis round trip (the two are
// independent; the two-func variant fired them serially on 100% of
// authenticated traffic). Fail-closed semantics unchanged (#238 R95):
// any error rejects the request.
func CAECheckWatermarkPipelined(check func(ctx context.Context, tenantID, userID, jti string) (wm time.Time, wmOK bool, jtiRevoked bool, err error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := ClaimsFromContext(r.Context())
			jti, _ := JTIFromRequest(r)
			if claims.Subject == "" || claims.IssuedAt <= 0 {
				if jti != "" {
					// No watermark surface without subject/iat, but jti
					// membership still applies.
					_, _, jtiRevoked, cerr := check(r.Context(), claims.TenantID, claims.Subject, jti)
					if cerr != nil {
						writeUnauthorized(w, r, "revocation check unavailable")
						return
					}
					if jtiRevoked {
						writeUnauthorized(w, r, "session revoked (CAE)")
						return
					}
				}
				next.ServeHTTP(w, r)
				return
			}
			wm, wmOK, jtiRevoked, cerr := check(r.Context(), claims.TenantID, claims.Subject, jti)
			if cerr != nil {
				writeUnauthorized(w, r, "revocation check unavailable")
				return
			}
			if wmOK && time.Unix(claims.IssuedAt, 0).UTC().Compare(wm) <= 0 {
				writeUnauthorized(w, r, "session revoked (CAE)")
				return
			}
			if jti != "" && jtiRevoked {
				writeUnauthorized(w, r, "session revoked (CAE)")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func CAECheckWatermark(isRevoked func(ctx context.Context, jti string) bool,
	revokedBefore func(ctx context.Context, tenantID, userID string) (time.Time, bool, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := ClaimsFromContext(r.Context())
			if claims.Subject != "" && claims.IssuedAt > 0 {
				wm, ok, werr := revokedBefore(r.Context(), claims.TenantID, claims.Subject)
				if werr != nil {
					// (#238 R95) fail-closed: Redis outage must not disable
					// the revocation watermark layer for all tokens.
					writeUnauthorized(w, r, "revocation check unavailable")
					return
				}
				if ok {
					if time.Unix(claims.IssuedAt, 0).UTC().Compare(wm) <= 0 {
						writeUnauthorized(w, r, "session revoked (CAE)")
						return
					}
				}
			}
			jti, ok := JTIFromRequest(r)
			if !ok || jti == "" {
				next.ServeHTTP(w, r) // no jti in token, allow
				return
			}
			if isRevoked(r.Context(), jti) {
				writeUnauthorized(w, r, "session revoked (CAE)")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// UserIDFromRequest extracts the user ID from the request context.
func UserIDFromRequest(r *http.Request) (uuid.UUID, bool) {
	idStr, ok := r.Context().Value(UserIDKey).(string)
	if !ok || idStr == "" {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

// TenantIDFromRequest extracts the tenant ID from the request context.
func TenantIDFromRequest(r *http.Request) (string, bool) {
	id, ok := r.Context().Value(TenantIDKey).(string)
	return id, ok && id != ""
}

// TenantVerifiedFromRequest reports whether the request identity was
// cryptographically verified (#599 R34): a signature-checked JWT or an API
// key. Anonymous public-path requests carry only the raw client tenant
// hint in TenantIDKey - callers MUST gate security decisions on this flag,
// not on TenantIDFromRequest alone.
func TenantVerifiedFromRequest(r *http.Request) bool {
	v, _ := r.Context().Value(TenantVerifiedKey).(bool)
	return v
}

// --- Helpers ---

// (#443 R232) canonical nested envelope per #442 wire contract. The old
// RFC7807 {type,title,detail} dialect carried no code field and differed in
// shape from every service-side 401.
func writeUnauthorized(w http.ResponseWriter, r *http.Request, msg string) {
	// (#460 R255) WWW-Authenticate stays (RFC 6750), envelope delegates to
	// the WriteError family (adds request_id + X-Request-ID; 15 callers).
	w.Header().Set("WWW-Authenticate", `Bearer realm="ggid"`)
	WriteError(w, r, http.StatusUnauthorized, "unauthenticated", msg)
}

func loadPublicKey(path string) (*rsa.PublicKey, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, "", fmt.Errorf("failed to decode PEM block")
	}

	var rsaPub *rsa.PublicKey

	// Try PKIX first (most common for "PUBLIC KEY" PEM blocks)
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err == nil {
		var ok bool
		rsaPub, ok = pub.(*rsa.PublicKey)
		if !ok {
			return nil, "", fmt.Errorf("PKIX key is not RSA")
		}
	} else {
		// Try PKCS1
		rsaPub, err = x509.ParsePKCS1PublicKey(block.Bytes)
		if err != nil {
			return nil, "", fmt.Errorf("parse public key (tried PKIX and PKCS1)")
		}
	}

	kid := keyFingerprint(rsaPub)
	return rsaPub, kid, nil
}

func keyFingerprint(pub *rsa.PublicKey) string {
	data, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "unknown"
	}
	h := sha256.Sum256(data)
	return fmt.Sprintf("%x", h[:8])
}

func jwkToRSAPublicKey(nStr, eStr string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nStr)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eStr)
	if err != nil {
		return nil, err
	}
	n := new(big.Int).SetBytes(nBytes)
	e := new(big.Int).SetBytes(eBytes)
	return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
}

// apiKeyHasWriteAccess checks if the API key's scopes permit the HTTP method.
// GET/HEAD/OPTIONS require a ":read" scope. All other methods require ":write".
// A wildcard "*" scope grants all access.
func apiKeyHasWriteAccess(method string, scopes []string) bool {
	if len(scopes) == 0 {
		return false // SECURITY: no scopes = no access (fail-closed)
	}
	// Admin scopes grant all access
	for _, s := range scopes {
		if s == "*" || s == "platform:admin" || s == "tenant:admin" {
			return true
		}
	}
	// Read-only methods need any ":read" scope
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		for _, s := range scopes {
			if strings.HasSuffix(s, ":read") || strings.HasSuffix(s, ":admin") {
				return true
			}
		}
		return false
	}
	// Write methods need explicit ":write" or ":admin" scope
	for _, s := range scopes {
		if strings.HasSuffix(s, ":write") || strings.HasSuffix(s, ":admin") {
			return true
		}
	}
	return false
}
