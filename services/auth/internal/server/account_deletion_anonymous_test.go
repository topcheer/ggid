package server

// The deletion of an anonymous device user (R279 part B): the bearer alone
// is the request - no password, no provider code.

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// anonymousDeletionHarness is the deletion harness with the account read as
// anonymous (or not), counting the reads.
type anonymousDeletionHarness struct {
	*deletionProofHarness
	lookups    int
	lastUser   uuid.UUID
	lastTenant uuid.UUID
}

func newAnonymousDeletionHarness(t *testing.T, anonymous bool) *anonymousDeletionHarness {
	t.Helper()
	f := &anonymousDeletionHarness{deletionProofHarness: newDeletionProofHarness(t, false)}
	f.h.accountAnonymous = func(_ context.Context, user, tenant uuid.UUID) bool {
		f.lookups++
		f.lastUser, f.lastTenant = user, tenant
		return anonymous
	}
	return f
}

func anonDeleteBody() map[string]any { return map[string]any{"confirm": "DELETE"} }

// An anonymous device user has no password and no provider identity to prove
// with: the session the gateway checked is the proof, and the deletion runs
// as for any self-delete.
func TestAccountDeletion_AnonymousAccountIsDeletedWithTheBearerAlone(t *testing.T) {
	f := newAnonymousDeletionHarness(t, true)

	w := f.delete(t, anonDeleteBody(), true)

	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("status %d answer %s, want 200 deleted", w.Code, w.Body.String())
	}
	if f.lookups != 1 || f.lastUser != f.userID || f.lastTenant != f.tenantID {
		t.Errorf("the account was read %d times for %s in %s, want once for %s in %s",
			f.lookups, f.lastUser, f.lastTenant, f.userID, f.tenantID)
	}
	// Nothing was exchanged with a provider, and no ownership was asked about.
	if f.conn.calls != 0 || f.ownerCalls != 0 {
		t.Errorf("provider calls %d, ownership checks %d, want none", f.conn.calls, f.ownerCalls)
	}
}

// The confirmation text is still the whole point of the body.
func TestAccountDeletion_AnonymousAccountStillNeedsTheConfirmationText(t *testing.T) {
	f := newAnonymousDeletionHarness(t, true)

	for _, body := range []map[string]any{{}, {"confirm": "delete"}, {"confirm": "DELETE ", "password": ""}} {
		w := f.delete(t, body, true)
		if a := decodeDeletion(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_request" || a.Deleted {
			t.Errorf("body %v: got %d %s, want 400 invalid_request", body, w.Code, w.Body.String())
		}
	}
	if f.lookups != 0 {
		t.Errorf("the account was read %d times before the text was checked, want none", f.lookups)
	}
}

// An ordinary account without a proof is refused the way it always was:
// the anonymous read is what tells the two apart, and it says no.
func TestAccountDeletion_AnOrdinaryAccountWithoutProofIsRefusedAsBefore(t *testing.T) {
	for name, f := range map[string]*anonymousDeletionHarness{
		"the account is not anonymous": newAnonymousDeletionHarness(t, false),
		"no database, no answer":       newAnonymousDeletionHarness(t, true),
	} {
		if name == "no database, no answer" {
			f.h.accountAnonymous = nil // the production read, which has no pool here
		}
		w := f.delete(t, anonDeleteBody(), true)
		if a := decodeDeletion(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "reauth_required" || a.Deleted {
			t.Errorf("%s: got %d %s, want 400 reauth_required", name, w.Code, w.Body.String())
		}
		if f.conn.calls != 0 {
			t.Errorf("%s: provider calls %d, want none", name, f.conn.calls)
		}
	}
}

// Without the tenant the account cannot be read as anonymous: refused, and
// nothing is asked.
func TestAccountDeletion_AnonymousAccountWithoutTenantIsRefused(t *testing.T) {
	f := newAnonymousDeletionHarness(t, true)

	w := f.delete(t, anonDeleteBody(), false)

	if a := decodeDeletion(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "reauth_required" || a.Deleted {
		t.Fatalf("got %d %s, want 400 reauth_required", w.Code, w.Body.String())
	}
	if f.lookups != 0 {
		t.Errorf("the account was read %d times without a tenant, want none", f.lookups)
	}
}

// A password sent for an anonymous account goes the way every password goes:
// it is checked, and no password of this account can verify.
func TestAccountDeletion_AnonymousAccountWithAPasswordIsCheckedAsBefore(t *testing.T) {
	f := newAnonymousDeletionHarness(t, true)

	w := f.delete(t, map[string]any{"confirm": "DELETE", "password": "horse battery staple"}, true)

	if a := decodeDeletion(t, w); w.Code != http.StatusUnauthorized || a.ErrorCode != "password_verification_failed" || a.Deleted {
		t.Fatalf("got %d %s, want 401 password_verification_failed", w.Code, w.Body.String())
	}
	if f.lookups != 0 {
		t.Errorf("the account was read %d times beside a password, want none", f.lookups)
	}
}

// A bearer that names nobody the tenant knows is no account at all.
func TestAccountIsAnonymous_NeedsIDsThatParse(t *testing.T) {
	h := &Handler{}
	if h.accountIsAnonymous(context.Background(), "not-a-user", uuid.NewString()) ||
		h.accountIsAnonymous(context.Background(), uuid.NewString(), "not-a-tenant") ||
		h.accountIsAnonymous(context.Background(), uuid.NewString(), uuid.NewString()) {
		t.Error("an unparseable id, or no database, answered anonymous")
	}
}
