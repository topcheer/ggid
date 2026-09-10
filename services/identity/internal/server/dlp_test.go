package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestEvaluateDLP_BlockCoreByNonAdmin(t *testing.T) {
	policies := []*DLPPolicy{
		{Name: "Block core export", Trigger: "export", Action: "block", Enabled: true,
			Conditions: map[string]any{"and": []any{
				map[string]any{"$data.classification": "core"},
				map[string]any{"$user.role": map[string]any{"$ne": "admin"}},
			}}},
	}
	result := EvaluateDLP(policies, "export", "audit_events", "core", "viewer")
	if !result.Matched || result.Action != "block" {
		t.Errorf("expected matched+block, got matched=%v action=%s", result.Matched, result.Action)
	}
}

func TestEvaluateDLP_AllowAdminExportCore(t *testing.T) {
	// (#462 R258) vocabulary updated to the gateway-derived platform:admin
	// (the bare "admin" literal is dead - the gateway never emits it); the
	// test's intent is unchanged: an admin excluded by the tenant policy
	// must not be blocked.
	policies := []*DLPPolicy{
		{Name: "Block core export", Trigger: "export", Action: "block", Enabled: true,
			Conditions: map[string]any{"and": []any{
				map[string]any{"$data.classification": "core"},
				map[string]any{"$user.role": map[string]any{"$ne": "platform:admin"}},
			}}},
	}
	result := EvaluateDLP(policies, "export", "audit_events", "core", "platform:admin")
	if result.Matched && result.Action == "block" {
		t.Error("platform admin should not be blocked from core export")
	}
}

func TestEvaluateDLP_DefaultBlockCore(t *testing.T) {
	result := EvaluateDLP([]*DLPPolicy{}, "export", "audit_events", "core", "viewer")
	if !result.Matched || result.Action != "block" {
		t.Error("core data should default to block for non-admin")
	}
}

func TestEvaluateDLP_DefaultMaskImportant(t *testing.T) {
	result := EvaluateDLP([]*DLPPolicy{}, "download", "user_attribute", "important", "viewer")
	if !result.Matched || result.Action != "mask" {
		t.Error("important data should default to mask")
	}
}

func TestEvaluateDLP_DefaultLogGeneral(t *testing.T) {
	result := EvaluateDLP([]*DLPPolicy{}, "api_call", "config", "general", "viewer")
	if result.Matched {
		t.Error("general data should not match (log only)")
	}
}

func TestDLPRepo_NilPool(t *testing.T) {
	repo := newDLPRepo(nil)
	policies, err := repo.List(nil, uuid.Nil)
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(policies) != 0 {
		t.Error("nil pool should return empty")
	}
}

// (#203 R79) a stored classification the evaluator does not recognize must
// NOT silently fail open. Before the fix, 'Core' (wrong case) or
// 'restricted' hit the default branch and returned log-only - enforcement
// silently disabled. Now the default is fail-closed (block), while the
// legitimate 'general' tier keeps its log-only behavior.
func TestEvaluateDLP_UnknownClassificationFailsClosed(t *testing.T) {
	for _, cls := range []string{"Core", "restricted", " pii ", ""} {
		result := EvaluateDLP([]*DLPPolicy{}, "export", "audit_events", cls, "viewer")
		if !result.Matched || result.Action != "block" {
			t.Errorf("#203: classification %q must fail closed (block), got matched=%v action=%s", cls, result.Matched, result.Action)
		}
	}
	// The valid 'general' tier stays log-only.
	if r := EvaluateDLP([]*DLPPolicy{}, "export", "audit_events", "general", "viewer"); r.Matched {
		t.Errorf("general must remain log-only, got action=%s", r.Action)
	}
}

// (#203 R79) write-path allowlist: an unknown classification/cross_border
// is rejected 400 BEFORE the repo is touched (handler constructed with a
// nil repo - reaching the store would panic, proving validation fires).
func TestDataGov_ClassificationAllowlist(t *testing.T) {
	h := &HTTPHandler{} // dataGovRepo nil on purpose

	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/data-governance/classifications",
		strings.NewReader(`{"resource_type":"doc","resource_id":"d1","classification":"Core"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#R198 #392) mutations are admin-gated now
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()
	h.handleDataGovernance(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("#203: 'Core' must be rejected 400, got %d (body %s)", w.Code, w.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/identity/data-governance/classifications",
		strings.NewReader(`{"resource_type":"doc","resource_id":"d1","cross_border":"sometimes"}`))
	req2.Header.Set("X-Scopes", "platform:admin") // (#R198 #392)
	req2 = req2.WithContext(ggidtenant.WithContext(req2.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w2 := httptest.NewRecorder()
	h.handleDataGovernance(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("#203: bad cross_border must be rejected 400, got %d", w2.Code)
	}
}

// (#462 R258) default-action bypass takes the gateway-derived vocabulary:
// platform:admin bypasses defaults; the dead "admin" literal no longer does.
func TestEvaluateDLP_PlatformAdminBypassesDefaults(t *testing.T) {
	if r := EvaluateDLP([]*DLPPolicy{}, "export", "audit_events", "core", "platform:admin"); r.Matched && r.Action == "block" {
		t.Error("platform:admin must bypass the core default block")
	}
	if r := EvaluateDLP([]*DLPPolicy{}, "download", "user_attribute", "important", "platform:admin"); r.Matched && r.Action == "mask" {
		t.Error("platform:admin must bypass the important default mask")
	}
	// Dead vocab: the gateway never emits bare "admin" - it must not bypass.
	if r := EvaluateDLP([]*DLPPolicy{}, "export", "audit_events", "core", "admin"); !r.Matched || r.Action != "block" {
		t.Errorf("bare admin literal must hit the default block, got matched=%v action=%s", r.Matched, r.Action)
	}
}
