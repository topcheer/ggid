package repository

// (#937 R51) token-family lost-update legs. The theft flag in
// oauth_token_families must never go true -> false, no matter how
// MarkTheft and RegisterRotation interleave:
//
//  1. MarkTheft is a SINGLE atomic Exec with NO read (the old
//     get->shape->put read-modify-write was the lost-update window).
//  2. The atomic MarkTheft upsert shapes flag + member revocations
//     server-side (ON CONFLICT branch merges, never wholesale-replaces).
//  3. RegisterRotation's put() carries the theft-preservation guard:
//     ON CONFLICT re-ORs theft_detected=true onto the incoming record,
//     so a rotation built from a pre-theft snapshot cannot erase the flag.
//
// The full SQL semantics (jsonb merge correctness) need a live PG - recorded
// in #937 (same precedent as #929/#930/#933/#936). These legs pin the
// protocol shape that closes the interleaving.

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMarkTheft_SingleAtomicExec_NoRead_R937(t *testing.T) {
	fp := &famPool{readErr: stderrors.New("simulated read failure")}
	store := &PGTokenFamilyStore{pool: fp}

	if err := store.MarkTheft(context.Background(), "fam-r937"); err != nil {
		t.Fatalf("leg1: MarkTheft must not read the row at all, got err: %v", err)
	}
	if fp.queries != 0 {
		t.Fatalf("leg1: MarkTheft must issue zero QueryRow calls, got %d", fp.queries)
	}
	if len(fp.execSQL) != 1 {
		t.Fatalf("leg1: MarkTheft must be exactly one Exec, got %d", len(fp.execSQL))
	}
	sql := fp.execSQL[0]
	for _, want := range []string{
		"ON CONFLICT (id) DO UPDATE",
		"'{theft_detected}', 'true'::jsonb",
		"jsonb_array_elements", // member revocation merge server-side
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("leg2: atomic upsert must shape %q server-side, sql=%s", want, sql)
		}
	}
	// (sa-79 follow-up) was a dead always-false pattern; the meaningful pin
	// is that the OLD wholesale form is absent from the atomic upsert.
	if strings.Contains(sql, "SET data = EXCLUDED.data") {
		t.Fatalf("leg2: upsert must not wholesale-replace data (old SET data = EXCLUDED.data form present)")
	}
}

func TestRegisterRotation_PutPreservesTheftFlag_R937(t *testing.T) {
	fp := &famPool{readErr: pgx.ErrNoRows} // fresh family -> one put
	store := &PGTokenFamilyStore{pool: fp}

	if err := store.RegisterRotation(context.Background(), "fam-r937b", "old-1", "new-1"); err != nil {
		t.Fatalf("leg3 setup: RegisterRotation on fresh family: %v", err)
	}
	if len(fp.execSQL) != 1 {
		t.Fatalf("leg3: expected exactly one put(), got %d", len(fp.execSQL))
	}
	sql := fp.execSQL[0]
	if !strings.Contains(sql, "oauth_token_families.data -> 'theft_detected' = 'true'::jsonb") {
		t.Fatalf("leg3: put() must guard on the CURRENT row's theft flag, sql=%s", sql)
	}
	if !strings.Contains(sql, "jsonb_build_object('theft_detected', 'true'::jsonb)") {
		t.Fatalf("leg3: put() must re-OR the flag onto EXCLUDED.data, sql=%s", sql)
	}
}
