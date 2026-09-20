package httpserver

// (#151/#152/#153 R61) Regressions for the data-validation/concurrency
// round: webhook PUT must never leak the global mutex on the missing-tenant
// path (one header-less PUT used to wedge the whole webhook subsystem), the
// compliance evidence family must be tenant-scoped, and the three audit
// global configs must reject poison values before the swap.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	r61TenantA = "11111111-1111-1111-1111-111111111111"
	r61TenantB = "22222222-2222-2222-2222-222222222222"
)

// (#151) PUT without X-Tenant-ID returns 403 AND releases the mutex - the
// follow-up GET must complete. If the lock were leaked again this test
// would hang until the -timeout kills the run (which is the detection).
func TestWebhooksPUT_MissingTenant_NoMutexLeak(t *testing.T) {
	saved := globalAlertWebhooks.webhooks
	globalAlertWebhooks.webhooks = []map[string]any{
		{"id": "whk_test_1", "tenant_id": r61TenantA, "url": "https://example.com/hook", "events": []string{"x"}, "active": true},
	}
	defer func() { globalAlertWebhooks.webhooks = saved }()

	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/webhooks/whk_test_1",
		strings.NewReader(`{"name":"n"}`))
	rr := httptest.NewRecorder()
	s.handleWebhooksList(rr, req)
	if rr.Code != http.StatusBadRequest {
		// (#688 R65) missing tenant is now 400 (invalid tenant context,
		// SAML-ACS canon) instead of the #151-era 403; mutex-leak scope below unchanged.
		t.Fatalf("PUT without tenant: got %d want 400 (#688)", rr.Code)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		get := httptest.NewRequest(http.MethodGet, "/api/v1/webhooks", nil)
		get.Header.Set("X-Tenant-ID", r61TenantA)
		gr := httptest.NewRecorder()
		s.handleWebhooksList(gr, get)
		if gr.Code != http.StatusOK {
			t.Errorf("GET after header-less PUT: got %d want 200 (#151 mutex leak)", gr.Code)
		}
	}()
	select {
	case <-done:
		// mutex was released - regression fixed
	case <-time.After(5 * time.Second):
		t.Fatal("GET blocked >5s after header-less PUT: globalAlertWebhooks.mu leaked (#151 deadlock regression)")
	}
}

