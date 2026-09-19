package httpserver

// (#871 R69) pins: jit list must 400 on an unknown status filter (whitelist
// pending/active/revoked/expired) and on a malformed user_id instead of
// silently dropping the filter and returning the whole tenant.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/google/uuid"
)

func jitListReqCtx(r *http.Request) *http.Request {
	// (#921 R46) the list arms are now admin-gated like approve/reject;
	// the R871 whitelist/bad-user_id legs run behind that gate.
	r.Header.Set("X-Scopes", "platform:admin")
	return r.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
}

func TestJITList_StatusWhitelistAndBadUserID_R871(t *testing.T) {
	s := &HTTPServer{jitRepo: repository.NewJITRequestRepository(nil)}

	for _, st := range []string{"pending", "active", "revoked", "expired"} {
		req := jitListReqCtx(httptest.NewRequest(http.MethodGet, "/api/v1/policy/jit?status="+st, nil))
		w := httptest.NewRecorder()
		s.jitListRequests(w, req)
		// Known vocabulary passes the filter legs (nil repo answers empty).
		if w.Code == http.StatusBadRequest {
			t.Fatalf("status %q is valid vocabulary, must not 400", st)
		}
	}

	for _, st := range []string{"all", "PENDING", "%27%20OR%20%271", "deleted"} {
		req := jitListReqCtx(httptest.NewRequest(http.MethodGet, "/api/v1/policy/jit?status="+st, nil))
		w := httptest.NewRecorder()
		s.jitListRequests(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status %q outside vocabulary must 400, got %d", st, w.Code)
		}
	}

	req := jitListReqCtx(httptest.NewRequest(http.MethodGet, "/api/v1/policy/jit?user_id=not-a-uuid", nil))
	w := httptest.NewRecorder()
	s.jitListRequests(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad user_id must 400 (was silent whole-tenant return), got %d", w.Code)
	}
}
