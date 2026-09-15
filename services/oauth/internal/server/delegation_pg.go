package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgDelegationStore struct{ pool *pgxpool.Pool }

type delegationAdapter struct {
	pg *pgDelegationStore
	// In-memory fallback legs. Always initialized (#748 R492): the
	// previous lazy-init meant a nil-pool construction left mu/chains nil
	// and the fallback branches below dereferenced them (panic trap).
	mu     sync.RWMutex
	chains map[string][]DelegationEntry
}

var delegationAdapterVar *delegationAdapter

func newDelegationAdapter(pool *pgxpool.Pool) *delegationAdapter {
	a := &delegationAdapter{chains: map[string][]DelegationEntry{}}
	if pool != nil {
		a.pg = &pgDelegationStore{pool: pool}
		ctx := context.Background()
		if err := a.pg.EnsureSchema(ctx); err != nil {
			// Honest failure: report the schema error instead of silently
			// proceeding as if the table existed (fail-open on later ops).
			slog.Error("oauth: delegation_chains EnsureSchema failed", "error", err)
		}
	}
	return a
}

// EnsureSchema drifts from the migration set by design-tolerance only
// (migration is the schema truth); kept for first-boot on bare databases.
func (s *pgDelegationStore) EnsureSchema(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS delegation_chains (token_id TEXT PRIMARY KEY, chain JSONB NOT NULL DEFAULT '[]', created_at TIMESTAMPTZ DEFAULT NOW())`)
	return err
}

func (s *pgDelegationStore) Put(ctx context.Context, tokenID string, chain []DelegationEntry) error {
	chainJSON, err := json.Marshal(chain)
	if err != nil {
		// (#748) previously swallowed - a marshal failure wrote the empty
		// slice's JSON anyway via the ignored variable.
		return fmt.Errorf("delegation Put marshal: %w", err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO delegation_chains (token_id, chain, created_at) VALUES ($1,$2,NOW()) ON CONFLICT (token_id) DO UPDATE SET chain=$2`, tokenID, chainJSON)
	return err
}

func (s *pgDelegationStore) Get(ctx context.Context, tokenID string) ([]DelegationEntry, bool) {
	var chainBytes []byte
	err := s.pool.QueryRow(ctx, `SELECT chain FROM delegation_chains WHERE token_id = $1`, tokenID).Scan(&chainBytes)
	if err != nil {
		// (#748) distinguish honest miss from failure: not-found is a clean
		// miss; any other DB error is logged (previously silently masked by
		// falling through to the in-memory map without any signal).
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("oauth: delegation_chains Get failed", "error", err)
		}
		return nil, false
	}
	var chain []DelegationEntry
	if err := json.Unmarshal(chainBytes, &chain); err != nil {
		// (#748) corrupted stored chain: fail closed (treat as miss) with a
		// log line instead of silently returning a zero-length chain as ok.
		slog.Warn("oauth: delegation_chains Get decode failed", "error", err)
		return nil, false
	}
	return chain, true
}

func (a *delegationAdapter) Put(tokenID string, chain []DelegationEntry) {
	if a.pg != nil {
		if err := a.pg.Put(context.Background(), tokenID, chain); err != nil {
			// (#748) previously the error was dropped entirely.
			slog.Warn("oauth: delegation chain Put failed", "token_id", tokenID, "error", err)
		}
		return
	}
	a.mu.Lock()
	a.chains[tokenID] = chain
	a.mu.Unlock()
}

func (a *delegationAdapter) Get(tokenID string) ([]DelegationEntry, bool) {
	if a.pg != nil {
		if c, ok := a.pg.Get(context.Background(), tokenID); ok {
			return c, true
		}
		// DB leg answered (miss or logged failure): do NOT silently serve
		// the memory map - with a configured pool the memory map is never
		// written, so this only masked failures as "not found" (#748).
		return nil, false
	}
	a.mu.RLock()
	c, ok := a.chains[tokenID]
	a.mu.RUnlock()
	return c, ok
}
