package server

// The conversion of an anonymous user against a real database (the
// opt-in tests of social_linking_db_test.go, same gate and same helpers).

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// anonymousRow is what the tests read of a user's row.
type anonymousRow struct {
	anonymous bool
	device    *string
	email     string
	name      string
	verified  bool
	status    string
	deleted   bool
}

func readUserRow(t *testing.T, pool *pgxpool.Pool, tenantID, userID uuid.UUID) anonymousRow {
	t.Helper()
	var r anonymousRow
	if err := linkingInTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(),
			`SELECT is_anonymous, anonymous_device_id, email, COALESCE(display_name, ''), email_verified, status, deleted_at IS NOT NULL
			 FROM users WHERE id = $1 AND tenant_id = $2`, userID, tenantID).
			Scan(&r.anonymous, &r.device, &r.email, &r.name, &r.verified, &r.status, &r.deleted)
	}); err != nil {
		t.Fatalf("read the user: %v", err)
	}
	return r
}

// seedAnonymousUser makes the tenant's anonymous user of a device: the row
// POST /api/v1/auth/anonymous makes.
func seedAnonymousUser(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, device string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	linkingAsTenant(t, pool, tenantID,
		`INSERT INTO users (id, tenant_id, username, email, display_name, is_anonymous, anonymous_device_id)
		 VALUES ($1, $2, $3, '', $4, TRUE, $5)`,
		id, tenantID, "anon-"+id.String()[:8], anonymousDisplayName, device)
	return id
}