// (#151) PUT response must serialize a copy, not the live shared map; a
// valid PUT still returns 200 with the updated fields.
func TestWebhooksPUT_Valid_ReturnsCopy(t *testing.T) {
	saved := globalAlertWebhooks.webhooks
	globalAlertWebhooks.webhooks = []map[string]any{
		{"id": "whk_test_2", "tenant_id": r61TenantA, "url": "https://example.com/hook", "events": []string{"x"}, "active": true},
	}
	defer func() { globalAlertWebhooks.webhooks = saved }()

	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/webhooks/whk_test_2",
		strings.NewReader(`{"name":"renamed"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	rr := httptest.NewRecorder()
	s.handleWebhooksList(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT valid: got %d want 200 (#151): %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "renamed") {
		t.Fatalf("PUT response should carry the update (#151): %s", rr.Body.String())
	}
}

// (#152) compliance evidence is tenant-scoped and validates input.
func TestComplianceEvidence_TenantScopingAndValidation(t *testing.T) {
	saved := evidenceStore
	evidenceStore = make(map[string]map[string]*ComplianceEvidence) // (#996 R71) tenant-bucketed
	defer func() { evidenceStore = saved }()

	s := &HTTPServer{}

	// No tenant: 400 (resolveValidatedTenant's missing-header convention).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence",
		strings.NewReader(`{"framework":"soc2","control_id":"CC6.1"}`))
	rr := httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST without tenant: got %d want 400 (#152)", rr.Code)
	}

	// Tenant A creates evidence.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence",
		strings.NewReader(`{"framework":"soc2","control_id":"CC6.1"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	req.Header.Set("X-Scopes", "tenant:admin") // (#996 R71) admin gate
	rr = httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST tenant A: got %d want 201 (#152): %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), r61TenantA) {
		t.Fatalf("created evidence must carry tenant_id (#152): %s", rr.Body.String())
	}

	// Tenant B sees none of tenant A's evidence.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/evidence", nil)
	req.Header.Set("X-Tenant-ID", r61TenantB)
	req.Header.Set("X-Scopes", "tenant:admin") // (#996 R71) admin gate
	rr = httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"count":0`) {
		t.Fatalf("GET tenant B must see zero of tenant A's evidence (#152): %d %s", rr.Code, rr.Body.String())
	}

	// Invalid status enum: 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence",
		strings.NewReader(`{"framework":"soc2","control_id":"CC6.1","status":"bogus"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	req.Header.Set("X-Scopes", "tenant:admin") // (#996 R71) admin gate
	rr = httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST bogus status: got %d want 400 (#152)", rr.Code)
	}
}

// (#152) attachments are tenant-stamped and size-bounded.
func TestEvidenceAttachments_TenantAndBounds(t *testing.T) {
	saved := evidenceAttachmentStore.data
	evidenceAttachmentStore.data = make(map[string][]evidenceAttachment)
	defer func() { evidenceAttachmentStore.data = saved }()

	s := &HTTPServer{}

	// Tenant A attaches.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/ev-1/attach",
		strings.NewReader(`{"filename":"a.pdf","size_bytes":1024}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	rr := httptest.NewRecorder()
	s.handleEvidenceAttachments(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("attach tenant A: got %d want 201 (#152): %s", rr.Code, rr.Body.String())
	}

	// Tenant B lists the same evidence id: sees none of tenant A's rows.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/evidence/ev-1/attachments", nil)
	req.Header.Set("X-Tenant-ID", r61TenantB)
	rr = httptest.NewRecorder()
	s.handleEvidenceAttachments(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"total":0`) {
		t.Fatalf("tenant B must see zero attachments (#152): %d %s", rr.Code, rr.Body.String())
	}

	// Negative size_bytes: 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/ev-1/attach",
		strings.NewReader(`{"filename":"a.pdf","size_bytes":-5}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	rr = httptest.NewRecorder()
	s.handleEvidenceAttachments(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("attach negative size: got %d want 400 (#152)", rr.Code)
	}
}

// (#152 sa-10 follow-up) evidence-package export must not leak other
// tenants' evidence items (the loop had no tenant predicate).
func TestEvidencePackage_TenantFilter(t *testing.T) {
	saved := evidenceStore
	evidenceStore = make(map[string]map[string]*ComplianceEvidence) // (#996 R71) tenant-bucketed
	defer func() { evidenceStore = saved }()

	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence",
		strings.NewReader(`{"framework":"soc2","control_id":"CC6.1"}`))
	req.Header.Set("X-Tenant-ID", r61TenantA)
	req.Header.Set("X-Scopes", "tenant:admin") // (#996 R71) admin gate
	rr := httptest.NewRecorder()
	s.handleComplianceEvidence(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("setup POST: got %d (#152)", rr.Code)
	}

	get := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/evidence-package?framework=soc2", nil)
	get.Header.Set("X-Tenant-ID", r61TenantB)
	gr := httptest.NewRecorder()
	s.handleEvidencePackage(gr, get)
	if gr.Code != http.StatusOK {
		t.Fatalf("package GET tenant B: got %d (#152): %s", gr.Code, gr.Body.String())
	}
	// The response embeds the static SOC2 control catalog (which contains
	// CC6.1 by design) - the isolation assertion is on the evidence array:
	// tenant B's package must carry no evidence items at all.
	body := gr.Body.String()
	if strings.Contains(body, r61TenantA) || !strings.Contains(body, `"evidence":null`) {
		if len(body) > 400 {
			body = body[:400]
		}
		t.Fatalf("package for tenant B must have an empty evidence array, no tenant A data (#152): %s", body)
	}
}

// (#153) hash chain config rejects md5 / negative numerics; valid swap OK.
func TestHashChainConfig_Validation(t *testing.T) {
	saved := *globalAuditHashChainConfig
	defer func() {
		hashChainConfigMu.Lock()
		*globalAuditHashChainConfig = saved
		hashChainConfigMu.Unlock()
	}()

	s := &HTTPServer{}
	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/hash-chain/config", strings.NewReader(body))
		req.Header.Set("X-Scopes", "platform:admin") // (#643 R49) PUT is admin-gated
		rr := httptest.NewRecorder()
		s.handleAuditHashChainConfig(rr, req)
		return rr
	}

	if rr := put(`{"chain_algorithm":"md5","anchor_interval_blocks":10,"checkpoint_frequency":5,"retention_proof_count":5}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("md5 must be rejected (#153): %d %s", rr.Code, rr.Body.String())
	}
	if rr := put(`{"chain_algorithm":"sha256","anchor_interval_blocks":10,"checkpoint_frequency":0,"retention_proof_count":5}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("checkpoint_frequency 0 must be rejected (#153): %d", rr.Code)
	}
	if rr := put(`{"chain_algorithm":"sha256","anchor_interval_blocks":10,"checkpoint_frequency":5,"retention_proof_count":-1}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("negative retention_proof_count must be rejected (#153): %d", rr.Code)
	}
	if rr := put(`{"chain_algorithm":"sha512","anchor_interval_blocks":10,"checkpoint_frequency":5,"retention_proof_count":5,"tamper_detection_mode":"continuous"}`); rr.Code != http.StatusOK {
		t.Fatalf("valid config must be accepted (#153): %d %s", rr.Code, rr.Body.String())
	}
}

// (#153) alert evaluation config bounds; compliance config retention bounds.
func TestGlobalConfigs_Validation(t *testing.T) {
	s := &HTTPServer{}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/alert-evaluation/config", // (#635 R46) PUT is admin-gated now
		strings.NewReader(`{"evaluation_interval_seconds":0}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#635 R46) PUT is admin-gated
	rr := httptest.NewRecorder()
	s.handleAlertEvaluationConfig(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("eval interval 0 must be rejected (#153): %d %s", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/audit/alert-evaluation/config",
		strings.NewReader(`{"evaluation_interval_seconds":60,"correlation_window_minutes":30,"dedup_strategy":"nope"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#635 R46)
	rr = httptest.NewRecorder()
	s.handleAlertEvaluationConfig(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad dedup_strategy must be rejected (#153): %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/audit/compliance/config",
		strings.NewReader(`{"retention_per_category":{"restricted":-5}}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#635 R46)
	rr = httptest.NewRecorder()
	s.handleComplianceConfig(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("negative retention must be rejected (#153): %d %s", rr.Code, rr.Body.String())
	}
}
