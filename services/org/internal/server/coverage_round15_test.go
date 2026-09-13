package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrgServer_AccessMatrix(t *testing.T) {
	mux := newTestOrgMux()

	// (#576 R27) access-matrix used to answer ANY org UUID with a
	// fabricated formula grid before any gate. New contract mirrors the
	// #372 R179 teams-export pins: unauthenticated -> 403, gated caller
	// -> honest EMPTY matrix (no store exists yet), bad uuid -> 400.
	t.Run("GET without tenant is denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-matrix", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 without verified tenant, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("GET with bad org uuid is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/not-a-uuid/access-matrix", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unparsable org id, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("GET with tenant returns honest empty matrix", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-matrix", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		if strings.Contains(body, "Engineering") {
			t.Fatalf("fabricated department data must be gone, got: %s", body)
		}
	})

	t.Run("POST returns 405", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-matrix", nil)
		req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rr.Code)
		}
	})
}

// (#576 R27) access-report got the same gate-first + honest-empty
// treatment as access-matrix but initially shipped without its own pin
// (sa-51 completeness check). Mirrors the matrix pins: 403 without
// tenant, 400 on bad uuid, 200 honest empty, CSV header uses the PARSED
// uuid (was: raw path segment interpolated into Content-Disposition).
func TestOrgServer_AccessReport(t *testing.T) {
	mux := newTestOrgMux()

	t.Run("GET without tenant is denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-report", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 without verified tenant, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("GET with bad org uuid is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/not-a-uuid/access-report", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unparsable org id, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("GET json returns honest empty report", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-report", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		if strings.Contains(body, "u-001") || strings.Contains(body, "jsmith") {
			t.Fatalf("fabricated report rows must be gone, got: %s", body)
		}
		if !strings.Contains(body, "\"total_users\":0") {
			t.Fatalf("expected honest zero users, got: %s", body)
		}
	})

	t.Run("GET csv names the file from the parsed uuid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/access-report?format=csv", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		cd := rr.Header().Get("Content-Disposition")
		if !strings.Contains(cd, "550e8400-e29b-41d4-a716-446655440001") {
			t.Fatalf("Content-Disposition must carry the parsed uuid, got %q", cd)
		}
	})
}

func TestOrgServer_TeamsExport(t *testing.T) {
	mux := newTestOrgMux()

	// (#372 R179) the export endpoint used to return fabricated demo rows
	// with zero gates; the regression pins the NEW honest contract:
	// unauthenticated -> 403 (ownership gate), authenticated -> real
	// store data (empty for a foreign org, CSV still CSV).
	t.Run("GET without tenant is denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/teams/export", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 without verified tenant, got %d: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("GET CSV with tenant returns CSV", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/teams/export?format=csv", nil)
		req.Header.Set("X-Tenant-ID", testTenantID)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		ct := rr.Header().Get("Content-Type")
		if ct != "text/csv" {
			t.Fatalf("expected text/csv, got %s", ct)
		}
		if strings.Contains(rr.Body.String(), "jane@example.com") {
			t.Fatal("fabricated demo row leaked into export")
		}
	})

	t.Run("POST returns 405", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/organizations/550e8400-e29b-41d4-a716-446655440001/teams/export", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rr.Code)
		}
	})
}

func TestOrgServer_MembershipTrends(t *testing.T) {
	mux := newTestOrgMux()

	t.Run("GET returns trends", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/org/stats/membership-trends", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
	})
}
