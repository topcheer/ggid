package scim

// (#886 R28) pins: the SCIM Group PATCH flow is load -> merge -> wholesale
// UPDATE, so concurrent PATCHes used to silently drop each other's members
// (lost authorization). dbUpdateGroup now CASes on updated_at: the loser
// gets an explicit conflict sentinel (surfaced as 412) instead of a silent
// overwrite.

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGroupCASTokenNotSerialized: the optimistic-lock token must never leak
// into the SCIM JSON body (RFC 7643 shape is pinned by consumers).
func TestGroupCASTokenNotSerialized_R886(t *testing.T) {
	g := &SCIMGroup{ID: "g1", DisplayName: "d", rowUpdatedAt: time.Now()}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if _, found := jsonGet(t, b, "rowUpdatedAt"); found {
		t.Fatalf("unexported CAS token leaked into JSON: %s", s)
	}
	if !IsGroupCASConflict(errGroupCASConflict) {
		t.Fatal("sentinel must satisfy IsGroupCASConflict")
	}
}

func jsonGet(t *testing.T, b []byte, key string) (any, bool) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	v, ok := m[key]
	return v, ok
}

// TestGroupUpdateCASConflict_R887: two writers load the same row version;
// the second dbUpdateGroup must lose the CAS race and report the conflict
// sentinel instead of silently dropping the first writer's members.
// Requires a live Postgres via SCIM_TEST_PG; skips otherwise (schema and
// sentinel semantics are covered by the unit test above).
func TestGroupUpdateCASConflict_R886(t *testing.T) {
	dsn := os.Getenv("SCIM_TEST_PG")
	if dsn == "" {
		t.Skip("SCIM_TEST_PG not set; live-DB CAS conflict not verified")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	tenantID := uuid.New()
	id := "cas-r886-" + uuid.New().String()
	defer pool.Exec(ctx, `DELETE FROM scim_groups WHERE id = $1`, id)

	ensureGroupSchema(ctx, pool)
	if err := dbCreateGroup(ctx, pool, tenantID, &SCIMGroup{ID: id, DisplayName: "cas"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Both writers start from the SAME row version (the lost-update window).
	w1, err := dbGetGroup(ctx, pool, tenantID, id)
	if err != nil {
		t.Fatalf("get w1: %v", err)
	}
	w2, err := dbGetGroup(ctx, pool, tenantID, id)
	if err != nil {
		t.Fatalf("get w2: %v", err)
	}

	w1.Members = []SCIMGroupMember{{Value: "user-a", Display: "A"}}
	w2.Members = []SCIMGroupMember{{Value: "user-b", Display: "B"}}

	// First writer wins.
	if err := dbUpdateGroup(ctx, pool, tenantID, w1); err != nil {
		t.Fatalf("first update must succeed: %v", err)
	}
	// Second writer loses the CAS race - explicit conflict, not silence.
	err = dbUpdateGroup(ctx, pool, tenantID, w2)
	if !IsGroupCASConflict(err) {
		t.Fatalf("second update must report CAS conflict, got: %v", err)
	}

	// Winner's members survive; the loser did NOT overwrite them.
	got, err := dbGetGroup(ctx, pool, tenantID, id)
	if err != nil {
		t.Fatalf("re-get: %v", err)
	}
	if len(got.Members) != 1 || got.Members[0].Value != "user-a" {
		t.Fatalf("first writer's members lost: %+v", got.Members)
	}

	// A writer that re-reads (fresh CAS token) succeeds - retry converges.
	retry, err := dbGetGroup(ctx, pool, tenantID, id)
	if err != nil {
		t.Fatal(err)
	}
	retry.Members = append(retry.Members, SCIMGroupMember{Value: "user-b", Display: "B"})
	if err := dbUpdateGroup(ctx, pool, tenantID, retry); err != nil {
		t.Fatalf("retry after re-read must succeed: %v", err)
	}
	final, _ := dbGetGroup(ctx, pool, tenantID, id)
	if len(final.Members) != 2 {
		t.Fatalf("retry merge lost members: %+v", final.Members)
	}
}
