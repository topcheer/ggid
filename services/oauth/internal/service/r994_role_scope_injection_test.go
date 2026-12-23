package service

// (#994 R71) pins the mint-side scope-token gate in fetchUserRolesAndKeys:
// role keys are joined into the whitespace-separated scope claim by all
// three user-token grants (password/refresh/authorization_code) and the
// gateway splits the claim with strings.Fields - so a DB row whose key is
// "editor platform:admin" (creation-side gate now rejects new ones, but
// pre-existing rows / any other write leg are covered here) must NOT
// survive into the keys slice, while names (the roles claim array, not
// whitespace-joined) keep flowing and legitimate seed keys
// ("platform:admin"/"tenant:admin"/"admin") MUST survive - unlike
// FilterSafeScopes there is deliberately no prefix blocklist here.

import (
	"context"
	"strings"
	"testing"
	"time"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// r994Rows serves a fixed slice of (name, key) rows for the user_roles join.
type r994Rows struct {
	*emptyRows
	rows [][2]string
	idx  int
}

func (r *r994Rows) Next() bool { r.idx++; return r.idx <= len(r.rows) }
func (r *r994Rows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	if n, ok := dest[0].(*string); ok {
		*n = row[0]
	}
	if k, ok := dest[1].(*string); ok {
		*k = row[1]
	}
	return nil
}

// r994Pool answers the user_roles/roles join with the armed rows and
// everything else with the honest empty shape (emptyRows for Query,
// errFakeNoRows for QueryRow).
type r994Pool struct {
	roleRows [][2]string
}

func (p *r994Pool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error { return errFakeNoRows }}
}

func (p *r994Pool) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if len(sql) > 20 && strings.Contains(sql, "FROM user_roles") {
		return &r994Rows{rows: p.roleRows}, nil
	}
	return &emptyRows{}, nil
}

func (p *r994Pool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

func TestFetchUserRolesAndKeys_ScopeTokenGate_r994(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	svc.SetPool(&r994Pool{roleRows: [][2]string{
		{"Editor", "editor"},                  // clean custom role
		{"Mole", "editor platform:admin"},     // THE injection vector
		{"Tab Mole", "auditor\ttenant:admin"}, // tab variant
		{"Platform Admin", "platform:admin"},  // legitimate 042 seed key
		{"Admin", "admin"},                    // legacy literal -> normalizeAdminScope downstream
		{"Trailing", "editor "},               // trailing whitespace
	}})

	names, keys, err := svc.fetchUserRolesAndKeys(context.Background(), testTenantID, uuid.New())
	if err != nil {
		t.Fatalf("fetchUserRolesAndKeys: %v", err)
	}

	// keys: only charset-clean tokens survive (gateway Fields can no longer
	// split anything out of them).
	wantKeys := []string{"editor", "platform:admin", "admin"}
	if len(keys) != len(wantKeys) {
		t.Fatalf("keys = %v, want %v (injected keys must be dropped whole, not split)", keys, wantKeys)
	}
	for i, k := range wantKeys {
		if keys[i] != k {
			t.Fatalf("keys[%d] = %q, want %q (full: %v)", i, keys[i], k, keys)
		}
	}

	// names: the roles claim is a JSON array (no whitespace splitting), so
	// every row's display name keeps flowing - including the mole row's.
	wantNames := []string{"Editor", "Mole", "Tab Mole", "Platform Admin", "Admin", "Trailing"}
	if len(names) != len(wantNames) {
		t.Fatalf("names = %v, want %v (names must be unaffected by the key gate)", names, wantNames)
	}
}

// End-to-end leg: the password grant's scope string must not contain a
// discrete platform:admin even when the DB join returns the injected row.
func TestPasswordGrant_ScopeClaimInjectionNeutralized_r994(t *testing.T) {
	svc, clientStore, _, _ := newTestOAuthService()

	client, err := svc.CreateClient(context.Background(), &CreateClientInput{
		TenantID:   testTenantID,
		Name:       "r994-scope-injection-client",
		Type:       domain.ClientTypeConfidential,
		GrantTypes: []string{"password"},
	})
	if err != nil {
		t.Fatalf("CreateClient: %v", err)
	}
	_ = clientStore

	pool := &r994Pool{roleRows: [][2]string{
		{"Mole", "editor platform:admin"},
		{"Admin", "admin"},
	}}
	svc.SetPool(pool)

	// Password verification needs a real credential hash for the fake user.
	credHash, err := pkgcrypto.HashPassword("r994-Password1!")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	pool2 := &r994CredPool{r994Pool: r994Pool{roleRows: pool.roleRows}, credHash: credHash}
	svc.SetPool(pool2)

	userID := uuid.New()
	pool2.userID = userID

	resp, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID:     testTenantID,
		Username:     "mole@example.com",
		Password:     "r994-Password1!",
		ClientID:     client.Client.ClientID,
		ClientSecret: client.ClientSecret,
		Scope:        []string{"openid"},
	})
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}

	if strings.Contains(resp.Scope, "platform:admin") {
		t.Fatalf("scope claim %q contains discrete platform:admin - injection survived (pre-fix: Fields split \"editor platform:admin\")", resp.Scope)
	}
	if !strings.Contains(resp.Scope, "tenant:admin") {
		t.Fatalf("scope claim %q lost tenant:admin - the literal \"admin\" key must still flow (normalizeAdminScope maps it)", resp.Scope)
	}
	if !strings.Contains(resp.Scope, "openid") {
		t.Fatalf("scope claim %q lost requested openid scope", resp.Scope)
	}
}

// r994CredPool arms the credential lookup legs on top of r994Pool
// (user + credentials rows, mirroring the fakePool pattern from
// password_grant_test.go).
type r994CredPool struct {
	r994Pool
	userID   uuid.UUID
	credHash string
}

func (p *r994CredPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "FROM users") && strings.Contains(sql, "username") {
		return fakeRow{scanFn: func(dest ...any) error {
			// SELECT u.id, c.secret, u.email_verified: a verified account.
			if len(dest) >= 2 {
				if idp, ok := dest[0].(*uuid.UUID); ok {
					*idp = p.userID
				}
				if sp, ok := dest[1].(*string); ok {
					*sp = p.credHash
				}
				if len(dest) >= 3 {
					if ev, ok := dest[2].(*bool); ok {
						*ev = true
					}
				}
				return nil
			}
			return errFakeNoRows
		}}
	}
	if strings.Contains(sql, "FROM credentials") {
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 1 {
				if sp, ok := dest[0].(*string); ok {
					*sp = p.credHash
					return nil
				}
			}
			return errFakeNoRows
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return errFakeNoRows }}
}

var _ = time.Now // keep time import if unused legs shift
