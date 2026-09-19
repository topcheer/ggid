package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGenerateOpenAPISpec(t *testing.T) {
	spec := GenerateOpenAPISpec()
	if spec.OpenAPI != "3.1.0" {
		t.Error("should be OpenAPI 3.1.0")
	}
	if spec.Info.Title != "GGID Platform API" {
		t.Error("title mismatch")
	}
	if len(spec.Paths) < 30 {
		t.Errorf("expected >=30 paths, got %d", len(spec.Paths))
	}
	// Check security schemes.
	if spec.Components.SecuritySchemes["bearerAuth"].Scheme != "bearer" {
		t.Error("missing bearer auth")
	}
	if spec.Components.SecuritySchemes["apiKey"].Type != "apiKey" {
		t.Error("missing apiKey")
	}
	if spec.Components.SecuritySchemes["dpop"].Scheme != "DPoP" {
		t.Error("missing DPoP")
	}
	if spec.Components.SecuritySchemes["mtls"].Type != "mutualTLS" {
		t.Error("missing mTLS")
	}
	// (#908 R41 follow-up) sync-rbac is POST-only in the handler - the spec
	// previously advertised Get.
	p, ok := spec.Paths["/api/v1/identity/rebac/sync-rbac"]
	if !ok {
		t.Fatal("sync-rbac path missing from spec")
	}
	if p.Get != nil {
		t.Error("sync-rbac must not advertise Get (handler is POST-only)")
	}
	if p.Post == nil {
		t.Error("sync-rbac must advertise Post")
	}
}

func TestOpenAPISpecHandler(t *testing.T) {
	req := httptest.NewRequest("GET", "/swagger.json", nil)
	w := httptest.NewRecorder()
	OpenAPISpecHandler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	var spec map[string]any
	json.Unmarshal(w.Body.Bytes(), &spec)
	if spec["openapi"] != "3.1.0" {
		t.Error("spec should be valid JSON with openapi version")
	}
}

func TestSwaggerUIHandler(t *testing.T) {
	req := httptest.NewRequest("GET", "/docs", nil)
	w := httptest.NewRecorder()
	SwaggerUIHandler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "text/html" {
		t.Error("should be HTML")
	}
	body := w.Body.String()
	if !containsHTML(body, "swagger-ui") {
		t.Error("should contain swagger-ui div")
	}
}

func TestOpenAPIPaths_Coverage(t *testing.T) {
	spec := GenerateOpenAPISpec()
	required := []string{
		"/api/v1/auth/verify", "/api/v1/auth/register",
		"/api/v1/identity/users", "/api/v1/oauth/token",
		"/api/v1/policy/authorize", "/api/v1/risk/evaluate",
		"/api/v1/audit/events", "/api/v1/mdm/connectors",
	}
	for _, path := range required {
		if _, ok := spec.Paths[path]; !ok {
			t.Errorf("missing path: %s", path)
		}
	}
}

func containsHTML(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// (#548 V3 R31) the bare gateway rewrite aliases must exist in the spec -
// they were live routes (frontend calls them, router rewrites to the
// /api/v1/auth/ forms) with zero OpenAPI coverage.
func TestOpenAPIPaths_BareRewriteAliases(t *testing.T) {
	m := generatePaths(nil)
	addAuthPaths(m)
	for _, path := range []string{"/api/v1/access-keys", "/api/v1/account-linking"} {
		if _, ok := m[path]; !ok {
			t.Errorf("bare rewrite alias %s missing from OpenAPI spec", path)
		}
	}
}

// (#914 R43) honest-501/verb pin: endpoints that were converted to honest
// 501 stubs must be advertised as 501 with the RIGHT verb set, and SCIM
// RFC 7644 PATCH must be expressible. The pre-R43 spec advertised 200s and
// wrong verbs (e.g. backups/trigger as GET, isolation-check with a
// phantom POST) - and OpenAPIPath had no Patch field at all.
func TestOpenAPISpec_Honest501AndPatch_R914(t *testing.T) {
	m := generatePaths(nil)

	is501 := func(p OpenAPIPath, verb string) bool {
		var v any
		switch verb {
		case "get":
			v = p.Get
		case "post":
			v = p.Post
		}
		op, ok := v.(*OpenAPIOperation)
		if !ok || op == nil {
			return false
		}
		_, has501 := op.Responses["501"]
		return has501
	}

	cases := []struct {
		path string
		verb string
	}{
		{"/api/v1/audit/isolation-check", "get"},
		{"/api/v1/audit/siem/metrics", "get"},
		{"/api/v1/org/vendors", "get"},
		{"/api/v1/org/cost-centers", "get"},
		{"/api/v1/org/tenants/migrate", "post"},
		{"/api/v1/admin/backups/trigger", "post"},
		{"/api/v1/admin/backups/", "post"},
	}
	for _, tc := range cases {
		p, ok := m[tc.path]
		if !ok {
			t.Errorf("%s missing from spec", tc.path)
			continue
		}
		if !is501(p, tc.verb) {
			t.Errorf("%s: expected %s -> 501 op, got %+v", tc.path, tc.verb, p)
		}
	}

	// Wrong-verb regression: these must NOT be advertised.
	if m["/api/v1/audit/isolation-check"].Post != nil {
		t.Error("isolation-check: phantom POST advertised (handler is GET-only)")
	}
	if m["/api/v1/org/vendors"].Post != nil {
		t.Error("vendors: phantom POST advertised (handler is GET-only)")
	}
	if m["/api/v1/admin/backups/trigger"].Get != nil {
		t.Error("backups/trigger: GET advertised (handler is POST-only)")
	}
	// timeline/reconstruct is a REAL endpoint (Post 200; session leg 501) -
	// it must keep the normal op, never op501 (sa-47 reverse-fabrication
	// guard).
	if m["/api/v1/audit/timeline/reconstruct"].Post == nil {
		t.Error("timeline/reconstruct: POST op missing")
	}

	// SCIM RFC 7644 PATCH must be expressible and registered.
	su, ok := m["/scim/v2/Users/"]
	if !ok || su.Patch == nil {
		t.Error("/scim/v2/Users/ with Patch op missing (RFC 7644 sec 3.5.2)")
	}
	if sg := m["/scim/v2/Groups/"]; sg.Patch == nil {
		t.Error("/scim/v2/Groups/ with Patch op missing")
	}
}
