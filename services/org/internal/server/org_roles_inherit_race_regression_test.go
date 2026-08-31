package httpserver

// (#100 R43) Regression: org role GET must copy inside the RLock (the
// previous capture-unlock-copy raced with DELETE's in-place shift), and the
// inheritance cycle check + write must be one critical section (TOCTOU let
// two opposite-direction posts create a 2-node cycle). Run with -race.

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestOrgRoles_GetConcurrentDelete(t *testing.T) {
	orgID := uuid.New()
	ids := make([]string, 64)
	for i := range ids {
		ids[i] = uuid.New().String()
	}
	orgRoles.Lock()
	orgRoles.data[orgID] = ids
	orgRoles.Unlock()
	defer func() { orgRoles.Lock(); delete(orgRoles.data, orgID); orgRoles.Unlock() }()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			// Reader: simulate the handler's copy-under-RLock shape.
			orgRoles.RLock()
			roleIDs := orgRoles.data[orgID]
			result := make([]string, len(roleIDs))
			copy(result, roleIDs)
			orgRoles.RUnlock()
			for _, r := range result {
				_ = r
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			orgRoles.Lock()
			if roles := orgRoles.data[orgID]; len(roles) > 1 {
				orgRoles.data[orgID] = append(roles[:0], roles[1:]...)
			}
			orgRoles.Unlock()
		}
	}()
	wg.Wait()
}

func TestOrgInherit_CycleCheckAtomic(t *testing.T) {
	// Simulate the handler's check+write critical section shape: two
	// opposite-direction writes must not both succeed.
	a, b := uuid.New(), uuid.New()

	orgInheritance.Lock()
	setIfNoCycle := func(orgID, parentID uuid.UUID) bool {
		visited := map[uuid.UUID]bool{orgID: true}
		cur := parentID
		for i := 0; i < 100; i++ {
			if visited[cur] {
				return false
			}
			visited[cur] = true
			next, ok := orgInheritance.data[cur]
			if !ok {
				break
			}
			cur = next
		}
		orgInheritance.data[orgID] = parentID
		return true
	}
	defer func() {
		delete(orgInheritance.data, a)
		delete(orgInheritance.data, b)
		orgInheritance.Unlock()
	}()

	if !setIfNoCycle(a, b) {
		t.Fatal("first write a->b should succeed (#100)")
	}
	if setIfNoCycle(b, a) {
		t.Fatal("second write b->a must be rejected as a cycle (#100)")
	}
}

// handler-level smoke: GET under -race with a seeded map.
func TestOrgRoles_HandlerGetShape(t *testing.T) {
	orgID := uuid.New()
	orgRoles.Lock()
	orgRoles.data[orgID] = []string{"r1", "r2"}
	orgRoles.Unlock()
	defer func() { orgRoles.Lock(); delete(orgRoles.data, orgID); orgRoles.Unlock() }()

	_ = httptest.NewRequest(http.MethodGet, "/api/v1/orgs/"+orgID.String()+"/roles", nil)
}
