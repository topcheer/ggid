package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func TestConsentRepo_NilPool(t *testing.T) {
	repo := newConsentRepo(nil)

	records, err := repo.List(nil, uuid.Nil, "user-1", "")
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(records) != 0 {
		t.Error("nil pool should return empty")
	}

	ok, err := repo.HasValidConsent(nil, uuid.Nil, "user-1", "marketing")
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if ok {
		t.Error("nil pool should return false")
	}
}

func TestConsentRepo_GrantNilPool(t *testing.T) {
	repo := newConsentRepo(nil)
	c := &ConsentRecord{UserID: "u-1", Purpose: "analytics", Scopes: []string{"behavior"}}
	if err := repo.Grant(nil, c); err != nil {
		t.Errorf("nil pool Grant should not error: %v", err)
	}
	// With nil pool, Grant is a no-op (no DB to write to)
	records, _ := repo.List(nil, uuid.Nil, "u-1", "")
	if len(records) != 0 {
		t.Error("nil pool should have no records")
	}
}

func TestConsentRepo_PurgeNilPool(t *testing.T) {
	repo := newConsentRepo(nil)
	deleted, err := repo.PurgeUser(nil, uuid.Nil, "u-1")
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if deleted != 0 {
		t.Error("nil pool should delete 0")
	}
}

func TestConsentRepo_WithdrawNilPool(t *testing.T) {
	repo := newConsentRepo(nil)
	if err := repo.Withdraw(nil, uuid.New(), uuid.New(), "user request"); err != nil {
		t.Errorf("nil pool Withdraw should not error: %v", err)
	}
}

// (#531 R311) scope elements are shape-gated (1..256, mirroring the purpose
// cap and the oauth-side FilterSafeScopes canon intent) - oversized or empty
// scope strings used to flow verbatim into the echoed record.
func TestConsentRegistry_ScopeShapeGate_R311(t *testing.T) {
	h := &HTTPHandler{}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/consent-registry", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-User-ID", "user-1")
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
		rr := httptest.NewRecorder()
		h.handleConsentRegistry(rr, req)
		return rr.Code
	}
	if got := post(`{"user_id":"user-1","purpose":"analytics","scopes":["ok",""]}`); got != http.StatusBadRequest {
		t.Fatalf("empty scope must answer 400, got %d (#531 R311)", got)
	}
	if got := post(`{"user_id":"user-1","purpose":"analytics","scopes":["` + strings.Repeat("s", 257) + `"]}`); got != http.StatusBadRequest {
		t.Fatalf("overlong scope must answer 400, got %d (#531 R311)", got)
	}
}
