package server

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// (#939 R52) nil-ctx regression nail: the DPoP binding persistence legs used
// to pass a NIL context.Context to mapRepoVar (Store(nil,...)/Get(nil,...)).
// In PG mode (pool != nil) pgx has no nil-ctx defense - Acquire(ctx)
// dereferences it and PANICS - on the token-issuance path (server.go
// TryBindTokenToDPoP call). Tests never saw it because the mapRepo fallback
// (pool == nil) ignores ctx entirely.
//
// Legs (unreachable-database reverse proof, #929/#936 nil-pool style):
//  1. PG-mode bind against an unreachable DB fails CLOSED (false) - the
//     #225 R89 fail-closed semantics - WITHOUT panicking. The old nil-ctx
//     code panicked before the dial error could even surface.
//  2. PG-mode binding READ surfaces the infra error (non-nil err), so
//     callers answer 503 instead of "not bound".
//  3. Source nail: no mapRepoVar call in this package may pass a literal
//     nil context ever again.
func TestDPoPBind_PGModeNilCtxFailsClosed(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://nobody:nopass@127.0.0.1:1/nilctx_r939?sslmode=disable")
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.ConnectTimeout = 2 * time.Second
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("lazy pool: %v", err)
	}
	defer pool.Close()

	token := "tok-r939-nilctx"
	dpopCache.Delete(token)

	prev := mapRepoVar
	mapRepoVar = newOAuthMapRepo(pool)
	defer func() { mapRepoVar = prev }()

	// Leg 1: must fail closed, not panic. A panic here fails the test hard
	// (the old nil-ctx code panicked inside pgx Acquire).
	if TryBindTokenToDPoP(context.Background(), token, "jkt-r939") {
		t.Fatal("bind against unreachable DB must fail closed, got success")
	}

	// Leg 2: the read error must surface as an error, never as a clean miss.
	if _, rerr := checkTokenDPoPBindingE(context.Background(), token); rerr == nil {
		t.Fatal("unreachable DB read must surface an infra error, got nil (would answer as not-bound)")
	}
}

// Leg 3: source nail - no literal nil ctx on the mapRepo call surface.
func TestDPoPBind_NoNilContextOnMapRepo(t *testing.T) {
	entries, err := sourceScan(".")
	if err != nil {
		t.Skipf("source nail skipped: %v", err)
	}
	bad := []string{}
	for name, body := range entries {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, pat := range []string{"mapRepoVar.Store(nil", "mapRepoVar.Get(nil", "mapRepoVar.List(nil", "mapRepoVar.Delete(nil"} {
			if strings.Contains(body, pat) {
				bad = append(bad, name+": "+pat)
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("nil-context persistence calls remain (#939): %v", bad)
	}
}

// sourceScan reads every .go file in dir into a name->body map.
func sourceScan(dir string) (map[string]string, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") {
			continue
		}
		b, err := os.ReadFile(de.Name())
		if err != nil {
			return nil, err
		}
		out[de.Name()] = string(b)
	}
	return out, nil
}
