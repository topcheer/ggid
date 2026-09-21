package server

// (#1010 R82) DCR allowlist validation residual pins: uuid.Parse accepts
// the nil UUID and braced/URN/upper-case spellings. A zero UUID on the list
// matched tcTenantID()==uuid.Nil and landed unauthenticated clients in a
// NULL tenant (oauth_clients has no tenants FK - invisible ghost client);
// non-canonical spellings parsed but never matched the dcrTenantAllowed
// string compare (dead entries). The PUT gate now rejects the zero UUID
// (samlACSTenant canon) and stores the canonical lowercase form, and the
// gate itself never matches nil regardless of config provenance.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func r1010Put(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/oauth/dynamic-registration/config", strings.NewReader(body))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	handleDynamicRegistrationConfig(w, req)
	return w
}

func TestDCRConfigPut_NilUUIDRejected_R1010(t *testing.T) {
	r1008SetDCRConfig(t, *globalDynamicRegistrationConfig)
	w := r1010Put(t, `{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":["11111111-1111-1111-1111-111111111111","00000000-0000-0000-0000-000000000000"]}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "non-nil") {
		t.Fatalf("zero UUID entry must 400 non-nil, got %d %s", w.Code, w.Body.String())
	}
	// fail-closed: the swap must not have happened on the rejected leg
	if cfg := getDynamicRegistrationConfig(); cfg.AllowOpenRegistration {
		t.Fatalf("rejected PUT must not swap the global config")
	}
}

// Braced (uuid.Parse-accepted) spelling must be stored canonically so the
// dcrTenantAllowed string compare can actually match it - the old shape
// accepted the PUT and then silently never matched (dead entry).
func TestDCRConfigPut_CanonicalizesEntries_R1010(t *testing.T) {
	r1008SetDCRConfig(t, *globalDynamicRegistrationConfig)
	canonical := "11111111-1111-1111-1111-111111111111"
	w := r1010Put(t, `{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":["{11111111-1111-1111-1111-111111111111}"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("braced UUID form must be accepted and canonicalized, got %d %s", w.Code, w.Body.String())
	}
	cfg := getDynamicRegistrationConfig()
	if len(cfg.AllowedTenantIDs) != 1 || cfg.AllowedTenantIDs[0] != canonical {
		t.Fatalf("stored entry must be the canonical lowercase form %q, got %v", canonical, cfg.AllowedTenantIDs)
	}
	if !dcrTenantAllowed(cfg, uuid.MustParse(canonical)) {
		t.Fatalf("canonicalized entry must now match the tenant gate")
	}
}

func TestDCRConfigPut_ListLengthCap_R1010(t *testing.T) {
	r1008SetDCRConfig(t, *globalDynamicRegistrationConfig)
	build := func(n int) string {
		sb := strings.Builder{}
		sb.WriteString(`{"allow_open_registration":true,"max_redirect_uris":5,"allowed_tenant_ids":["11111111-1111-1111-1111-111111111111"`)
		for i := 1; i < n; i++ {
			sb.WriteString(",\"22222222-2222-2222-2222-222222222222\"")
		}
		sb.WriteString("]}")
		return sb.String()
	}
	if w := r1010Put(t, build(257)); w.Code != http.StatusBadRequest {
		t.Fatalf("257 entries must 400, got %d", w.Code)
	}
	if w := r1010Put(t, build(256)); w.Code != http.StatusOK {
		t.Fatalf("256 entries (the cap) must stay 200, got %d %s", w.Code, w.Body.String())
	}
}

// Gate-side defense-in-depth: even a hand-swapped global carrying the zero
// UUID must never match a nil tenant context (tcTenantID()==uuid.Nil).
func TestDCR_TenantGate_NilNeverMatches_R1010(t *testing.T) {
	r1008SetDCRConfig(t, DynamicRegistrationConfig{
		AllowOpenRegistration: true,
		AllowedTenantIDs:      []string{"00000000-0000-0000-0000-000000000000"},
		MaxRedirectURIs:       5,
	})
	req := httptest.NewRequest(http.MethodPost, "/oauth/register?tenant_id=00000000-0000-0000-0000-000000000000",
		strings.NewReader(`{"client_name":"x","redirect_uris":["https://a.example/cb"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handleDCRRegister(nil, w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "invalid_tenant") {
		t.Fatalf("nil tenant must never pass the gate (403 invalid_tenant), got %d %s", w.Code, w.Body.String())
	}
}
