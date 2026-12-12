package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/ggid/ggid/services/auth/internal/webauthn/webauthntest"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A passkey lives in its own table and outlives the account it was made for,
// so a deleted account that still had one signed in again. Two things close
// that: the deletion removes the account's passkeys, and the passkey sign-in
// asks whether the account may sign in at all. This test runs the real path
// against a real database - a passkey is registered with a real attestation,
// signs in, the account deletes itself through the handler, and the same
// passkey must not sign in again, neither with its row gone (the removal) nor
// with a row put back, as accounts deleted before the removal existed have it
// (the account rule). It is opt-in: GGID_TEST_DATABASE_URL must name a
// throwaway PostgreSQL built from deploy/migrations, reached with a role that
// may write users (the auth service's own role, which is not under RLS).
func TestADeletedAccountsPasskeyDoesNotSignInAgain(t *testing.T) {
	url := os.Getenv("GGID_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	tenant := uuid.New()
	deleted, control := uuid.New(), uuid.New()
	deletedName, controlName := "passkey-del-"+deleted.String()[:8], "passkey-ctl-"+control.String()[:8]
	password := "passkey-deletion-" + uuid.NewString()
	hash, err := crypto.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seeding: %v", err)
		}
	}
	for _, acc := range []struct {
		id   uuid.UUID
		name string
	}{{deleted, deletedName}, {control, controlName}} {
		exec(`insert into users (id, tenant_id, username, email) values ($1, $2, $3, $4)`, acc.id, tenant, acc.name, acc.name+"@example.invalid")
		exec(`insert into credentials (tenant_id, user_id, identifier, secret, type, enabled) values ($1, $2, $3, $4, 'password', true)`, tenant, acc.id, acc.name, hash)
	}
	t.Cleanup(func() {
		for _, id := range []uuid.UUID{deleted, control} {
			for _, table := range []string{"webauthn_credentials", "credentials", "sessions", "refresh_tokens", "oidc_refresh_tokens",
				"password_history", "user_external_identities", "backup_codes", "mfa_devices", "user_emails"} {
				_, _ = pool.Exec(ctx, "delete from "+table+" where user_id::text = $1", id.String())
			}
			_, _ = pool.Exec(ctx, `delete from users where id::text = $1`, id.String())
		}
	})

	// The account rule reads the account's status from the same rows the
	// deletion changes; only the call to the identity service is stood in for.
	accounts := &databaseAccountClient{pool: pool}
	svc := service.NewAuthService(conf.Default(), nil, nil, nil, nil, nil, service.NewRateLimiter(nil), accounts, nil)

	h := New(svc)
	h.SetPool(pool)
	h.SetWebAuthnCredentialStore(repository.NewWebAuthnCredentialStore(pool))
	var tickets atomic.Int64
	h.waHandler.SetTicketIssuer(func(context.Context, uuid.UUID, uuid.UUID, []string) (string, error) {
		tickets.Add(1)
		return "auth-ticket", nil
	})
	srv := httptest.NewServer(h.mux)
	defer srv.Close()

	post := func(path string, headers map[string]string, body string) (int, string) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	type options struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			RPID      string `json:"rpId"`
			RP        struct {
				ID string `json:"id"`
			} `json:"rp"`
		} `json:"publicKey"`
	}
	// rp returns the relying party id, which the creation options nest and the
	// request options keep flat.
	rp := func(o options) string {
		if o.PublicKey.RPID != "" {
			return o.PublicKey.RPID
		}
		return o.PublicKey.RP.ID
	}
	ceremony := func(path string, headers map[string]string) options {
		t.Helper()
		status, body := post(path, headers, "")
		if status != http.StatusOK {
			t.Fatalf("%s answered %d; body=%s", path, status, body)
		}
		var o options
		if err := json.Unmarshal([]byte(body), &o); err != nil || o.PublicKey.Challenge == "" || rp(o) == "" {
			t.Fatalf("%s has no challenge or relying party id; body=%s (%v)", path, body, err)
		}
		return o
	}
	headers := func(extra map[string]string) map[string]string {
		h := map[string]string{"X-Tenant-ID": tenant.String()}
		for k, v := range extra {
			h[k] = v
		}
		return h
	}
	register := func(a *webauthntest.Authenticator, user uuid.UUID) {
		t.Helper()
		o := ceremony("/api/v1/webauthn/register/begin", headers(map[string]string{"X-User-ID": user.String()}))
		body, err := a.Registration(rp(o), o.PublicKey.Challenge)
		if err != nil {
			t.Fatal(err)
		}
		status, answer := post("/api/v1/webauthn/register/finish", headers(map[string]string{"X-User-ID": user.String()}), body)
		if status != http.StatusCreated || !strings.Contains(answer, `"registered"`) {
			t.Fatalf("registering a passkey answered %d; body=%s", status, answer)
		}
	}
	signIn := func(a *webauthntest.Authenticator, user uuid.UUID) int {
		t.Helper()
		o := ceremony("/api/v1/webauthn/auth/begin", headers(nil))
		body, err := a.Assertion(rp(o), o.PublicKey.Challenge, user[:])
		if err != nil {
			t.Fatal(err)
		}
		status, _ := post("/api/v1/webauthn/auth/finish", headers(nil), body)
		return status
	}

	deletedKey, err := webauthntest.New()
	if err != nil {
		t.Fatal(err)
	}
	controlKey, err := webauthntest.New()
	if err != nil {
		t.Fatal(err)
	}
	register(deletedKey, deleted)
	register(controlKey, control)

	// Both passkeys sign their accounts in before the deletion.
	for i, c := range []struct {
		key  *webauthntest.Authenticator
		user uuid.UUID
	}{{deletedKey, deleted}, {controlKey, control}} {
		if status := signIn(c.key, c.user); status != http.StatusOK {
			t.Fatalf("passkey %d did not sign its active account in: %d", i, status)
		}
	}
	if got := tickets.Load(); got != 2 {
		t.Fatalf("%d ticket(s) issued for two sign-ins, want 2", got)
	}

	// The passkey row of the account about to be deleted, to put it back later.
	var credID, publicKey []byte
	var counter uint32
	if err := pool.QueryRow(ctx, `select credential_id, public_key, counter from webauthn_credentials where user_id = $1`, deleted).
		Scan(&credID, &publicKey, &counter); err != nil {
		t.Fatalf("the registered passkey is not in the database: %v", err)
	}

	// The account deletes itself, through the handler, with its password.
	status, answer := post("/api/v1/auth/account/delete",
		headers(map[string]string{"X-User-ID": deleted.String()}),
		`{"password": `+jsonString(password)+`, "confirm": "DELETE"}`)
	if status != http.StatusOK {
		t.Fatalf("the account could not delete itself: %d; body=%s", status, answer)
	}

	// Its passkeys are gone with it; the other account keeps its own.
	var gone, kept int
	if err := pool.QueryRow(ctx, `select
		(select count(*) from webauthn_credentials where user_id = $1),
		(select count(*) from webauthn_credentials where user_id = $2)`, deleted, control).Scan(&gone, &kept); err != nil {
		t.Fatal(err)
	}
	if gone != 0 || kept != 1 {
		t.Fatalf("after the deletion the deleted account keeps %d passkey(s) and the other account %d, want 0 and 1", gone, kept)
	}

	// The same passkey does not sign the deleted account in again.
	if status := signIn(deletedKey, deleted); status != http.StatusUnauthorized {
		t.Errorf("the passkey of the deleted account signed in again with its row gone: %d", status)
	}
	if got := tickets.Load(); got != 2 {
		t.Errorf("%d ticket(s) issued after the deletion, want the same 2", got)
	}

	// An account deleted before the removal existed keeps its passkey row. With
	// the row back, the assertion itself is valid - only the account rule
	// stands between it and a ticket.
	exec(`insert into webauthn_credentials (id, tenant_id, user_id, name, credential_id, public_key, transports, counter)
		values ($1, $2, $3, 'left behind', $4, $5, '{internal}', $6)`, uuid.New(), tenant, deleted, credID, publicKey, counter)
	askedBefore := accounts.asked.Load()
	if status := signIn(deletedKey, deleted); status != http.StatusUnauthorized {
		t.Errorf("the passkey of the deleted account signed in again with its row put back: %d", status)
	}
	if got := tickets.Load(); got != 2 {
		t.Errorf("%d ticket(s) issued for the deleted account, want the same 2", got)
	}
	if asked := accounts.asked.Load() - askedBefore; asked != 1 {
		t.Errorf("the account rule was asked %d time(s) about the deleted account, want once", asked)
	}

	// The other account is not touched by any of it.
	if status := signIn(controlKey, control); status != http.StatusOK {
		t.Errorf("the other account's passkey no longer signs in: %d", status)
	}
	if got := tickets.Load(); got != 3 {
		t.Errorf("%d ticket(s) issued in all, want 3", got)
	}
}

// databaseAccountClient stands in for the identity service: the account rule
// gets the account's status from the row itself.
type databaseAccountClient struct {
	*service.NoopIdentityClient
	pool  *pgxpool.Pool
	asked atomic.Int64
}

func (c *databaseAccountClient) GetUserByID(_ context.Context, tenantID, userID uuid.UUID) (*service.UserInfo, error) {
	c.asked.Add(1)
	var status string
	if err := c.pool.QueryRow(context.Background(),
		`select status from users where id = $1 and tenant_id = $2`, userID, tenantID).Scan(&status); err != nil {
		return nil, err
	}
	return &service.UserInfo{ID: userID, TenantID: tenantID, Status: status}, nil
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
