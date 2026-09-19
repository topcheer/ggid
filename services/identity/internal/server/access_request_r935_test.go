package server

// (#935 R50) access-requests base-path legs, nailing the sa-74 three-leg fix:
// the gateway admin prefix "/api/v1/access-requests/" only anchors subpaths
// (approve/deny); the bare base path - GET list + POST create - bypassed the
// admin gate, and the in-service handlers had no mirror: list returned the
// whole tenant's requests to any authenticated user, and create took
// requester_id verbatim from the body (forged governance records, plus
// dodging the service-layer self-approval guard).
//
// Fixed semantics pinned here:
//  1. list, non-admin  -> only the verified caller's own requests
//  2. list, admin      -> full tenant view (unchanged)
//  3. create, requester != verified caller, non-admin -> 403
//  4. create, requester == verified caller            -> 201
//  5. create, admin on-behalf (requester != caller)   -> 201

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
)

func newAccessRequestTestHandler(t *testing.T) (*HTTPHandler, uuid.UUID) {
	t.Helper()
	tenantID := uuid.New()
	h := &HTTPHandler{
		accessRequestSvc: service.NewAccessRequestService(service.NewMemoryAccessRequestStore()),
	}
	return h, tenantID
}

func TestAccessRequests_List_NonAdminSeesOwnOnly_R935(t *testing.T) {
	h, tenantID := newAccessRequestTestHandler(t)
	ctx := context.Background()

	alice, bob := uuid.New(), uuid.New()
	for _, uid := range []uuid.UUID{alice, bob, alice} {
		if _, err := h.accessRequestSvc.CreateAccessRequest(ctx, tenantID, uid,
			domain.ResourceType("role"), "res-"+uid.String()[:8], "nail"); err != nil {
			t.Fatalf("setup: CreateAccessRequest: %v", err)
		}
	}

	// Leg 1: non-admin caller sees only their own two requests.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/access-requests", nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	req.Header.Set("X-User-ID", alice.String())
	w := httptest.NewRecorder()
	h.handleAccessRequests(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("leg1: expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	if strings.Count(w.Body.String(), alice.String()) < 2 || strings.Contains(w.Body.String(), bob.String()) {
		t.Fatalf("leg1: non-admin list must contain only own requests, body=%s", w.Body.String())
	}

	// Leg 2: admin caller keeps the full tenant view (3 requests).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/access-requests", nil)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	req.Header.Set("X-User-ID", bob.String())
	req.Header.Set("X-Scopes", "tenant:admin")
	w = httptest.NewRecorder()
	h.handleAccessRequests(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("leg2: expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), alice.String()) || !strings.Contains(w.Body.String(), bob.String()) {
		t.Fatalf("leg2: admin list must contain all requesters, body=%s", w.Body.String())
	}
}

func TestAccessRequests_Create_RequesterBinding_R935(t *testing.T) {
	h, tenantID := newAccessRequestTestHandler(t)

	doCreate := func(caller, requester uuid.UUID, scopes string) int {
		body := `{"requester_id":"` + requester.String() + `","resource_type":"role","resource_id":"r1","reason":"nail"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/access-requests", strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", tenantID.String())
		req.Header.Set("X-User-ID", caller.String())
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		w := httptest.NewRecorder()
		h.handleAccessRequests(w, req)
		return w.Code
	}

	alice, bob := uuid.New(), uuid.New()

	// Leg 3: non-admin forging another user's requester_id -> 403.
	if code := doCreate(alice, bob, ""); code != http.StatusForbidden {
		t.Fatalf("leg3: non-admin requester forgery must 403, got %d", code)
	}
	// Leg 4: non-admin creating for themselves -> 201.
	if code := doCreate(alice, alice, ""); code != http.StatusCreated {
		t.Fatalf("leg4: self create must 201, got %d", code)
	}
	// Leg 5: admin creating on behalf of another user -> 201 (console flow).
	if code := doCreate(alice, bob, "platform:admin"); code != http.StatusCreated {
		t.Fatalf("leg5: admin on-behalf create must 201, got %d", code)
	}
}
