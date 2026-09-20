package server

// (#947 R55) idpConfig nail: the IdP federation config CRUD used to be
// completely unauthenticated at the in-service layer (any JWT'd tenant user
// could enumerate the platform-global trust registry incl. cert PEMs, write
// arbitrary entries, and delete any IdP), guarded by a BARE map (concurrent
// POST/GET/DELETE = Go runtime "concurrent map read and map write" fatal =
// process crash), and unbounded (1MB bodies x unlimited entries).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ggid/ggid/services/auth/internal/service"
)

func r947Req(method, path, body string) *http.Request {
	var rd *strings.Reader
	if body == "" {
		rd = strings.NewReader("")
	} else {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	return req
}

func r947WithScopes(req *http.Request, scopes string) *http.Request {
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	return req
}

func r947Handler() *Handler {
	return &Handler{
		idpConfigs: make(map[string]*service.IdPConfig),
	}
}

// TestIdPConfig_NoScopeAllMethods403_R947: every method must require admin
// scope (#387 R193 getSAMLConfig canon: platform-global trust config reads
// are admin-only too - the registry carries IdP SSO URLs and certificates).
func TestIdPConfig_NoScopeAllMethods403_R947(t *testing.T) {
	h := r947Handler()
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/idp/config"},
		{http.MethodPost, "/api/v1/idp/config"},
		{http.MethodDelete, "/api/v1/idp/config?id=abc"},
		{http.MethodPut, "/api/v1/idp/config"},
	} {
		w := httptest.NewRecorder()
		h.idpConfig(w, r947Req(tc.method, tc.path, ""))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s without admin scope must 403, got %d body=%s", tc.method, w.Code, w.Body.String())
		}
	}
}

// TestIdPConfig_TenantViewerScopeStill403_R947: a non-admin scope must not
// pass the gate either (the old contract let any authenticated user read).
func TestIdPConfig_TenantViewerScopeStill403_R947(t *testing.T) {
	h := r947Handler()
	w := httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodGet, "/api/v1/idp/config", ""), "users:read"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("users:read scope must 403, got %d", w.Code)
	}
}

// TestIdPConfig_AdminCRUD_R947: platform:admin round-trips GET 200 / POST
// 201 / DELETE 204.
func TestIdPConfig_AdminCRUD_R947(t *testing.T) {
	h := r947Handler()

	w := httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodGet, "/api/v1/idp/config", ""), "platform:admin"))
	if w.Code != http.StatusOK {
		t.Fatalf("admin GET must 200, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodPost, "/api/v1/idp/config",
		`{"id":"idp-1","name":"corp-saml","sso_url":"https://idp.example/sso"}`), "platform:admin"))
	if w.Code != http.StatusCreated {
		t.Fatalf("admin POST must 201, got %d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodDelete, "/api/v1/idp/config?id=idp-1", ""), "platform:admin"))
	if w.Code != http.StatusNoContent {
		t.Fatalf("admin DELETE must 204, got %d", w.Code)
	}
}

// TestIdPConfig_RegistryCap_R947: the 101st DISTINCT entry must be rejected
// with 409; overwriting an existing ID stays allowed (update semantics).
func TestIdPConfig_RegistryCap_R947(t *testing.T) {
	h := r947Handler()
	for i := 0; i < 100; i++ {
		w := httptest.NewRecorder()
		h.idpConfig(w, r947WithScopes(r947Req(http.MethodPost, "/api/v1/idp/config",
			fmt.Sprintf(`{"id":"idp-%d"}`, i)), "platform:admin"))
		if w.Code != http.StatusCreated {
			t.Fatalf("entry %d must 201, got %d", i, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodPost, "/api/v1/idp/config",
		`{"id":"idp-overflow"}`), "platform:admin"))
	if w.Code != http.StatusConflict {
		t.Fatalf("101st distinct entry must 409, got %d body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodPost, "/api/v1/idp/config",
		`{"id":"idp-42"}`), "platform:admin"))
	if w.Code != http.StatusCreated {
		t.Fatalf("overwrite of existing ID must stay 201, got %d", w.Code)
	}
}

// TestIdPConfig_ConcurrentAccessNoFatal_R947: the old bare map crashed the
// PROCESS under concurrent POST/GET/DELETE (runtime fatal, not a panic a
// handler could recover). Run under -race; any surviving run proves the
// mutex discipline.
func TestIdPConfig_ConcurrentAccessNoFatal_R947(t *testing.T) {
	h := r947Handler()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				w := httptest.NewRecorder()
				switch (g + i) % 3 {
				case 0:
					h.idpConfig(w, r947WithScopes(r947Req(http.MethodGet, "/api/v1/idp/config", ""), "platform:admin"))
				case 1:
					h.idpConfig(w, r947WithScopes(r947Req(http.MethodPost, "/api/v1/idp/config",
						fmt.Sprintf(`{"id":"idp-%d-%d"}`, g, i)), "platform:admin"))
				default:
					h.idpConfig(w, r947WithScopes(r947Req(http.MethodDelete,
						fmt.Sprintf("/api/v1/idp/config?id=idp-%d-%d", g, i), ""), "platform:admin"))
				}
			}
		}(g)
	}
	wg.Wait()
	// Survival IS the assertion (a runtime fatal cannot be caught by
	// t.Fatal), but assert the registry is still servable afterwards.
	w := httptest.NewRecorder()
	h.idpConfig(w, r947WithScopes(r947Req(http.MethodGet, "/api/v1/idp/config", ""), "platform:admin"))
	if w.Code != http.StatusOK {
		t.Fatalf("registry must be servable after concurrent storm, got %d", w.Code)
	}
}
