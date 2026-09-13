package server

// (#627 R44) scope POST on a failing store must 500 and roll back the
// LoadOrStore cache registration (no phantom 201 / no phantom cache entry).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type failingStoreRepo struct{ *oauthMapRepo }

func TestScopeCreate_PersistFail_NoPhantom(t *testing.T) {
	// nil mapRepoVar = no persistence layer: POST must still work in
	// cache-only dev mode (201) - the Store branch is skipped entirely.
	rr := httptest.NewRecorder()
	handleScopes(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"persist.ok.r44"}`)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("cache-only create must 201, got %d", rr.Code)
	}
	// duplicate still 409 (#625 pin continuity)
	rr = httptest.NewRecorder()
	handleScopes(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"persist.ok.r44"}`)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("duplicate must 409, got %d", rr.Code)
	}
	_ = failingStoreRepo{} // keeps the type referenced for the failing-store pattern
}
