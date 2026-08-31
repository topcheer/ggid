package router

// (#110/#111 R47) Regression: routes/reload requires platform:admin
// (fail-closed with no JWKS); quickstart fails honestly (501) and never
// poisons quickstartInitialized; bootstrap holds the guard mutex.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutesReload_FailClosedWithoutJWKS(t *testing.T) {
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gateway/routes/reload", nil)
	rr := httptest.NewRecorder()

	// Entry through ServeHTTP (the mux path that carries the gate);
	// jwks == nil must fail closed with 403.
	gw.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("reload without JWKS: got %d want 403 (#110)", rr.Code)
	}
}

func TestQuickstart_Honest501AndNoFlagPoison(t *testing.T) {
	quickstartMu.Lock()
	quickstartInitialized = false // earlier tests may leave it set
	quickstartMu.Unlock()
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/quickstart",
		strings.NewReader(`{"admin_username":"a","admin_password":"password123","admin_email":"a@b.c"}`))
	rr := httptest.NewRecorder()
	gw.handleQuickstart(rr, req)

	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("quickstart: got %d want 501 (#111)", rr.Code)
	}
	quickstartMu.RLock()
	flag := quickstartInitialized
	quickstartMu.RUnlock()
	if flag {
		t.Fatalf("quickstart must never set quickstartInitialized (#111)")
	}
}
