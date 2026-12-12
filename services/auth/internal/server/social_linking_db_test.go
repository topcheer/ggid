package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// Account linking against a real database. The sign-in reads users and
// user_external_identities, two of the tables under row-level security, and
// writes the link there. These tests connect as the application role, which
// sees a tenant's rows only inside a transaction that names the tenant; on a
// bare pooled connection every lookup answers "nobody" and the link insert is
// refused. They are opt-in: set GGID_TEST_DATABASE_URL to a throwaway
// PostgreSQL built from deploy/migrations, connected as a role that does not
// bypass row-level security.

const dbAppleProvider, dbAppleExternalID = "apple", "apple-sub-1"

// linkingAppleEmail is the address the fake Apple answers with (see
// linkingAppleUser); the account seeded for a test carries it.
const linkingAppleEmail = "ada@privaterelay.appleuser.com"

// linkingDB opens the database and returns it with a fresh tenant and a user
// in it. The rows are removed when the test ends.
func linkingDB(t *testing.T) (*pgxpool.Pool, uuid.UUID, uuid.UUID) {
	t.Helper()
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Registered first so that it runs last: the rows are removed while the
	// pool is still open.
	t.Cleanup(pool.Close)
	ctx := context.Background()

	var bypasses bool
	if err := pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypasses); err != nil {
		t.Fatal(err)
	}
	if bypasses {
		t.Skip("the connection's role bypasses row-level security; connect as the application role to run this test")
	}

	tenantID, userID := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $2)`, tenantID, "linking-"+tenantID.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	// The account has an address of its own, different from the one the
	// provider answers with: the identity belongs to no one yet.
	linkingAsTenant(t, pool, tenantID,
		`INSERT INTO users (id, tenant_id, username, email) VALUES ($1, $2, $3, $4)`,
		userID, tenantID, "ada-"+tenantID.String()[:8], "ada-"+tenantID.String()[:8]+"@example.invalid")
	t.Cleanup(func() {
		linkingAsTenant(t, pool, tenantID, `DELETE FROM users WHERE tenant_id = $1`, tenantID)
		if _, err := pool.Exec(context.Background(), `DELETE FROM tenants WHERE id = $1`, tenantID); err != nil {
			t.Errorf("remove tenant: %v", err)
		}
	})
	return pool, tenantID, userID
}

// linkingAsTenant runs one statement as the application role with the tenant named.
func linkingAsTenant(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, sql string, args ...any) {
	t.Helper()
	if err := linkingInTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}); err != nil {
		t.Fatalf("as tenant %s: %v", tenantID, err)
	}
}

func linkingInTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID.String()); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// linkingLinks counts the stored links of a provider identity for a user.
func linkingLinks(t *testing.T, pool *pgxpool.Pool, tenantID, userID uuid.UUID) int {
	t.Helper()
	var n int
	if err := linkingInTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(),
			`SELECT count(*) FROM user_external_identities WHERE provider = $1 AND external_id = $2 AND user_id = $3`,
			dbAppleProvider, dbAppleExternalID, userID).Scan(&n)
	}); err != nil {
		t.Fatalf("count links: %v", err)
	}
	return n
}

// linkingCallback answers the provider's callback for a sign-in and returns
// the response.
func linkingCallback(f *linkingHarness, state string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.h.handleSocialLogin(w, linkingFormPost(state))
	return w
}

// linkingRecognised is true when the callback led straight on to
// /oauth/authorize instead of stopping at the account-choice page.
func linkingRecognised(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusFound && strings.HasPrefix(w.Header().Get("Location"), "/oauth/authorize?")
}

// A bind saves the link, and the next sign-in is recognised by it.
func TestSocialLinking_BindIsStoredUnderRowLevelSecurity(t *testing.T) {
	pool, tenantID, existing := linkingDB(t)

	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.h.pool = pool
	f.tenantID = tenantID
	f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return existing, http.StatusOK, "" }

	state := f.choicePage(t, true)
	if n := linkingLinks(t, pool, tenantID, existing); n != 0 {
		t.Fatalf("%d link(s) exist before the choice", n)
	}
	linkingRedirect(t, linkingProvision(f.h, map[string]string{
		"state": state, "action": "bind", "username": "ada", "password": "horse battery staple",
	}))
	if n := linkingLinks(t, pool, tenantID, existing); n != 1 {
		t.Fatalf("links stored for the account: %d, want 1", n)
	}

	// The link is what the next sign-in goes by: no second choice page.
	if w := linkingCallback(f, f.start(t, true)); !linkingRecognised(w) {
		t.Fatalf("second sign-in: got %d, want a redirect to /oauth/authorize (%.200s)", w.Code, w.Body.String())
	}
	if len(f.bindCalls) != 1 || len(f.created) != 0 {
		t.Fatalf("a recognised sign-in asks for nothing: binds %d, accounts %d", len(f.bindCalls), len(f.created))
	}
	if n := linkingLinks(t, pool, tenantID, existing); n != 1 {
		t.Fatalf("links after the second sign-in: %d, want still 1", n)
	}

	// Another tenant does not see the link.
	g := newLinkingFormHarness(true, linkingAppleInfo())
	g.h.pool = pool
	g.tenantID = uuid.New()
	g.choicePage(t, true)
}

// A created account is tied to its identity, so the next sign-in is recognised.
func TestSocialLinking_CreatedAccountIsLinked(t *testing.T) {
	pool, tenantID, _ := linkingDB(t)
	created := uuid.New()

	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.h.pool = pool
	f.tenantID = tenantID
	f.h.socialUserCreator = func(_ context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
		linkingAsTenant(t, pool, tenantID,
			`INSERT INTO users (id, tenant_id, username, email) VALUES ($1, $2, $3, $4)`,
			created, tenantID, "ada-new-"+created.String()[:8], info.Email)
		return created, nil
	}

	state := f.choicePage(t, true)
	linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "create"}))
	if n := linkingLinks(t, pool, tenantID, created); n != 1 {
		t.Fatalf("links stored for the new account: %d, want 1", n)
	}
	if w := linkingCallback(f, f.start(t, true)); !linkingRecognised(w) {
		t.Fatalf("second sign-in: got %d, want a redirect to /oauth/authorize", w.Code)
	}
}

// A first sign-in whose verified email is the verified address of an existing
// user signs that user in and stores the link, whether or not the
// account-choice prompt is on: both sides have proven the address, so there
// is nothing to ask. The next sign-in is then found by the link.
func TestSocialLinking_EmailMatchIsStoredUnderRowLevelSecurity(t *testing.T) {
	pool, tenantID, existing := linkingDB(t)
	// This account's verified address is the one the provider answers with.
	linkingAsTenant(t, pool, tenantID, `UPDATE users SET email = $1, email_verified = true WHERE id = $2`, linkingAppleEmail, existing)

	for i, prompt := range []bool{false, true} {
		f := newLinkingFormHarness(prompt, linkingAppleInfo())
		f.h.pool = pool
		f.tenantID = tenantID

		if w := linkingCallback(f, f.start(t, true)); !linkingRecognised(w) {
			t.Fatalf("sign-in %d (prompt %v): got %d, want a redirect to /oauth/authorize (%.200s)", i+1, prompt, w.Code, w.Body.String())
		}
		if len(f.created) != 0 {
			t.Fatalf("sign-in %d (prompt %v): an existing user must not get a second account", i+1, prompt)
		}
		if n := linkingLinks(t, pool, tenantID, existing); n != 1 {
			t.Fatalf("links after sign-in %d (prompt %v): %d, want 1", i+1, prompt, n)
		}
	}

	// On a bare pooled connection - what the lookups ran on before - the
	// same link is invisible. That is the failure these tests guard.
	var visible int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_external_identities WHERE provider = $1 AND external_id = $2`,
		dbAppleProvider, dbAppleExternalID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("a bare connection sees %d link(s) (err %v); row-level security is not in force", visible, err)
	}
}

