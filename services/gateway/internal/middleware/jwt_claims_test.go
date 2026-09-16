package middleware

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func makeJWT(payload map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(payload)
	payloadB64 := base64.RawURLEncoding.EncodeToString(body)
	sig := base64.RawURLEncoding.EncodeToString([]byte("fake-sig"))
	return header + "." + payloadB64 + "." + sig
}

func TestExtractJWTClaims_FullToken(t *testing.T) {
	// R226 P0: ExtractJWTClaims no longer parses unsigned JWT from Authorization
	// header. Only signature-verified claims from JWTAuth context are trusted.
	// A raw Bearer token without JWTAuth context must return empty claims.
	token := makeJWT(map[string]any{
		"sub":       "user-123",
		"tenant_id": "tenant-abc",
		"scope":     "read write",
		"email":     "test@example.com",
		"iss":       "ggid",
	})
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer "+token)

	claims := ExtractJWTClaims(req)
	if claims.Subject != "" {
		t.Errorf("R226 P0: unsigned JWT must return empty claims, got sub='%s'", claims.Subject)
	}
	if len(claims.Scopes) != 0 {
		t.Errorf("R226 P0: unsigned JWT must return empty scopes, got %d", len(claims.Scopes))
	}
}

func TestExtractJWTClaims_NoToken(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/data", nil)
	claims := ExtractJWTClaims(req)
	if claims.Subject != "" {
		t.Error("Should be empty without token")
	}
}

func TestExtractJWTClaims_Malformed(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	claims := ExtractJWTClaims(req)
	if claims.Subject != "" {
		t.Error("Malformed token should return empty claims")
	}
}

func TestExtractJWTClaims_ScopesArray(t *testing.T) {
	// R226 P0: unsigned JWT parsing disabled — must return empty.
	token := makeJWT(map[string]any{
		"sub":    "user-1",
		"scopes": []any{"read", "write", "admin"},
	})
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	claims := ExtractJWTClaims(req)
	if len(claims.Scopes) != 0 {
		t.Errorf("R226 P0: unsigned JWT must return empty scopes, got %d", len(claims.Scopes))
	}
}

func TestExtractJWTClaims_NoAuthHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/data", nil)
	claims := ExtractJWTClaims(req)
	if claims.Subject != "" || claims.TenantID != "" {
		t.Error("Empty claims expected")
	}
}

func TestClaimsFromContext(t *testing.T) {
	// R226 P0 semantics preserved after #752 removed the never-mounted
	// JWTClaimExtraction harness: ClaimsFromContext must return empty
	// when no verified claims were stored in the context.
	var ctxClaims JWTCClaims
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxClaims = ClaimsFromContext(r.Context())
		w.WriteHeader(200)
	})

	req := httptest.NewRequest("GET", "/api/data", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if ctxClaims.Subject != "" {
		t.Errorf("R226 P0: no verified claims must return empty, got sub='%s'", ctxClaims.Subject)
	}
}

func TestClaimsFromContext_Empty(t *testing.T) {
	claims := ClaimsFromContext(nil)
	if claims.Subject != "" {
		t.Error("Should be empty")
	}
}
