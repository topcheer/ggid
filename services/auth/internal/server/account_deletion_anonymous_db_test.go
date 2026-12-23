package server

// The deletion statements on an anonymous device user, against a real
// database (the opt-in gate of social_linking_db_test.go).

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// A deleted anonymous device user gives up its device: the row keeps
// is_anonymous, and without the release the device's next anonymous session
// would be refused by users_tenant_anonymous_device_uk.
func TestAccountDeletion_ReleasesTheDeviceOfADeletedAnonymousUser(t *testing.T) {
	pool, tenantID, _ := linkingDB(t)
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")
	h := &Handler{pool: pool}

	if !h.accountIsAnonymous(context.Background(), user.String(), tenantID.String()) {
		t.Fatal("the anonymous user is not read as anonymous")
	}
	linkingAsTenant(t, pool, tenantID, accountDeletionSQL.softDeleteUser, user.String(), tenantID.String())
	linkingAsTenant(t, pool, tenantID, accountDeletionSQL.releaseUserHandles, user.String(), tenantID.String())
	linkingAsTenant(t, pool, tenantID, accountDeletionSQL.releaseAnonymousDevice, user.String(), tenantID.String())

	r := readUserRow(t, pool, tenantID, user)
	if !r.deleted || r.status != "deleted" || !r.anonymous || r.device != nil {
		t.Errorf("the deleted anonymous user: %+v", r)
	}
	// A deleted account is nobody's, anonymous or not.
	if h.accountIsAnonymous(context.Background(), user.String(), tenantID.String()) {
		t.Error("the deleted account is still read as anonymous")
	}
	// The device is free: its next anonymous session makes a new user.
	if fresh := seedAnonymousUser(t, pool, tenantID, "device-of-the-test"); fresh == user {
		t.Error("the device's new anonymous user is the deleted one")
	}
}

// The production read of the account: an ordinary account is not anonymous,
// another tenant's anonymous user is not this tenant's, and a nobody is no
// account.
func TestAccountIsAnonymous_ReadsTheRow(t *testing.T) {
	pool, tenantID, other := linkingDB(t)
	h := &Handler{pool: pool}
	user := seedAnonymousUser(t, pool, tenantID, "device-of-the-test")

	if h.accountIsAnonymous(context.Background(), other.String(), tenantID.String()) {
		t.Error("an ordinary account is read as anonymous")
	}
	if h.accountIsAnonymous(context.Background(), user.String(), uuid.New().String()) {
		t.Error("an anonymous user is read in another tenant")
	}
	if h.accountIsAnonymous(context.Background(), uuid.New().String(), tenantID.String()) {
		t.Error("a nobody is read as anonymous")
	}
	if !h.accountIsAnonymous(context.Background(), user.String(), tenantID.String()) {
		t.Error("the anonymous user is not read as anonymous")
	}
}