// An address that an account never verified is not matched, although the
// provider has proven it for the one signing in. Anybody can register with
// somebody else's address; matching on it would sign the real owner into
// that account, and everything they store from then on belongs to whoever
// knows its password. The sign-in gets the account-choice page instead -
// with or without the prompt - and "create" is refused and said so, since
// no second account can hold the address either.
func TestSocialLinking_AnAddressNobodyVerifiedIsNotMerged(t *testing.T) {
	pool, tenantID, existing := linkingDB(t)
	linkingAsTenant(t, pool, tenantID, `UPDATE users SET email = $1 WHERE id = $2`, linkingAppleEmail, existing)

	for i, prompt := range []bool{false, true} {
		f := newLinkingFormHarness(prompt, linkingAppleInfo())
		f.h.pool = pool
		f.tenantID = tenantID
		f.createErr = errors.Join(service.ErrIdentityConflict)

		w := linkingCallback(f, f.start(t, true))
		if w.Code != http.StatusOK || !linkingStateRe.MatchString(w.Body.String()) {
			t.Fatalf("sign-in %d (prompt %v): got %d, want 200 with the account-choice page (%.200s)", i+1, prompt, w.Code, w.Body.String())
		}
		if n := linkingLinks(t, pool, tenantID, existing); n != 0 {
			t.Fatalf("sign-in %d (prompt %v): links stored for the account: %d, want 0", i+1, prompt, n)
		}
		if f.ticketCalls != 0 {
			t.Fatalf("sign-in %d (prompt %v): nobody was signed in; got %d tickets", i+1, prompt, f.ticketCalls)
		}

		state := linkingStateRe.FindStringSubmatch(w.Body.String())[1]
		p := linkingProvision(f.h, map[string]string{"state": state, "action": "create"})
		if p.Code != http.StatusConflict || !strings.Contains(p.Body.String(), `"error_code":"email_taken"`) {
			t.Fatalf("sign-in %d (prompt %v): create for the taken address: got %d %s, want 409 email_taken", i+1, prompt, p.Code, p.Body.String())
		}
		if n := linkingLinks(t, pool, tenantID, existing); n != 0 {
			t.Fatalf("sign-in %d (prompt %v): links after the refused create: %d, want 0", i+1, prompt, n)
		}
	}
}

