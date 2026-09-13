package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#569 D2 R324) parseUUIDStrict pins the strict tri-state that replaced
// the swallowed-error parseUUIDSafe (garbage used to flow uuid.Nil into
// delegation writes).
func TestParseUUIDStrict_R324(t *testing.T) {
	if _, err := parseUUIDStrict("not-a-uuid"); err == nil {
		t.Fatal("garbage accepted (#569 D2 R324)")
	}
	if _, err := parseUUIDStrict(""); err == nil {
		t.Fatal("empty accepted (#569 D2 R324)")
	}
	id, err := parseUUIDStrict("  6ba7b810-9dad-11d1-80b4-00c04fd430c8  ")
	if err != nil || id.String() != "6ba7b810-9dad-11d1-80b4-00c04fd430c8" {
		t.Fatalf("valid+trimmed rejected: %v %s (#569 D2 R324)", err, id)
	}
}

// (#569 D2 R324) the delegation create path must 400/401 on malformed
// identity/tenant/delegatee instead of silently persisting Nil UUIDs.
// The strict-parse guards fire BEFORE any policySvc use, so a zero-value
// server is sufficient.
func TestHandleDelegate_StrictParse_R324(t *testing.T) {
	s := &HTTPServer{}
	post := func(body, userID, tenant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/delegations", strings.NewReader(body))
		req.Header.Set("X-Scopes", "tenant:admin")
		if userID != "" {
			req.Header.Set("X-User-ID", userID)
		}
		if tenant != "" {
			req.Header.Set("X-Tenant-ID", tenant)
		}
		rr := httptest.NewRecorder()
		s.handleDelegate(rr, req)
		return rr
	}

	if rr := post(`{"delegatee_id":"6ba7b810-9dad-11d1-80b4-00c04fd430c8","permissions":["a"],"max_duration_hours":1}`, "garbage-id", "6ba7b810-9dad-11d1-80b4-00c04fd430c8"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("garbage X-User-ID: got %d want 401 (#569 D2 R324)", rr.Code)
	}
	if rr := post(`{"delegatee_id":"6ba7b810-9dad-11d1-80b4-00c04fd430c8","permissions":["a"],"max_duration_hours":1}`, "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "garbage-tenant"); rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-Tenant-ID: got %d want 400 (#569 D2 R324)", rr.Code)
	}
	if rr := post(`{"delegatee_id":"garbage","permissions":["a"],"max_duration_hours":1}`, "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "6ba7b810-9dad-11d1-80b4-00c04fd430c8"); rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage delegatee_id: got %d want 400 (#569 D2 R324)", rr.Code)
	}
}
