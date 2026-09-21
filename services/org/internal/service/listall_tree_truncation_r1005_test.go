package service

import (
	"context"
	"testing"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"
)

// treeProbeRepo honors LIMIT/OFFSET like the SQL repo so the 2001-probe
// truncation semantics of ListAllForTree are exercised at the service
// layer directly (companion to the server-level r1005 pin).
type treeProbeRepo struct {
	*mockOrgRepo
	total int
}

func (m *treeProbeRepo) ListByTenant(_ context.Context, _ uuid.UUID, limit, offset int) ([]*domain.Organization, error) {
	n := m.total - offset
	if n < 0 {
		n = 0
	}
	if n > limit {
		n = limit
	}
	orgs := make([]*domain.Organization, 0, n)
	for i := 0; i < n; i++ {
		orgs = append(orgs, &domain.Organization{ID: uuid.New(), Name: "org"})
	}
	return orgs, nil
}

// (#1005 R79) ListAllForTree must clamp to 2000 and report truncated=true
// when the tenant exceeds the bound (LIMIT 2001 probe), and pass small
// tenants through untouched.
func TestListAllForTree_TruncationProbe_R1005(t *testing.T) {
	over := NewOrgService(&treeProbeRepo{mockOrgRepo: &mockOrgRepo{}, total: 2001})
	orgs, truncated, err := over.ListAllForTree(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(orgs) != 2000 {
		t.Fatalf("expected clamp to 2000, got %d", len(orgs))
	}
	if !truncated {
		t.Fatal("expected truncated=true for a 2001-org tenant")
	}

	under := NewOrgService(&treeProbeRepo{mockOrgRepo: &mockOrgRepo{}, total: 5})
	orgs, truncated, err = under.ListAllForTree(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(orgs) != 5 {
		t.Fatalf("expected 5 orgs untouched, got %d", len(orgs))
	}
	if truncated {
		t.Fatal("expected truncated=false for a 5-org tenant")
	}

	exact := NewOrgService(&treeProbeRepo{mockOrgRepo: &mockOrgRepo{}, total: 2000})
	orgs, truncated, err = exact.ListAllForTree(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(orgs) != 2000 || truncated {
		t.Fatalf("2000-exactly must stay complete: len=%d truncated=%v", len(orgs), truncated)
	}
}
