package repository

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// (#379 R187) UserOwnedTables is the single source of truth for user-delete
// cascades. The drift that motivated it: repo DeleteUser had 15 tables (no
// passkey_credentials), GDPR self-delete 16, tenant wipe missed
// scim_group_members/oidc_refresh_tokens/oidc_id_tokens - orphaning live
// token rows on tenant delete. This pins the must-have members.
func TestUserOwnedTables_CriticalMembers(t *testing.T) {
	have := map[string]bool{}
	for _, tbl := range UserOwnedTables {
		have[tbl.Name] = true
	}
	must := []string{
		"credentials", "passkey_credentials", "user_roles", "mfa_devices",
		"webauthn_credentials", "backup_codes", "sessions",
		"refresh_tokens", "oauth_authorization_codes", "password_history",
		"email_verification_tokens", "user_emails", "scim_group_members",
		"oidc_refresh_tokens", "oidc_id_tokens",
	}
	for _, m := range must {
		if !have[m] {
			t.Errorf("UserOwnedTables must contain %q (a removal reintroduces the #379 orphan class)", m)
		}
	}
	// user_external_identities self-cleans via ON DELETE CASCADE (001_all_up.sql) - keep it OUT.
	if have["user_external_identities"] {
		t.Error("user_external_identities carries ON DELETE CASCADE and must not be hand-cleaned")
	}
	// (#784 R31) api_keys is a tenant-level service key (047 has no user_id
	// column): a `WHERE user_id=` delete on it 42703s and aborts the whole
	// lifecycle tx. It must never re-enter this list without a real user_id
	// column landing in a migration first.
	if have["api_keys"] {
		t.Error("api_keys is tenant-level (no user_id column, 047): a user_id-scoped delete 42703s - add the column first if per-user cleanup is wanted")
	}
}

// The three former copies must all DERIVE from the shared list - a future
// edit reintroducing a hand-written literal would drift again. Source-level
// check: no {name, sql}-style DELETE literals remain in the three files.
func TestUserDeleteCascade_NoHandWrittenCopies(t *testing.T) {
	for _, f := range []string{
		"pg_repo.go",
		"../server/p0_handlers.go",
		"../server/tenant_handlers.go",
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			bl, ok := n.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				return true
			}
			if len(bl.Value) > 30 && bl.Value[1] == '`' && strings.Contains(bl.Value, "DELETE FROM ") && strings.Contains(bl.Value, "user_id = $1 AND tenant_id = $2") {
				t.Errorf("%s still contains a hand-written per-table DELETE literal near %s - derive from UserOwnedTables (#379)", f, fset.Position(bl.Pos()))
			}
			return true
		})
	}
}
