package httpserver

// (#73/#74 R34) Regression tests: policy PUT must not destroy the row on a
// validation failure (old delete-before-recreate), and the unified PDP must
// fail CLOSED when an evaluator goroutine panics.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
)

func newR34Req(method, path, body string) *http.Request {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("X-Tenant-ID", testTenantHeader)
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000001")
	return req
}

func TestPolicyPUT_InvalidEffectDoesNotDestroyPolicy(t *testing.T) {
	newTestHarness()
	w := doReq("POST", "/api/v1/policies",
		`{"name":"keepme","effect":"allow","actions":["read"],"resources":["doc"]}`)
	assertStatus(t, w, http.StatusCreated)
	id := parseJSON(t, w)["id"].(string)

	// Malformed replacement: must 400 AND leave the original intact.
	w = doReq("PUT", "/api/v1/policies/"+id,
		`{"name":"broken","effect":"typo","actions":["read"],"resources":["doc"]}`)
	assertStatus(t, w, http.StatusBadRequest)

	w = doReq("GET", "/api/v1/policies/"+id, "")
	assertStatus(t, w, http.StatusOK)
	if !strings.Contains(w.Body.String(), "keepme") {
		t.Fatalf("policy was destroyed by the invalid PUT (body: %s)", w.Body.String())
	}
}

func TestUnifiedPDP_EvaluatorPanicFailsClosed(t *testing.T) {
	h := newTestHarness()
	// Evaluator whose user-role reader panics - simulates the latent-bug /
	// driver-fault panic the recover branches exist for.
	panickingEval := service.NewEvaluator(h.roleRepo, &panickingUserRoleReader{}, &testPolicyReader{})
	srv := &HTTPServer{
		roleSvc:   h.roleSvc,
		policySvc: h.policySvc,
		evaluator: panickingEval,
	}
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	body := `{"subject":"` + h.tenantID.String() + `","resource":"doc","action":"read","context":{"tenant_id":"` + h.tenantID.String() + `"}}`
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, newR34Req(http.MethodPost, "/api/v1/policy/authorize", body))

	m := parseJSON(t, w)
	if allowed, _ := m["allowed"].(bool); allowed {
		t.Fatalf("PDP must fail CLOSED on evaluator panic, got allowed=true (body: %s)", w.Body.String())
	}
}

type panickingUserRoleReader struct{}

func (p *panickingUserRoleReader) GetUserRoles(_ context.Context, _ uuid.UUID, _ uuid.UUID) ([]*domain.UserRole, error) {
	panic("simulated evaluator failure")
}
