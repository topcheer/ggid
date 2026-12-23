package server

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
)

// Account deletion must take the user's tokens down with the account. Until
// r263 the handler only updated PostgreSQL, and the gateway honors nothing
// but the Redis JTI blocklist and the revoked-before watermark: a deleted
// account's access token kept opening authenticated routes until it expired
// (seen on the production deployment, 2026-12-10).

// deletionSessionRepo / deletionRefreshRepo record the key the revocation step
// asks for, and fail the way a database outage does.
type deletionSessionRepo struct {
	service.SessionRepo
	tenant, user uuid.UUID
	fail         bool
}

func (f *deletionSessionRepo) ListActiveJTIForUser(_ context.Context, tenantID, userID uuid.UUID) ([]domain.SessionJTI, error) {
	f.tenant, f.user = tenantID, userID
	if f.fail {
		return nil, errors.New("db down")
	}
	return nil, nil
}

func (f *deletionSessionRepo) RevokeAllForUser(_ context.Context, tenantID, userID, _ uuid.UUID) error {
	f.tenant, f.user = tenantID, userID
	if f.fail {
		return errors.New("db down")
	}
	return nil
}

type deletionRefreshRepo struct {
	service.RefreshTokenRepo
	fail bool
}

func (f *deletionRefreshRepo) RevokeAllForUser(context.Context, uuid.UUID, uuid.UUID) error {
	if f.fail {
		return errors.New("db down")
	}
	return nil
}

func newDeletionHandler(sessionFail, refreshFail bool) (*Handler, *deletionSessionRepo) {
	sessions := &deletionSessionRepo{fail: sessionFail}
	mgr := service.NewSessionRevocationManager(sessions, &deletionRefreshRepo{fail: refreshFail}, ggidauth.NewJTIBlocklist(nil), nil, nil)
	return &Handler{revocationMgr: mgr}, sessions
}

func TestAccountDeletionRevokesTheTokensOfTheAccount(t *testing.T) {
	h, sessions := newDeletionHandler(false, false)
	user, tenant := uuid.New(), uuid.New()

	if err := h.revokeTokensOnAccountDeletion(context.Background(), user.String(), tenant.String()); err != nil {
		t.Fatalf("revocation failed: %v", err)
	}
	if sessions.user != user || sessions.tenant != tenant {
		t.Fatalf("revoked (%s, %s), want the account being deleted (%s, %s)",
			sessions.tenant, sessions.user, tenant, user)
	}
}

// A revocation whose database writes both failed leaves every token alive;
// the caller must hear about it instead of reporting the account deleted.
func TestAccountDeletionReportsAFailedRevocation(t *testing.T) {
	h, _ := newDeletionHandler(true, true)
	user, tenant := uuid.New(), uuid.New()

	if err := h.revokeTokensOnAccountDeletion(context.Background(), user.String(), tenant.String()); err == nil {
		t.Fatal("a revocation that failed as a whole must be returned, not swallowed")
	}
}

func TestAccountDeletionWithoutARevocationManagerIsANoop(t *testing.T) {
	h := &Handler{}
	user, tenant := uuid.New(), uuid.New()

	if err := h.revokeTokensOnAccountDeletion(context.Background(), user.String(), tenant.String()); err != nil {
		t.Fatalf("no revocation manager means nothing to revoke, got %v", err)
	}
}

func TestAccountDeletionRefusesKeysThatAreNotTheAccount(t *testing.T) {
	h, sessions := newDeletionHandler(false, false)
	user, tenant := uuid.New(), uuid.New()

	for _, tc := range []struct{ user, tenant string }{
		{"not-a-uuid", tenant.String()},
		{user.String(), ""},
	} {
		if err := h.revokeTokensOnAccountDeletion(context.Background(), tc.user, tc.tenant); err == nil {
			t.Fatalf("user %q tenant %q: an unparsable key must be refused", tc.user, tc.tenant)
		}
	}
	if sessions.user != uuid.Nil || sessions.tenant != uuid.Nil {
		t.Fatal("nothing may be revoked under a key that is not the account")
	}
}

// The revocation is worth something only if it runs before the first deletion
// statement and returns on failure: after the soft delete the password no
// longer verifies, so a client could never retry. This reads the handler the
// way account_deletion_sql_test.go does.
func TestAccountDeletionRevokesTokensBeforeItDeletesAnything(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var handler *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "handleAccountDeletion" {
			handler = fn
		}
	}
	if handler == nil {
		t.Fatal("handleAccountDeletion not found")
	}

	var revokeAt, firstDeleteAt token.Pos
	var revokeGuard *ast.IfStmt
	ast.Inspect(handler.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "revokeTokensOnAccountDeletion" {
			revokeAt = call.Pos()
		}
		if len(call.Args) < 2 {
			return true
		}
		if sel, ok := call.Args[1].(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "accountDeletionSQL" && (firstDeleteAt == token.NoPos || call.Pos() < firstDeleteAt) {
				firstDeleteAt = call.Pos()
			}
		}
		return true
	})
	ast.Inspect(handler.Body, func(n ast.Node) bool {
		if ifStmt, ok := n.(*ast.IfStmt); ok && revokeAt != token.NoPos && ifStmt.Pos() < revokeAt && revokeAt < ifStmt.End() {
			revokeGuard = ifStmt
		}
		return true
	})

	switch {
	case revokeAt == token.NoPos:
		t.Fatal("handleAccountDeletion never revokes the account's tokens")
	case firstDeleteAt == token.NoPos:
		t.Fatal("handleAccountDeletion no longer runs the deletion statements")
	case revokeAt > firstDeleteAt:
		t.Fatal("the tokens are revoked after a deletion statement has run")
	}
	if revokeGuard == nil {
		t.Fatal("the revocation call is not guarded")
	}
	usesDeletionStatement := false
	ast.Inspect(revokeGuard.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "accountDeletionSQL" {
				usesDeletionStatement = true
			}
		}
		return true
	})
	if _, ok := revokeGuard.Body.List[len(revokeGuard.Body.List)-1].(*ast.ReturnStmt); !ok || usesDeletionStatement {
		t.Fatal("a failed revocation must return without deleting anything")
	}
}
