package httpserver

// (#987 R68) GrantPermissions must answer with real counts: the
// tenant-boundary EXISTS filter can drop every requested permission and the
// old response was an unconditional {"status":"granted"}.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

type f987RoleRepo struct {
	service.RoleRepo
	granted int
	role    *domain.Role
}

func (f *f987RoleRepo) GetByID(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*domain.Role, error) {
	return f.role, nil
}

func (f *f987RoleRepo) GrantPermissions(_ context.Context, _ uuid.UUID, _ []uuid.UUID, _ map[string]any) (int, error) {
	return f.granted, nil
}

func TestGrantPermissions_CountInResponse_R987(t *testing.T) {
	tenant := uuid.MustParse("66666666-6666-6666-6666-666666666666")
	roleID := uuid.New()
	s := NewHTTPServer(
		service.NewRoleService(&f987RoleRepo{
			granted: 1, // filter dropped 2 of 3
			role:    &domain.Role{ID: roleID, TenantID: tenant, Key: "custom:plain", Name: "Plain"},
		}, nil, nil),
		nil, nil,
	)

	ids := []string{uuid.New().String(), uuid.New().String(), uuid.New().String()}
	body, _ := json.Marshal(map[string][]string{"permission_ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/"+roleID.String()+"/permissions", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", tenant.String())

	rr := httptest.NewRecorder()
	s.handleRolePermissions(rr, req, roleID)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Status    string `json:"status"`
		Granted   int    `json:"granted"`
		Requested int    `json:"requested"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "granted" || resp.Granted != 1 || resp.Requested != 3 {
		t.Fatalf("expected granted=1 requested=3, got %+v: %s", resp, rr.Body.String())
	}
}
