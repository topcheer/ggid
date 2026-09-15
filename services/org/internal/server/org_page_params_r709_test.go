package httpserver

// (#709 R72) pins: members GET paging params (page/limit + clamp) and the
// honest truncation signal replacing the silent 100-row cut.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParsePageParams_ClampAndDefaults_R709(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	if p, l := parsePageParams(r, 100); p != 1 || l != 100 {
		t.Fatalf("defaults: got %d/%d", p, l)
	}
	r = httptest.NewRequest(http.MethodGet, "/x?page=3&limit=999", nil)
	if p, l := parsePageParams(r, 100); p != 3 || l != 200 {
		t.Fatalf("clamp: got %d/%d", p, l)
	}
	r = httptest.NewRequest(http.MethodGet, "/x?page=0&limit=-5", nil)
	if p, l := parsePageParams(r, 100); p != 1 || l != 100 {
		t.Fatalf("invalid falls back: got %d/%d", p, l)
	}
}
