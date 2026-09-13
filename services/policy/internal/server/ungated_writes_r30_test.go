package httpserver

// (#589 R30) three policy write endpoints had zero scope gates while every
// sibling write path gates: resource-acl minted persistent allow-ACLs for any
// authenticated member, privileged-access/revoke WIPED the whole registry
// (then reported a fabricated count), review-exemptions forged governance
// records with client-chosen ExemptedBy. Pins: member 403 / admin passes;
// revoke removes exactly the matched accounts and counts them honestly;
// ExemptedBy comes from the identity header.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func req589(method, target string, body string, admin bool) *http.Request {
	var rd *strings.Reader
	if body == "" {
		rd = strings.NewReader("")
	} else {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	if admin {
		req.Header.Set("X-Scopes", "tenant:admin")
	}
	return req
}

func TestResourceACL_PostRequiresAdmin(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	w := httptest.NewRecorder()
	s.handleResourceACL(w, req589(http.MethodPost, "/api/v1/policies/resource-acl",
		`{"resource_path":"/admin/*","principal":"user:self"}`, false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("member must be 403, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPrivilegedAccess_BothMethodsRequireAdmin(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	w := httptest.NewRecorder()
	s.handlePrivilegedAccess(w, req589(http.MethodGet, "/api/v1/policies/privileged-access", "", false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("member GET must be 403, got %d", w.Code)
	}
	w2 := httptest.NewRecorder()
	s.handlePrivilegedAccess(w2, req589(http.MethodPost, "/api/v1/policies/privileged-access/revoke",
		`{"user_ids":["u-001"]}`, false))
	if w2.Code != http.StatusForbidden {
		t.Fatalf("member POST must be 403, got %d", w2.Code)
	}
}

func TestPrivilegedAccess_RevokeRemovesMatchedOnly(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	w := httptest.NewRecorder()
	s.handlePrivilegedAccess(w, req589(http.MethodPost, "/api/v1/policies/privileged-access/revoke",
		`{"user_ids":["u-001"]}`, true))
	if w.Code != http.StatusOK {
		t.Fatalf("admin revoke must pass, got %d: %s", w.Code, w.Body.String())
	}
	// honest count: only u-001 matched (u-004 survives)
	if !strings.Contains(w.Body.String(), `"revoked_count":1`) {
		t.Fatalf("revoked_count must be actual matches (1), body: %s", w.Body.String())
	}
	paMu.RLock()
	defer paMu.RUnlock()
	if len(paAccounts) != 1 || paAccounts[0].UserID != "u-004" {
		t.Fatalf("registry must keep unmatched accounts, got %d", len(paAccounts))
	}
}

func TestReviewExemptions_PostDeleteRequireAdmin(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	w := httptest.NewRecorder()
	s.handleReviewExemptions(w, req589(http.MethodPost, "/api/v1/policies/access-review-exemptions",
		`{"Role":"tenant-admin"}`, false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("member POST must be 403, got %d", w.Code)
	}
	w2 := httptest.NewRecorder()
	s.handleReviewExemptions(w2, req589(http.MethodDelete, "/api/v1/policies/access-review-exemptions/exm-x", "", false))
	if w2.Code != http.StatusForbidden {
		t.Fatalf("member DELETE must be 403, got %d", w2.Code)
	}
}

func TestReviewExemptions_ExemptedByFromIdentity(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	req := req589(http.MethodPost, "/api/v1/policies/access-review-exemptions",
		`{"Role":"auditor","ExemptedBy":"attacker-forged"}`, true)
	req.Header.Set("X-User-ID", "user-real-1")
	w := httptest.NewRecorder()
	s.handleReviewExemptions(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("admin POST must pass, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "attacker-forged") {
		t.Fatal("client-supplied ExemptedBy must be overridden by the identity header")
	}
	if !strings.Contains(w.Body.String(), "user-real-1") {
		t.Fatalf("ExemptedBy must be the JWT identity, body: %s", w.Body.String())
	}
}
