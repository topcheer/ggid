package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#577 R27) the NHI lifecycle surface used the in-memory
// NHILifecycleService: inventory returned literal null, orphans reported a
// false "none", decommission returned 200 {disabled:true} for ANY id.
// These pins hold the new contract: real NHIPGRepo, caller tenant, honest
// nil-pool behavior (reads degrade to empty, the WRITE fails loudly).
func TestNHIInventory_TenantAndScopeContract(t *testing.T) {
	h := &HTTPHandler{nhiPGRepo: newNHIPGRepo(nil)}

	t.Run("no admin scope is denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi", nil)
		w := httptest.NewRecorder()
		h.handleNHIInventory(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 without admin scope, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("missing tenant header is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi", nil)
		req.Header.Set("X-Scopes", "platform:admin")
		w := httptest.NewRecorder()
		h.handleNHIInventory(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 without X-Tenant-ID, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("invalid tenant header is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi", nil)
		req.Header.Set("X-Scopes", "platform:admin")
		req.Header.Set("X-Tenant-ID", "not-a-uuid")
		w := httptest.NewRecorder()
		h.handleNHIInventory(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid X-Tenant-ID, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("gated call returns honest empty array, not null", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi", nil)
		req.Header.Set("X-Scopes", "platform:admin")
		req.Header.Set("X-Tenant-ID", uuid.New().String())
		w := httptest.NewRecorder()
		h.handleNHIInventory(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		if got := strings.TrimSpace(w.Body.String()); got != "[]" {
			t.Fatalf("expected honest empty array [], got %q", got)
		}
	})
}

func TestNHIOrphans_TenantRequired(t *testing.T) {
	h := &HTTPHandler{nhiPGRepo: newNHIPGRepo(nil)}

	// (#580 R28 sa-53) admin scope gate now precedes the tenant check,
	// mirroring inventory/decommission.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi/orphans", nil)
	w := httptest.NewRecorder()
	h.handleNHIOrphans(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without admin scope, got %d: %s", w.Code, w.Body.String())
	}

	reqT := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi/orphans", nil)
	reqT.Header.Set("X-Scopes", "platform:admin")
	wT := httptest.NewRecorder()
	h.handleNHIOrphans(wT, reqT)
	if wT.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without X-Tenant-ID (scoped), got %d: %s", wT.Code, wT.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi/orphans", nil)
	req2.Header.Set("X-Scopes", "platform:admin")
	req2.Header.Set("X-Tenant-ID", uuid.New().String())
	w2 := httptest.NewRecorder()
	h.handleNHIOrphans(w2, req2)
	if w2.Code != http.StatusOK || strings.TrimSpace(w2.Body.String()) != "[]" {
		t.Fatalf("expected 200 [] for nil-pool read (degraded), got %d %q", w2.Code, w2.Body.String())
	}
}

func TestNHIDecommission_NilPoolFailsLoudly(t *testing.T) {
	h := &HTTPHandler{nhiPGRepo: newNHIPGRepo(nil)}

	// Previously ANY id got a fabricated 200 {disabled:true}. Now the
	// write on an unwired backend fails with 503 (R278 honest-fail).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/nhi/svc-123", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	h.handleNHIDecommission(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for decommission on unwired backend, got %d: %s", w.Code, w.Body.String())
	}
}
