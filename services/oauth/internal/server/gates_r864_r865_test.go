package server

// (#864/#865 R65) companion pins:
//   - oauth-2-1-audit / introspection-stats / jwks rotation-status are
//     gate-family members (#862 was the third; these three were the 4th-6th)
//   - consent receipt read requires ownership (the revoke sibling's
//     R-cron P1-3 BOLA fix now covers the read leg too)

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOAuth21Audit_AdminGate_R864(t *testing.T) {
	h := handleOAuth21Audit(nil) // gate fires before the service is touched
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil)
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated caller must get 403, got %d", w.Code)
	}
}

func TestIntrospectionStats_GateAndHonest501_R864(t *testing.T) {
	w := httptest.NewRecorder()
	handleIntrospectionStats(w, httptest.NewRequest(http.MethodGet, "/api/v1/oauth/introspection/stats", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated caller must get 403, got %d", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/introspection/stats", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w = httptest.NewRecorder()
	handleIntrospectionStats(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("gated caller must get honest 501 (fabricated stats retired), got %d", w.Code)
	}
}

func TestJWKSRotationStatus_PlatformAdminGate_R864(t *testing.T) {
	w := httptest.NewRecorder()
	handleJWKSRotationStatusWithKP(w, httptest.NewRequest(http.MethodGet, "/api/v1/oauth/jwks/rotation-status", nil), nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated caller must get 403, got %d", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/jwks/rotation-status", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // rotate is platform-level policy
	w = httptest.NewRecorder()
	handleJWKSRotationStatusWithKP(w, req, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin must NOT pass the platform gate (rotate-sibling policy), got %d", w.Code)
	}
}

func TestConsentReceipt_Ownership_R865(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consent/00000000-0000-0000-0000-000000000009/receipt", nil)
	w := httptest.NewRecorder()
	handleConsentReceipt(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing X-User-ID must 401 (sibling revoke shape), got %d", w.Code)
	}

	// Foreign receipt in the cache: an authenticated caller must not read it.
	const cid = "00000000-0000-0000-0000-000000000009"
	receiptCache.Store(cid, &ConsentReceipt{ID: cid, UserID: "user-victim"})
	defer receiptCache.Delete(cid)
	req.Header.Set("X-User-ID", "user-attacker")
	w = httptest.NewRecorder()
	handleConsentReceipt(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("non-owner must get 404 (no existence oracle), got %d", w.Code)
	}

	req.Header.Set("X-User-ID", "user-victim")
	w = httptest.NewRecorder()
	handleConsentReceipt(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner must still read the receipt, got %d", w.Code)
	}
}
