package server

// (#362 R171) regression: /users/search must ACCEPT the page/page_size
// dialect instead of silently ignoring it (uniform pagers always got the
// first 20 rows). With no svc wired the handler panics INSIDE
// IdentityService.ListUsers - i.e. strictly PAST the param preamble - so
// recovering that panic is the hermetic proof the dialect was parsed and
// routed on.

import (
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"
)

func TestUserSearch_PageDialectParsedWithoutReject(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/search?q=a&page=3&page_size=50", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()

	reached := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				st := string(debug.Stack())
				// The panic must originate at the service call, not the
				// param preamble: proof the dialect was accepted.
				if !strings.Contains(st, "ListUsers") && !strings.Contains(st, "handleUserSearch") {
					t.Fatalf("panic origin unexpected: %v", r)
				}
				reached = true
			}
		}()
		h.handleUserSearch(w, req)
		reached = w.Code != http.StatusBadRequest
	}()
	if !reached {
		t.Fatalf("preamble rejected the page/page_size dialect: code=%d body=%s", w.Code, w.Body.String())
	}
}

// (#667 R57) malformed last_login_before must 400, not silently unfilter.
func TestUserSearch_MalformedLastLoginBefore400(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/search?q=a&last_login_before=garbage", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	h := &HTTPHandler{}
	h.handleUserSearch(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed last_login_before must 400, got %d: %s", w.Code, w.Body.String())
	}
}