// An account that was deleted is nobody's. Its link may still exist (accounts
// deleted before the link was purged with them), and neither the link nor its
// verified address may sign anybody in: the sign-in stops at the account
// choice, as the first one did. "create" then moves the identity to the new
// account instead of being refused as linked elsewhere, so the next sign-in
// is recognised.
func TestSocialLinking_ADeletedAccountsIdentitySignsNobodyIn(t *testing.T) {
	pool, tenantID, deleted := linkingDB(t)
	// Everything a sign-in would have matched: the identity's link, and the
	// provider's address recorded as verified.
	linkingAsTenant(t, pool, tenantID, `UPDATE users SET email = $1, email_verified = true WHERE id = $2`, linkingAppleEmail, deleted)
	linkingAsTenant(t, pool, tenantID,
		`INSERT INTO user_external_identities (user_id, provider, external_id) VALUES ($1, $2, $3)`, deleted, dbAppleProvider, dbAppleExternalID)
	linkingAsTenant(t, pool, tenantID, `UPDATE users SET deleted_at = now(), status = 'deleted' WHERE id = $1`, deleted)

	if owner, linked := (&Handler{pool: pool}).externalIdentityOwner(context.Background(), tenantID, linkingAppleInfo()); linked {
		t.Fatalf("a deleted account is reported as the identity's owner: %s", owner)
	}

	f := newLinkingFormHarness(true, linkingAppleInfo())
	f.h.pool = pool
	f.tenantID = tenantID
	created := uuid.New()
	f.h.socialUserCreator = func(_ context.Context, tenantID uuid.UUID, _ *social.UserInfo) (uuid.UUID, error) {
		linkingAsTenant(t, pool, tenantID,
			`INSERT INTO users (id, tenant_id, username, email) VALUES ($1, $2, $3, $4)`,
			created, tenantID, "ada-again-"+created.String()[:8], "ada-again-"+created.String()[:8]+"@example.invalid")
		return created, nil
	}

	state := f.choicePage(t, true)
	if f.ticketCalls != 0 {
		t.Fatalf("the deleted account was signed in: %d ticket(s) issued", f.ticketCalls)
	}
	linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "create"}))
	if n := linkingLinks(t, pool, tenantID, created); n != 1 {
		t.Fatalf("links stored for the new account: %d, want 1: the identity of a deleted account moves to it", n)
	}
	if n := linkingLinks(t, pool, tenantID, deleted); n != 0 {
		t.Fatalf("links left on the deleted account: %d, want 0", n)
	}
	if w := linkingCallback(f, f.start(t, true)); !linkingRecognised(w) {
		t.Fatalf("second sign-in: got %d, want a redirect to /oauth/authorize", w.Code)
	}
}
