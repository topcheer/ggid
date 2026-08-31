package service



import (
	"context"
	"testing"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"
)

func TestDeptService_UpdateChildPaths_AtomicCascade(t *testing.T) {
	repo := &mockDeptRepo{depts: map[uuid.UUID]*domain.Department{}}
	mk := func(path string) uuid.UUID {
		id := uuid.New()
		repo.depts[id] = &domain.Department{ID: id, Path: path}
		return id
	}
	old1 := mk("a_b")
	child := mk("a_b.c_d")
	grand := mk("a_b.c_d.e_f")
	other := mk("z_z")

	svc := NewDeptService(repo)
	if err := svc.UpdateChildPaths(context.Background(), "a_b", "x_y"); err != nil {
		t.Fatalf("cascade: %v", err)
	}

	if got := repo.depts[child].Path; got != "x_y.c_d" {
		t.Errorf("child path not cascaded: got %q want %q (#83)", got, "x_y.c_d")
	}
	if got := repo.depts[grand].Path; got != "x_y.c_d.e_f" {
		t.Errorf("grandchild path not cascaded: got %q want %q (#83)", got, "x_y.c_d.e_f")
	}
	if got := repo.depts[other].Path; got != "z_z" {
		t.Errorf("unrelated tree rewritten: got %q (#83)", got)
	}
	_ = old1
}
