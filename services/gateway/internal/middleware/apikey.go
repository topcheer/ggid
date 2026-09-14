package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// APIKeyAuth validates API keys for machine-to-machine authentication.
// API keys use the prefix "ggid_" and are validated against an APIKeyValidator.
type APIKeyValidator interface {
	Validate(ctx context.Context, key string) (tenantID string, userID string, scopes []string, err error)
}

// APIKeyAuth middleware accepts API keys as an alternative to JWT Bearer tokens.
// If no API key is present, the request passes through (JWTAuth handles it).
// If an API key is present but invalid, returns 401.
func APIKeyAuth(validator APIKeyValidator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Extract API key from X-API-Key header, query param, or Authorization: ApiKey
			apiKey := extractAPIKeyFromRequest(r)

			// No API key → pass through to JWT auth
			if apiKey == "" {
				next.ServeHTTP(w, r)
				return
			}

			tenantID, userID, scopes, err := validator.Validate(r.Context(), apiKey)
			if err != nil {
				writeAPIKeyError(w, r, "invalid API key")
				return
			}

			// SECURITY: verify the X-Tenant-ID header matches the API key's tenant.
			// Without this, an attacker with tenant A's API key can access tenant B's
			// data by sending a different X-Tenant-ID header.
			headerTenant := r.Header.Get("X-Tenant-ID")
			if headerTenant != "" && headerTenant != tenantID {
				writeAPIKeyError(w, r, "API key tenant mismatch")
				return
			}
			// If no X-Tenant-ID header, set it from the API key's tenant
			if headerTenant == "" {
				r.Header.Set("X-Tenant-ID", tenantID)
			}

			// Inject identity into context
			ctx := r.Context()
			ctx = context.WithValue(ctx, TenantIDKey, tenantID)
			ctx = context.WithValue(ctx, UserIDKey, userID)
			noteRequestIdentity(r, userID, tenantID) // (#384) visible to the outer RequestLogger
			ctx = context.WithValue(ctx, APIKeyScopesKey, scopes)
			// Store the validated API key so downstream middleware (e.g.
			// MultiDimRateLimit) can key on it without trusting the raw
			// client-supplied X-API-Key header (R48 B7).
			ctx = context.WithValue(ctx, APIKeyContextKey, apiKey)

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// IsAPIKeyRequest checks if the request carries an API key.
// SECURITY: API keys are accepted ONLY via headers, never query parameters
// (query strings are logged in proxy/CDN/browser history).
func IsAPIKeyRequest(r *http.Request) bool {
	if r.Header.Get("X-API-Key") != "" {
		return true
	}
	// Also detect Authorization: ApiKey ggid_sk_*
	auth := r.Header.Get("Authorization")
	return strings.HasPrefix(auth, "ApiKey ")
}

// HasScope checks if the request context contains a specific API key scope.
// HasScope checks if the request context has the required scope.
// If no scopes are in context, returns false (deny by default).
func HasScope(ctx context.Context, scope string) bool {
	scopes, ok := ctx.Value(APIKeyScopesKey).([]string)
	if !ok {
		// P0 Security: deny by default when no scopes in context.
		// Check JWT scopes if available.
		jwtScopes, jwtOk := ctx.Value(jwtScopesKey).([]string)
		if !jwtOk {
			return false
		}
		scopes = jwtScopes
	}
	for _, s := range scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

// MemoryAPIKeyValidator is a simple in-memory validator for testing.
type MemoryAPIKeyValidator struct {
	keys map[string]*apiKeyEntry
}

type apiKeyEntry struct {
	tenantID string
	userID   string
	scopes   []string
	active   bool
	expires  time.Time
}

func NewMemoryAPIKeyValidator() *MemoryAPIKeyValidator {
	return &MemoryAPIKeyValidator{keys: make(map[string]*apiKeyEntry)}
}

// AddKey registers an API key for testing.
func (v *MemoryAPIKeyValidator) AddKey(key, tenantID, userID string, scopes []string) {
	v.keys[key] = &apiKeyEntry{
		tenantID: tenantID,
		userID:   userID,
		scopes:   scopes,
		active:   true,
		expires:  time.Now().Add(24 * time.Hour),
	}
}

func (v *MemoryAPIKeyValidator) Validate(_ context.Context, key string) (string, string, []string, error) {
	entry, ok := v.keys[key]
	if !ok || !entry.active || time.Now().After(entry.expires) {
		return "", "", nil, errInvalidAPIKey
	}
	return entry.tenantID, entry.userID, entry.scopes, nil
}

var errInvalidAPIKey = &apiKeyError{"invalid or expired API key"}

type apiKeyError struct{ msg string }

func (e *apiKeyError) Error() string { return e.msg }

func writeAPIKeyError(w http.ResponseWriter, r *http.Request, msg string) {
	// (#680 R62) dedicated security event, mirroring the JWT-side canon
	// (middleware.go:841-850): invalid-key probes and tenant-mismatch
	// attempts are a direct credential-guessing vector and must be
	// distinguishable from churn in server-side output.
	slog.Warn("api key auth rejected", "reason", msg, "method", r.Method,
		"path", r.URL.Path, "remote_addr", r.RemoteAddr)
	// (#460 R256 sa-161) -> WriteError family (adds request_id).
	WriteError(w, r, http.StatusUnauthorized, "unauthenticated", msg)
}

var _ = strings.Contains // keep import
var _ = uuid.New         // keep import

// context key for API key scopes
var APIKeyScopesKey apiScopeCtxKey = "api_key_scopes"

// APIKeyContextKey is the context key for the validated API key string
// (set by APIKeyAuth after successful validation).
var APIKeyContextKey apiScopeCtxKey = "api_key"

// APIKeyFromContext extracts the validated API key from the request context.
// Returns "" when the request was not authenticated via an API key.
func APIKeyFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(APIKeyContextKey).(string); ok {
		return v
	}
	return ""
}

// jwtScopesKey is for JWT scopes extracted from token claims.
var jwtScopesKey apiScopeCtxKey = "jwt_scopes"

type apiScopeCtxKey string

func (k apiScopeCtxKey) String() string { return string(k) }
