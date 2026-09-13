package server

// (#625 R43) duplicate custom-scope POST must 409, not silently overwrite.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScopeCreate_Duplicate_409(t *testing.T) {
	body := `{"name":"dup.test.r43","description":"first"}`
	rr := httptest.NewRecorder()
	handleScopes(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes", strings.NewReader(body)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("first POST must 201, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	handleScopes(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"dup.test.r43","description":"overwrite attempt"}`)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("duplicate POST must 409, got %d: %s", rr.Code, rr.Body.String())
	}
}
