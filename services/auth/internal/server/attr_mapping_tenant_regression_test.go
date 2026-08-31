package server

// (#124 R52) Regression: attribute-mapping Get/Update/Delete are
// tenant-scoped. Without a tenant context they must 403 (previously they
// executed global-id reads/writes/deletes reachable by any tenant:admin).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

)

func TestAttrMapping_GetRequiresTenantContext(t *testing.T) {
	h := &Handler{attrMapRepo: newAttributeMappingRepo(nil)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/migration/mappings/map-12345678", nil)
	w := httptest.NewRecorder()
	h.attrMappingGet(w, req, "map-12345678")
	if w.Code != http.StatusForbidden {
		t.Errorf("get without tenant context: got %d want 403 (#124)", w.Code)
	}
}

func TestAttrMapping_UpdateRequiresTenantContext(t *testing.T) {
	h := &Handler{attrMapRepo: newAttributeMappingRepo(nil)}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/migration/mappings/map-12345678",
		strings.NewReader(`{"source_type":"group","source_attribute":"memberOf","source_value":"admins","ggid_role":"admin","priority":1,"enabled":true}`))
	w := httptest.NewRecorder()
	h.attrMappingUpdate(w, req, "map-12345678")
	if w.Code != http.StatusForbidden {
		t.Errorf("update without tenant context: got %d want 403 (#124)", w.Code)
	}
}

func TestAttrMapping_DeleteRequiresTenantContext(t *testing.T) {
	h := &Handler{attrMapRepo: newAttributeMappingRepo(nil)}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/migration/mappings/map-12345678", nil)
	w := httptest.NewRecorder()
	h.attrMappingDelete(w, req, "map-12345678")
	if w.Code != http.StatusForbidden {
		t.Errorf("delete without tenant context: got %d want 403 (#124)", w.Code)
	}
}
