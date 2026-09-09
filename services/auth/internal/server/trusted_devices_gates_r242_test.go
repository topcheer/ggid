package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#454 R242) admin arms are tenant-bounded: a tenant admin sees/deletes only
// their own tenant's entries; platform admins see all; non-admins unchanged.
func withTenantCtx(r *http.Request, tenantID string) *http.Request {
	tid, _ := uuid.Parse(tenantID)
	tc := &ggidtenant.Context{TenantID: tid}
	return r.WithContext(ggidtenant.WithContext(context.Background(), tc))
}

func TestTrustedDevices_TenantAdminBounded(t *testing.T) {
	h := &Handler{}
	// seed: two entries, different tenants
	t1 := "11111111-1111-1111-1111-111111111111"
	t2 := "22222222-2222-2222-2222-222222222222"
	trustedDeviceMu.Lock()
	trustedDevices["d1"] = &TrustedDevice{DeviceID: "d1", UserID: "u1", TenantID: t1}
	trustedDevices["d2"] = &TrustedDevice{DeviceID: "d2", UserID: "u2", TenantID: t2}
	trustedDeviceMu.Unlock()
	defer func() {
		trustedDeviceMu.Lock()
		delete(trustedDevices, "d1")
		delete(trustedDevices, "d2")
		trustedDeviceMu.Unlock()
	}()

	// tenant admin of t1, no user_id filter: must see ONLY d1
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/devices/trusted", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req = withTenantCtx(req, t1)
	w := httptest.NewRecorder()
	h.handleTrustedDevices(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	body := w.Body.String()
	if !tdContains(body, `"d1"`) {
		t.Error("tenant admin must see own-tenant device d1")
	}
	if tdContains(body, `"d2"`) {
		t.Error("tenant admin must NOT see other-tenant device d2")
	}

	// platform admin: sees both
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/devices/trusted", nil)
	req2.Header.Set("X-Scopes", "platform:admin")
	req2 = withTenantCtx(req2, t1)
	w2 := httptest.NewRecorder()
	h.handleTrustedDevices(w2, req2)
	if !tdContains(w2.Body.String(), `"d2"`) {
		t.Error("platform admin must see d2")
	}

	// tenant admin of t1 deleting t2's device: 403
	req3 := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/devices/trusted/d2", nil)
	req3.Header.Set("X-Scopes", "tenant:admin")
	req3 = withTenantCtx(req3, t1)
	w3 := httptest.NewRecorder()
	h.handleTrustedDevices(w3, req3)
	if w3.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant delete: got %d want 403", w3.Code)
	}
	// cleanup survived (d2 not deleted)
	trustedDeviceMu.RLock()
	_, alive := trustedDevices["d2"]
	trustedDeviceMu.RUnlock()
	if !alive {
		t.Error("d2 must survive a rejected cross-tenant delete")
	}
}

func tdContains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || tdIndexOf(s, sub) >= 0)
}

func tdIndexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
