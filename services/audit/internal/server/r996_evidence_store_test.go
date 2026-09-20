package httpserver

// (#996 R71) pins the compliance evidence store rework:
//  1. tenant bucketing: GET iterates ONLY this tenant's bucket (the old
//     flat map walked every tenant's entries under RLock - O(global N)
//     cross-tenant amplification);
//  2. response clamp at maxEvidenceListResults with an honest truncated flag;
//  3. admin gate (#826 R48 tenantAdminScopeAny canon): the face used to
//     accept writes from ANY authenticated tenant member.
//  4. the evidence-package consumer reads the same buckets.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const r996TenantA = "11111111-1111-1111-1111-111111111111"
const r996TenantB = "22222222-2222-2222-2222-222222222222"

func r996Swap(t *testing.T) {
	t.Helper()
	saved := evidenceStore
	evidenceStore = make(map[string]map[string]*ComplianceEvidence)
	t.Cleanup(func() { evidenceStore = saved })
}

func r996Post(t *testing.T, tenant, scopes, body string) *httptest.ResponseRecorder {
	t.Helper()
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence",
		strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", tenant)
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	rr := httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	return rr
}

func r996Get(t *testing.T, tenant, scopes, query string) *httptest.ResponseRecorder {
	t.Helper()
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/evidence"+query, nil)
	req.Header.Set("X-Tenant-ID", tenant)
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	rr := httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	return rr
}

// Plain authenticated member (no admin scope) must be locked out of both
// legs - the write face is admin tooling, not self-service.
func TestComplianceEvidence_AdminGate_r996(t *testing.T) {
	r996Swap(t)
	rr := r996Post(t, r996TenantA, "", `{"framework":"soc2","control_id":"CC6.1"}`)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without admin scope: got %d want 403 (#996) body=%s", rr.Code, rr.Body.String())
	}
	rr = r996Get(t, r996TenantA, "", "")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("GET without admin scope: got %d want 403 (#996)", rr.Code)
	}
	// tenant:admin qualifies (tenant-scoped data); plain member scope does not
	rr = r996Post(t, r996TenantA, "profile", `{"framework":"soc2","control_id":"CC6.1"}`)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST with plain member scope: got %d want 403 (#996)", rr.Code)
	}
	rr = r996Post(t, r996TenantA, "tenant:admin", `{"framework":"soc2","control_id":"CC6.1"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST with tenant:admin: got %d want 201 (#996) body=%s", rr.Code, rr.Body.String())
	}
}

// Bucket isolation + the clamp: tenant A's entries are invisible to
// tenant B, and a tenant with more than the cap gets exactly the cap back
// plus truncated=true.
func TestComplianceEvidence_BucketIsolationAndClamp_r996(t *testing.T) {
	r996Swap(t)
	for i := 0; i < maxEvidenceListResults+7; i++ {
		rr := r996Post(t, r996TenantA, "tenant:admin",
			fmt.Sprintf(`{"framework":"soc2","control_id":"CC6.%d"}`, i))
		if rr.Code != http.StatusCreated {
			t.Fatalf("seed POST %d: %d %s", i, rr.Code, rr.Body.String())
		}
	}
	rr := r996Post(t, r996TenantB, "tenant:admin", `{"framework":"soc2","control_id":"B.1"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("tenant B seed: %d", rr.Code)
	}

	rr = r996Get(t, r996TenantA, "tenant:admin", "")
	var resp struct {
		Evidence  []json.RawMessage `json:"evidence"`
		Count     int               `json:"count"`
		Truncated bool              `json:"truncated"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode GET: %v (%s)", err, rr.Body.String())
	}
	if resp.Count != maxEvidenceListResults || !resp.Truncated {
		t.Fatalf("tenant A GET: count=%d truncated=%v, want %d/true (#996)", resp.Count, resp.Truncated, maxEvidenceListResults)
	}
	for _, raw := range resp.Evidence {
		if strings.Contains(string(raw), r996TenantB) {
			t.Fatalf("tenant A response leaked tenant B entry (#996)")
		}
	}

	rr = r996Get(t, r996TenantB, "tenant:admin", "")
	if !strings.Contains(rr.Body.String(), `"count":1`) {
		t.Fatalf("tenant B GET must see only its own bucket entry: %s", rr.Body.String())
	}

	// bucket shape itself: flat growth is gone
	evidenceMu.RLock()
	buckets := len(evidenceStore)
	evidenceMu.RUnlock()
	if buckets != 2 {
		t.Fatalf("store should hold exactly 2 tenant buckets, got %d", buckets)
	}
}
