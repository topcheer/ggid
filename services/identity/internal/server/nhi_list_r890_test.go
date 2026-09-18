package server

// (#890 R30) pins the NHI inventory list SQL shape: tenant scoping always
// first ($1), type/status pushed into WHERE (never filtered in Go), and a
// clamped LIMIT/OFFSET always appended. Previously the query had no bound
// and the handler filtered the full tenant inventory in memory.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBuildNHIListQuery_R890(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	t.Run("no filters - default limit 200", func(t *testing.T) {
		q, args := buildNHIListQuery(tenant, NHIListFilter{})
		if !strings.Contains(q, "WHERE tenant_id = $1") {
			t.Errorf("tenant predicate missing: %s", q)
		}
		if !strings.Contains(q, "ORDER BY created_at DESC LIMIT $2 OFFSET $3") {
			t.Errorf("limit/offset clause missing: %s", q)
		}
		if len(args) != 3 || args[0] != tenant || args[1] != 200 || args[2] != 0 {
			t.Errorf("args = %v, want [tenant 200 0]", args)
		}
	})

	t.Run("type+status pushdown", func(t *testing.T) {
		q, args := buildNHIListQuery(tenant, NHIListFilter{Type: "workload", Status: "active", Limit: 50})
		for _, want := range []string{"AND type = $2", "AND status = $3", "LIMIT $4 OFFSET $5"} {
			if !strings.Contains(q, want) {
				t.Errorf("clause %q missing: %s", want, q)
			}
		}
		if len(args) != 5 {
			t.Fatalf("args = %v, want 5", args)
		}
		if args[1] != "workload" || args[2] != "active" || args[3] != 50 {
			t.Errorf("pushdown args wrong: %v", args)
		}
	})

	t.Run("clamps", func(t *testing.T) {
		_, args := buildNHIListQuery(tenant, NHIListFilter{Limit: 100000, Offset: -5})
		if args[len(args)-2] != nhiListMaxLimit {
			t.Errorf("limit not capped: %v", args)
		}
		if args[len(args)-1] != 0 {
			t.Errorf("negative offset not clamped: %v", args)
		}
		_, args = buildNHIListQuery(tenant, NHIListFilter{Limit: -1, Offset: 999999999})
		if args[len(args)-2] != nhiListDefaultLimit {
			t.Errorf("zero/neg limit not defaulted: %v", args)
		}
		if args[len(args)-1] != nhiListMaxOffset {
			t.Errorf("offset not capped: %v", args)
		}
	})
}

// Handler contract: with a nil-pool repo the endpoint still answers 200
// with an empty JSON array (not null), and the paging params parse without
// error.
func TestNHIInventory_PagingParamsContract_R890(t *testing.T) {
	h := &HTTPHandler{nhiPGRepo: newNHIPGRepo(nil)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi?type=workload&limit=50&offset=100", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	h.handleNHIInventory(w, req)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if body := strings.TrimSpace(w.Body.String()); body != "[]" {
		t.Errorf("expected empty JSON array, got %q", body)
	}
}
