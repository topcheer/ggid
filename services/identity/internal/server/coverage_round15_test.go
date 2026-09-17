package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestHandleCertificationStatus(t *testing.T) {
	h := NewHTTPHandler(nil)
	userID := uuid.MustParse("00000000-0000-0000-0000-000000000001")

	t.Run("GET returns certification status", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+userID.String()+"/certification-status", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body["status"] != "current" {
			t.Fatalf("expected status current, got %v", body["status"])
		}
	})

	t.Run("POST returns method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+userID.String()+"/certification-status", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rec.Code)
		}
	})
}

func TestHandleManagementChain(t *testing.T) {
	h := NewHTTPHandler(nil)
	userID := uuid.MustParse("00000000-0000-0000-0000-000000000001")

	t.Run("GET returns honest 501", func(t *testing.T) {
		// (#53 cluster, R55) the fabricated chain (next_approver u-mgr +
		// escalation_path routing semantics) was replaced by an honest
		// not-implemented response.
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+userID.String()+"/management-chain", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("expected 501, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("POST returns method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+userID.String()+"/management-chain", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rec.Code)
		}
	})
}

func TestReassignUser(t *testing.T) {
	h := NewHTTPHandler(nil)
	userID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	ctx := context.Background()

	t.Run("POST reassigns user", func(t *testing.T) {
		payload := map[string]string{
			"new_org":     "org-2",
			"new_role":    "analyst",
			"new_manager": "mgr-99",
		}
		data, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+userID.String()+"/reassign", bytes.NewReader(data))
		rec := httptest.NewRecorder()
		h.reassignUser(ctx, userID, rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body["new_org"] != "org-2" {
			t.Fatalf("expected org-2, got %v", body["new_org"])
		}
	})

	t.Run("GET method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+userID.String()+"/reassign", nil)
		rec := httptest.NewRecorder()
		h.reassignUser(ctx, userID, rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rec.Code)
		}
	})

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+userID.String()+"/reassign", bytes.NewReader([]byte("not-json")))
		rec := httptest.NewRecorder()
		h.reassignUser(ctx, userID, rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})
}

func TestHandleGDPRExport(t *testing.T) {
	h := NewHTTPHandler(nil)

	t.Run("POST returns honest 501 (#808 R42)", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/gdpr/export", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		// (#808 R42) the route used to return a 202 with fully fabricated
		// data (someone else's user id, invented counts) while silently
		// dropping the Art.15/20 request. Honest 501 now; the real export
		// lives at /api/v1/users/{id}/data-export.
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("expected 501, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "data-export") {
			t.Fatalf("error should point at the real implementation, got: %s", rec.Body.String())
		}
	})

	t.Run("GET returns method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/gdpr/export", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", rec.Code)
		}
	})
}

// (#814 R44) data-export must sit behind the owner-or-admin predicate like
// avatar/timeline: the GDPR Art.15 dump returns the target user's full PII
// and previously had zero identity checks on the bare mux.
func TestUserDataExport_OwnerGate_R814(t *testing.T) {
	h := NewHTTPHandler(nil)
	uid := uuid.MustParse("00000000-0000-0000-0000-000000000123")

	get := func(userHeader, scopes string) int {
		// The gate runs in the /users/{id} dispatcher before dataExport; a
		// plain GetByID request through ServeHTTP reaches the same predicate
		// block, so we exercise the dispatcher with the export action.
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+uid.String()+"/data-export", nil)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		if userHeader != "" {
			req.Header.Set("X-User-ID", userHeader)
		}
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	if c := get("00000000-0000-0000-0000-000000000999", ""); c != http.StatusForbidden {
		t.Errorf("non-owner non-admin: expected 403, got %d", c)
	}
	if c := get(uid.String(), ""); c == http.StatusForbidden {
		t.Errorf("owner must not be 403 (got %d)", c)
	}
	if c := get("00000000-0000-0000-0000-000000000999", "tenant:admin"); c == http.StatusForbidden {
		t.Errorf("admin must not be 403 (got %d)", c)
	}
}
