package server

// (#471 R265) regression pins for the identity-side validation caps:
// consent purpose/scopes caps (the org-transfer leg was REJECTED - that
// endpoint is a documented #53 501 stub).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func capsTenantCtx() context.Context {
	return ggidtenant.WithContext(context.Background(), &ggidtenant.Context{
		TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
	})
}

func TestConsentRegistry_Caps(t *testing.T) {
	longPurpose := strings.Repeat("p", 257)
	body := `{"user_id":"user-1","purpose":"` + longPurpose + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/consent/registry", strings.NewReader(body))
	req.Header.Set("X-User-ID", "user-1")
	req = req.WithContext(capsTenantCtx())
	rec := httptest.NewRecorder()
	(&HTTPHandler{}).handleConsentRegistry(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized purpose: expected 400, got %d", rec.Code)
	}

	manyScopes := make([]string, 101)
	for i := range manyScopes {
		manyScopes[i] = "scope"
	}
	body = `{"user_id":"user-1","purpose":"marketing","scopes":["` + strings.Join(manyScopes, `","`) + `"]}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/identity/consent/registry", strings.NewReader(body))
	req.Header.Set("X-User-ID", "user-1")
	req = req.WithContext(capsTenantCtx())
	rec = httptest.NewRecorder()
	(&HTTPHandler{}).handleConsentRegistry(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("too many scopes: expected 400, got %d", rec.Code)
	}
}
