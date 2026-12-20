package repository

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The refresh replay grace's statements on a real PostgreSQL (the in-memory
// repository mirrors them; only the database proves the SQL): run when
// GGID_TEST_DATABASE_URL points at a throwaway database. The migration 086
// file is executed here as well, and the legacy path without its columns.
//
//	go test ./services/oauth/internal/repository/ -run TestPGRefreshReplay -v
func TestPGRefreshReplayStatementsRunOnADatabase(t *testing.T) {
	url := os.Getenv("GGID_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	// The table as migration 058 makes it, then migration 086 on top.
	_, err = pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS oidc_refresh_tokens (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL, user_id UUID NOT NULL,
		client_id UUID NOT NULL, token_hash TEXT NOT NULL, scope TEXT NOT NULL DEFAULT '',
		expires_at TIMESTAMPTZ NOT NULL, revoked BOOLEAN NOT NULL DEFAULT FALSE,
		used BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		family_id TEXT, session_id UUID)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	migration, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "migrations", "086_refresh_token_replay_grace.sql"))
	if err != nil {
		t.Fatalf("read migration 086: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("migration 086 does not run on a real database: %v", err)
	}
	// And the service's own boot-time statement (the PG family store).
	if err := NewPGTokenFamilyStore(pool).EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	repo := NewPGIDTokenRepository(pool)
	claimer, ok := repo.(interface {
		ClaimRefreshReplay(ctx context.Context, tenantID uuid.UUID, tokenHash, familyID string, grace time.Duration) (bool, time.Time, error)
	})
	if !ok {
		t.Fatal("the PostgreSQL repository does not offer ClaimRefreshReplay")
	}
	counter, ok := repo.(interface {
		CountLiveRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) (int, error)
	})
	if !ok {
		t.Fatal("the PostgreSQL repository does not offer CountLiveRefreshTokensByFamily")
	}
	tenant := uuid.New()
	seed := func(name string) string {
		t.Helper()
		hash := "hash-" + name + "-" + uuid.NewString()
		_, err := pool.Exec(ctx, `INSERT INTO oidc_refresh_tokens (tenant_id, user_id, client_id, token_hash, expires_at, family_id)
			VALUES ($1, $2, $3, $4, now() + interval '1 day', 'fam-' || $5)`, tenant, uuid.New(), uuid.New(), hash, name)
		if err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
		return hash
	}
	state := func(hash string) (used, revoked bool, usedAt, replayedAt *time.Time) {
		t.Helper()
		err := pool.QueryRow(ctx, `SELECT used, revoked, used_at, replayed_at FROM oidc_refresh_tokens WHERE tenant_id = $1 AND token_hash = $2`, tenant, hash).
			Scan(&used, &revoked, &usedAt, &replayedAt)
		if err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return
	}
	grace := 30 * time.Second

	// 1. A rotation records when it consumed the token.
	a := seed("a")
	seed("a") // the live successor of that rotation
	consumed, err := repo.ConsumeRefreshToken(ctx, tenant, a)
	if err != nil || !consumed {
		t.Fatalf("consume a: consumed=%v err=%v", consumed, err)
	}
	used, revoked, usedAt, replayedAt := state(a)
	if !used || !revoked || usedAt == nil {
		t.Fatalf("after a rotation: used=%v revoked=%v used_at=%v, want true true <a time>", used, revoked, usedAt)
	}
	if age := time.Since(*usedAt); age < -time.Second || age > time.Minute {
		t.Errorf("used_at is not the database's now(): %v old", age)
	}
	// And the record the service reads carries it: the theft response of a
	// spent root token depends on telling a rotation's consume from a mere
	// revocation.
	if rec, err := repo.GetRefreshToken(ctx, tenant, a); err != nil || rec == nil || rec.UsedAt == nil {
		t.Errorf("the record handed to the service has no used_at after a rotation (err %v)", err)
	} else if !rec.UsedAt.Equal(*usedAt) {
		t.Errorf("the record's used_at %v differs from the row's %v", rec.UsedAt, usedAt)
	}

	// 2. The first replay inside the window is claimed; the second is not.
	claimed, got, err := claimer.ClaimRefreshReplay(ctx, tenant, a, "fam-a", grace)
	if err != nil || !claimed {
		t.Fatalf("first claim: claimed=%v err=%v", claimed, err)
	}
	if got.Equal(time.Time{}) || !got.Equal(*usedAt) {
		t.Errorf("the claim reports %v as the rotation's time, the row says %v", got, usedAt)
	}
	_, _, usedAt, replayedAt = state(a)
	if replayedAt == nil {
		t.Error("the accepted replay left replayed_at NULL")
	}
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, a, "fam-a", grace); err != nil || claimed {
		t.Errorf("second claim: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// 3. Outside the window: the database's clock decides.
	b := seed("b")
	seed("b") // the live successor
	if _, err := repo.ConsumeRefreshToken(ctx, tenant, b); err != nil {
		t.Fatalf("consume b: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET used_at = now() - interval '90 seconds' WHERE tenant_id = $1 AND token_hash = $2`, tenant, b); err != nil {
		t.Fatalf("age b: %v", err)
	}
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, b, "fam-b", grace); err != nil || claimed {
		t.Errorf("a replay 90s after the rotation with a 30s window: claimed=%v err=%v, want false <nil>", claimed, err)
	}
	// And a wider window would have taken it: the window is the only difference.
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, b, "fam-b", 5*time.Minute); err != nil || !claimed {
		t.Errorf("the same replay inside a wider window: claimed=%v err=%v, want true <nil>", claimed, err)
	}

	// 4. A token revoked on logout (RFC 7009) was never consumed by a rotation.
	c := seed("c")
	if err := repo.RevokeRefreshToken(ctx, tenant, c); err != nil {
		t.Fatalf("revoke c: %v", err)
	}
	used, revoked, usedAt, _ = state(c)
	if !revoked {
		t.Fatalf("revoke c: revoked=%v", revoked)
	}
	if usedAt != nil {
		t.Errorf("a logout revocation wrote used_at (used=%v); such a token must get no grace", used)
	}
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, c, "fam-c", grace); err != nil || claimed {
		t.Errorf("a replay of a token revoked on logout: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// 5. A row consumed before the column existed (used, no used_at) gets no grace.
	d := seed("d")
	if _, err := pool.Exec(ctx, `UPDATE oidc_refresh_tokens SET used = true, revoked = true WHERE tenant_id = $1 AND token_hash = $2`, tenant, d); err != nil {
		t.Fatalf("age d: %v", err)
	}
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, d, "fam-d", grace); err != nil || claimed {
		t.Errorf("a replay of a row without used_at: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// 6. The family sweep marks every token of that family and no other.
	revoker, ok := repo.(interface {
		RevokeRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) error
	})
	if !ok {
		t.Fatal("the PostgreSQL repository does not offer RevokeRefreshTokensByFamily")
	}
	e := seed("e")
	seed("e")      // its sibling
	x := seed("x") // another family, must stay live
	if err := revoker.RevokeRefreshTokensByFamily(ctx, tenant, "fam-e"); err != nil {
		t.Fatalf("revoke family e: %v", err)
	}
	if _, revoked, _, _ = state(e); !revoked {
		t.Error("the family sweep left its own token live")
	}
	if _, revoked, _, _ = state(x); revoked {
		t.Error("the family sweep touched another family's token")
	}
	// A token no rotation ever consumed reads back with no used_at (NULL), as
	// every first refresh of a token does.
	if rec, err := repo.GetRefreshToken(ctx, tenant, x); err != nil || rec == nil {
		t.Errorf("read back a token that was never consumed: %v", err)
	} else if rec.Used || rec.Revoked || rec.UsedAt != nil || rec.FamilyID != "fam-x" {
		t.Errorf("a token that was never consumed reads back used=%v revoked=%v usedAt=%v family=%q, want false false <nil> fam-x", rec.Used, rec.Revoked, rec.UsedAt, rec.FamilyID)
	}
	if n, err := counter.CountLiveRefreshTokensByFamily(ctx, tenant, "fam-e"); err != nil || n != 0 {
		t.Errorf("the swept family reports %d live tokens (err %v), want 0", n, err)
	}
	if n, err := counter.CountLiveRefreshTokensByFamily(ctx, tenant, "fam-x"); err != nil || n != 1 {
		t.Errorf("the untouched family reports %d live tokens (err %v), want 1", n, err)
	}

	// 6b. A consumed token inside the window whose family was swept since: the
	// successor is gone, so there is no lost answer to make good.
	swept := seed("g")
	seed("g")
	if _, err := repo.ConsumeRefreshToken(ctx, tenant, swept); err != nil {
		t.Fatalf("consume g: %v", err)
	}
	if err := revoker.RevokeRefreshTokensByFamily(ctx, tenant, "fam-g"); err != nil {
		t.Fatalf("revoke family g: %v", err)
	}
	if claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, swept, "fam-g", grace); err != nil || claimed {
		t.Errorf("a replay after its family was swept: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// 7. Concurrent claims of one freshly consumed token: exactly one wins.
	f := seed("f")
	seed("f") // the live successor
	if _, err := repo.ConsumeRefreshToken(ctx, tenant, f); err != nil {
		t.Fatalf("consume f: %v", err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, _, err := claimer.ClaimRefreshReplay(ctx, tenant, f, "fam-f", grace)
			if err != nil {
				t.Errorf("concurrent claim: %v", err)
				return
			}
			if claimed {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d of 8 concurrent claims won, want exactly 1", wins)
	}

	// 8. A database without the two columns: rotation keeps working through the
	// fallback statement, and there is no grace to give (not an error).
	legacyURL := url + "&options=-c%20search_path%3Dlegacy"
	if !strings.Contains(url, "?") {
		legacyURL = url + "?options=-c%20search_path%3Dlegacy"
	}
	legacyPool, err := pgxpool.New(ctx, legacyURL)
	if err != nil {
		t.Fatalf("legacy connect: %v", err)
	}
	defer legacyPool.Close()
	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS legacy`); err != nil {
		t.Fatalf("legacy schema: %v", err)
	}
	if _, err := legacyPool.Exec(ctx, `CREATE TABLE IF NOT EXISTS oidc_refresh_tokens (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL, user_id UUID NOT NULL,
		client_id UUID NOT NULL, token_hash TEXT NOT NULL, scope TEXT NOT NULL DEFAULT '',
		expires_at TIMESTAMPTZ NOT NULL, revoked BOOLEAN NOT NULL DEFAULT FALSE,
		used BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		family_id TEXT, session_id UUID)`); err != nil {
		t.Fatalf("legacy table: %v", err)
	}
	legacy := NewPGIDTokenRepository(legacyPool)
	legacyClaimer, ok := legacy.(interface {
		ClaimRefreshReplay(ctx context.Context, tenantID uuid.UUID, tokenHash, familyID string, grace time.Duration) (bool, time.Time, error)
	})
	if !ok {
		t.Fatal("the PostgreSQL repository does not offer ClaimRefreshReplay (legacy)")
	}
	g := "hash-g-" + uuid.NewString()
	if _, err := legacyPool.Exec(ctx, `INSERT INTO oidc_refresh_tokens (tenant_id, user_id, client_id, token_hash, expires_at) VALUES ($1, $2, $3, $4, now() + interval '1 day')`,
		tenant, uuid.New(), uuid.New(), g); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	if consumed, err := legacy.ConsumeRefreshToken(ctx, tenant, g); err != nil || !consumed {
		t.Errorf("legacy table, consume: consumed=%v err=%v, want true <nil>", consumed, err)
	}
	if rec, err := legacy.GetRefreshToken(ctx, tenant, g); err != nil || rec == nil || !rec.Used || rec.UsedAt != nil {
		t.Errorf("legacy table, read back: err=%v, want a record that is used and has no used_at", err)
	}
	if claimed, _, err := legacyClaimer.ClaimRefreshReplay(ctx, tenant, g, "fam-legacy", grace); err != nil || claimed {
		t.Errorf("legacy table, claim: claimed=%v err=%v, want false <nil> (no grace, not an error)", claimed, err)
	}
	if _, err := legacyPool.Exec(ctx, `DROP SCHEMA IF EXISTS legacy CASCADE`); err != nil {
		t.Fatalf("drop legacy schema: %v", err)
	}
	_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS oidc_refresh_tokens`)
}
