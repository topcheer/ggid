package repository

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pg_token_family_store.go — Task-E: PostgreSQL-backed refresh-token family
// registry. Shares the oauth_token_families JSONB table (created by the
// server map repo's EnsureSchema) so the /token-families API view and the
// service-layer reuse detection read/write the same records.

// familyStorePool is the pgx surface PGTokenFamilyStore needs - narrow so
// tests can fake it (the constructor still only accepts real pools).
type familyStorePool interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// PGTokenFamilyStore implements service.TokenFamilyStore over
// oauth_token_families (id = family_id, data = family record JSON).
type PGTokenFamilyStore struct {
	pool familyStorePool
}

// NewPGTokenFamilyStore creates the store and ensures the table exists.
func NewPGTokenFamilyStore(pool *pgxpool.Pool) *PGTokenFamilyStore {
	return &PGTokenFamilyStore{pool: pool}
}

// EnsureSchema creates the backing table (idempotent).
func (s *PGTokenFamilyStore) EnsureSchema(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS oauth_token_families (
			id TEXT PRIMARY KEY, data JSONB DEFAULT '{}', created_at TIMESTAMPTZ DEFAULT now()
		);
		ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS family_id TEXT;
		CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_family ON oidc_refresh_tokens(family_id);
		-- The refresh replay grace (migration 086): when a rotation consumed a
		-- token, and when its one permitted replay was accepted.
		ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS used_at TIMESTAMPTZ;
		ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS replayed_at TIMESTAMPTZ;
	`)
	return err
}

func (s *PGTokenFamilyStore) get(ctx context.Context, familyID string) (map[string]any, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT data FROM oauth_token_families WHERE id = $1`, familyID).Scan(&raw)
	if err != nil {
		// (#212 R83) "family not present yet" is a legitimate fresh-family
		// case - everything else (conn failure, table missing, RLS) is an
		// infrastructure error the caller must see so it never overwrites
		// real history with a rebuilt-from-scratch record.
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *PGTokenFamilyStore) put(ctx context.Context, familyID string, data map[string]any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	// (#937 R51) lost-update guard: the caller built `data` from a snapshot
	// that may predate a concurrent MarkTheft. A wholesale replace could then
	// erase theft_detected=true written in between (get v0 -> MarkTheft puts
	// theft -> RegisterRotation puts a v0-based record without the flag),
	// defeating the #336 R147 post-insert guard whose registry arm reads
	// exactly this flag. Preserve the flag server-side: once true, never false.
	_, err = s.pool.Exec(ctx, `
		INSERT INTO oauth_token_families (id, data, created_at) VALUES ($1, $2, now())
		ON CONFLICT (id) DO UPDATE SET data =
			CASE WHEN oauth_token_families.data -> 'theft_detected' = 'true'::jsonb
				THEN EXCLUDED.data || jsonb_build_object('theft_detected', 'true'::jsonb)
				ELSE EXCLUDED.data END
	`, familyID, raw)
	return err
}

// RegisterRotation records oldTokenID → newTokenID. A second rotation of the
// same old token flags theft_detected (defense in depth alongside the
// Used/Revoked check in the refresh flow).
func (s *PGTokenFamilyStore) RegisterRotation(ctx context.Context, familyID, oldTokenID, newTokenID string) error {
	// (#212 R83) a failed read must NOT be treated as "new family": put()
	// replaces the row wholesale, so a rebuilt empty record would wipe the
	// rotation history and reset theft_detected.
	existing, err := s.get(ctx, familyID)
	if err != nil {
		return fmt.Errorf("token family read failed, refusing to overwrite: %w", err)
	}
	data := familyRecordToJSONRepo(existing, familyID, oldTokenID, newTokenID, time.Now())
	return s.put(ctx, familyID, data)
}

// MarkTheft flags the family and marks every member revoked.
func (s *PGTokenFamilyStore) MarkTheft(ctx context.Context, familyID string) error {
	// (#937 R51) single-statement atomic upsert. The old get -> shape in Go
	// -> put() read-modify-write raced a concurrent RegisterRotation: the
	// rotation's wholesale put could overwrite the theft record built from
	// a pre-theft snapshot, erasing theft_detected and letting the #336
	// R147 post-insert guard pass a 30-day refresh token in a family already
	// judged stolen. Here the flag set AND the member-revocation merge happen
	// server-side in one statement, so no interleaving can drop the flag.
	// (This also subsumes the #212 R83 failed-read guard for this path: with
	// no read at all there is no failed-read overwrite surface.)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_token_families (id, data, created_at)
		VALUES ($1, jsonb_build_object('family_id', $1, 'created_at', now(), 'tokens', '[]'::jsonb, 'theft_detected', 'true'::jsonb), now())
		ON CONFLICT (id) DO UPDATE SET data = jsonb_set(
			CASE WHEN jsonb_typeof(oauth_token_families.data -> 'tokens') = 'array'
				THEN jsonb_set(oauth_token_families.data, '{tokens}',
					(SELECT coalesce(jsonb_agg(jsonb_set(t, '{status}', '"revoked"'::jsonb)), '[]'::jsonb)
						FROM jsonb_array_elements(oauth_token_families.data -> 'tokens') AS t))
				ELSE oauth_token_families.data END,
			'{theft_detected}', 'true'::jsonb)`,
		familyID)
	return err
}

// GetFamily returns the family record for the API view.
func (s *PGTokenFamilyStore) GetFamily(ctx context.Context, familyID string) (map[string]any, error) {
	m, err := s.get(ctx, familyID)
	if err != nil {
		return nil, fmt.Errorf("token family not found: %w", err)
	}
	return m, nil
}

// --- record shaping (mirrors service/token_family.go to keep one JSON shape) ---

func familyRecordToJSONRepo(existing map[string]any, familyID, oldTokenID, newTokenID string, now time.Time) map[string]any {
	data := existing
	if data == nil {
		data = map[string]any{
			"family_id":      familyID,
			"created_at":     now.UTC(),
			"tokens":         []any{},
			"theft_detected": false,
		}
	}
	tokens, _ := data["tokens"].([]any)
	found := false
	for i, t := range tokens {
		tm, ok := t.(map[string]any)
		if !ok {
			continue
		}
		if tid, _ := tm["token_id"].(string); tid == oldTokenID {
			if status, _ := tm["status"].(string); status == "rotated" {
				data["theft_detected"] = true
			}
			tm["status"] = "rotated"
			tm["rotated_to"] = newTokenID
			tokens[i] = tm
			found = true
			break
		}
	}
	if !found {
		tokens = append(tokens, map[string]any{
			"token_id":   oldTokenID,
			"issued_at":  now.UTC(),
			"status":     "rotated",
			"rotated_to": newTokenID,
		})
	}
	tokens = append(tokens, map[string]any{
		"token_id":  newTokenID,
		"issued_at": now.UTC(),
		"status":    "active",
	})
	data["tokens"] = tokens
	return data
}

// (Removed in #937 R51: MarkTheft now shapes the record server-side in one
// atomic statement; the Go read-modify-write variant was the lost-update
// window this fix closes.)