func readEmail(t *testing.T, pool *pgxpool.Pool, tenantID, userID uuid.UUID) string {
	t.Helper()
	var email string
	if err := linkingInTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT email FROM users WHERE id = $1`, userID).Scan(&email)
	}); err != nil {
		t.Fatal(err)
	}
	return email
}

// linkingLinksOf counts the stored links of an identity for a user.
func linkingLinksOf(t *testing.T, pool *pgxpool.Pool, tenantID, userID uuid.UUID, info *social.UserInfo) int {
	t.Helper()
	var n int
	if err := linkingInTenant(context.Background(), pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(),
			`SELECT count(*) FROM user_external_identities WHERE provider = $1 AND external_id = $2 AND user_id = $3`,
			info.Provider, info.ExternalID, userID).Scan(&n)
	}); err != nil {
		t.Fatalf("count links: %v", err)
	}
	return n
}

var dbAppleIdentity = &social.UserInfo{Provider: dbAppleProvider, ExternalID: dbAppleExternalID}

// In place: the same id, the device kept, is_anonymous cleared, the address
// and the name from the provider, the address verified where the provider
// vouches for it, and the identity attached.
func TestAdoptAnonymousUser_ConvertsTheRowInPlace(t *testing.T) {
	pool, tenantID, _ := linkingDB(t)
	store := poolAnonymousStore{h: &Handler{pool: pool}}
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")

	info := &social.UserInfo{Provider: dbAppleProvider, ExternalID: dbAppleExternalID,
		Email: linkingAppleEmail, Name: "Ada Lovelace", EmailVerified: true}
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, info); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	r := readUserRow(t, pool, tenantID, user)
	if r.anonymous || r.device == nil || *r.device != "device-of-the-test" || r.status != "active" || r.deleted {
		t.Errorf("the row after the adoption: %+v", r)
	}
	if r.email != linkingAppleEmail || r.name != "Ada Lovelace" || !r.verified {
		t.Errorf("address, name or verification not taken from the provider: %+v", r)
	}
	if n := linkingLinksOf(t, pool, tenantID, user, info); n != 1 {
		t.Errorf("links stored for the account: %d, want 1", n)
	}

	// A second adoption is refused: the account is no longer anonymous.
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, info); !errors.Is(err, ErrAnonymousNotAdoptable) {
		t.Errorf("a second adoption: %v, want ErrAnonymousNotAdoptable", err)
	}
}

// What the provider did not send is kept: an anonymous user without an
// address keeps none, and its name stays.
func TestAdoptAnonymousUser_KeepsWhatTheProviderDidNotSend(t *testing.T) {
	pool, tenantID, _ := linkingDB(t)
	store := poolAnonymousStore{h: &Handler{pool: pool}}
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")

	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, dbAppleIdentity); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	r := readUserRow(t, pool, tenantID, user)
	if r.anonymous || r.email != "" || r.verified || r.name != anonymousDisplayName {
		t.Errorf("the row after the adoption: %+v", r)
	}
}

// The address belongs to another account: refused, and the anonymous user is
// exactly as it was - no identity attached either.
func TestAdoptAnonymousUser_AddressTakenLeavesTheUserAlone(t *testing.T) {
	pool, tenantID, other := linkingDB(t)
	store := poolAnonymousStore{h: &Handler{pool: pool}}
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")

	info := &social.UserInfo{Provider: dbAppleProvider, ExternalID: dbAppleExternalID,
		Email: readEmail(t, pool, tenantID, other), EmailVerified: true}
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, info); !errors.Is(err, service.ErrIdentityConflict) {
		t.Fatalf("adopt a taken address: %v, want ErrIdentityConflict", err)
	}
	r := readUserRow(t, pool, tenantID, user)
	if !r.anonymous || r.email != "" || r.name != anonymousDisplayName {
		t.Errorf("the anonymous user was touched: %+v", r)
	}
	if n := linkingLinksOf(t, pool, tenantID, user, info); n != 0 {
		t.Errorf("links stored for the refused adoption: %d, want 0", n)
	}
}

// The identity belongs to another live account: refused the same way, and
// the link stays with its owner.
func TestAdoptAnonymousUser_IdentityOfAnotherAccountLeavesTheUserAlone(t *testing.T) {
	pool, tenantID, other := linkingDB(t)
	store := poolAnonymousStore{h: &Handler{pool: pool}}
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")
	linkingAsTenant(t, pool, tenantID,
		`INSERT INTO user_external_identities (id, user_id, provider, external_id, metadata) VALUES ($1, $2, $3, $4, '{}'::jsonb)`,
		uuid.New(), other, dbAppleProvider, dbAppleExternalID)

	info := &social.UserInfo{Provider: dbAppleProvider, ExternalID: dbAppleExternalID, Email: linkingAppleEmail, EmailVerified: true}
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, info); !errors.Is(err, ErrIdentityAlreadyLinked) {
		t.Fatalf("adopt a linked identity: %v, want ErrIdentityAlreadyLinked", err)
	}
	r := readUserRow(t, pool, tenantID, user)
	if !r.anonymous || r.email != "" || r.name != anonymousDisplayName {
		t.Errorf("the anonymous user was touched: %+v", r)
	}
	if n := linkingLinksOf(t, pool, tenantID, other, info); n != 1 {
		t.Errorf("links left with the owner: %d, want 1", n)
	}
}

// Only the tenant's live anonymous user is adoptable: an ordinary account,
// another tenant's anonymous user, and a deleted anonymous user are not.
func TestAdoptAnonymousUser_OnlyALiveAnonymousUserOfTheTenant(t *testing.T) {
	pool, tenantID, other := linkingDB(t)
	store := poolAnonymousStore{h: &Handler{pool: pool}}

	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")
	if err := store.AdoptAnonymousUser(context.Background(), uuid.New(), user, dbAppleIdentity); !errors.Is(err, ErrAnonymousNotAdoptable) {
		t.Errorf("another tenant: %v, want ErrAnonymousNotAdoptable", err)
	}
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, other, dbAppleIdentity); !errors.Is(err, ErrAnonymousNotAdoptable) {
		t.Errorf("an ordinary account: %v, want ErrAnonymousNotAdoptable", err)
	}
	linkingAsTenant(t, pool, tenantID, `UPDATE users SET deleted_at = NOW(), status = 'deleted' WHERE id = $1`, user)
	if err := store.AdoptAnonymousUser(context.Background(), tenantID, user, dbAppleIdentity); !errors.Is(err, ErrAnonymousNotAdoptable) {
		t.Errorf("a deleted account: %v, want ErrAnonymousNotAdoptable", err)
	}
	if n := linkingLinksOf(t, pool, tenantID, other, dbAppleIdentity); n != 0 {
		t.Errorf("links stored for an ordinary account: %d, want 0", n)
	}
}

// The whole choice against the database: the row is converted by the
// handler's own store, the identity is attached, and the next sign-in with
// it is recognised - no second choice page.
func TestSocialProvision_AdoptIsStoredUnderRowLevelSecurity(t *testing.T) {
	pool, tenantID, _ := linkingDB(t)
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")

	f := newAdoptHarness(t)
	f.h.pool = pool
	f.h.anonymousAdopter = nil // the pool-backed store, not the fake
	f.tenantID = tenantID
	f.who = bearerIdentity{userID: user, tenantID: tenantID}

	state := f.choicePage(t, true)
	linkingRedirect(t, linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token"))

	// The fake records nothing: the conversion went through the database.
	if f.adopter.calls != 0 {
		t.Fatalf("the fake adopter was called %d times with a database present", f.adopter.calls)
	}
	r := readUserRow(t, pool, tenantID, user)
	if r.anonymous || r.email != linkingAppleEmail || r.name != "Ada Lovelace" || !r.verified {
		t.Errorf("the row after the adoption: %+v", r)
	}
	if n := linkingLinksOf(t, pool, tenantID, user, dbAppleIdentity); n != 1 {
		t.Errorf("links stored for the account: %d, want 1", n)
	}
	if w := linkingCallback(f.linkingHarness, f.start(t, true)); !linkingRecognised(w) {
		t.Fatalf("second sign-in: got %d, want a redirect to /oauth/authorize (%.200s)", w.Code, w.Body.String())
	}
}
