package server

// (#962 R60) Regression pin: the /errors branch of the async import
// status endpoint served job.Errors (row usernames = PII) BEFORE the
// tenant ownership comparison, so a tenant-A admin with a tenant-B job
// id (capability-URL class) read the other tenant's failed-import
// identities. Ownership must gate BOTH the errors arm and the job arm.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func r962Serve(job *ImportJob, tc *ggidtenant.Context, wantErrors bool) *httptest.ResponseRecorder {
	h := &HTTPHandler{}
	w := httptest.NewRecorder()
	h.serveImportJob(w, tc, job, "imp-job-x", wantErrors)
	return w
}

func TestServeImportJob_CrossTenantErrorsBlocked(t *testing.T) {
	caller := &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}
	other := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	job := &ImportJob{
		TenantID: other,
		Errors:   []ImportRowError{{Row: 3, Username: "victim@b.example", Error: "bad row"}},
	}

	// Cross-tenant /errors fetch: must 404 - NOT leak the row usernames.
	w := r962Serve(job, caller, true)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant errors: got %d, want 404 (body: %s)", w.Code, w.Body.String())
	}
	if got := w.Body.String(); strings.Contains(got, "victim@b.example") {
		t.Fatalf("cross-tenant username leaked: %s", got)
	}

	// Cross-tenant full-job fetch: must 404.
	w = r962Serve(job, caller, false)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant job: got %d, want 404", w.Code)
	}
}

func TestServeImportJob_SameTenantServesErrors(t *testing.T) {
	tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	tc := &ggidtenant.Context{TenantID: tid}
	job := &ImportJob{TenantID: tid, Errors: []ImportRowError{{Row: 3, Username: "u@same.example", Error: "bad row"}}}

	w := r962Serve(job, tc, true)
	if w.Code != http.StatusOK {
		t.Fatalf("same-tenant errors: got %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "u@same.example") {
		t.Fatalf("same-tenant errors body missing rows: %s", w.Body.String())
	}

	w = r962Serve(job, tc, false)
	if w.Code != http.StatusOK {
		t.Fatalf("same-tenant job: got %d, want 200", w.Code)
	}
}
