package service

import (
	"context"
	"errors"
	"testing"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
)

// failSessionRepo embeds only SessionRepo (single-interface embedding avoids
// ambiguous selectors) and overrides the methods RevokeUser touches.
type failSessionRepo struct {
	SessionRepo
	listErr   error
	revokeErr error
}

func (f *failSessionRepo) ListActiveJTIForUser(ctx context.Context, tenantID, userID uuid.UUID) ([]domain.SessionJTI, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return nil, nil
}

func (f *failSessionRepo) RevokeAllForUser(ctx context.Context, tenantID, userID, exceptSessionID uuid.UUID) error {
	return f.revokeErr
}

type failRefreshRepo struct {
	RefreshTokenRepo
	err error
}

func (f *failRefreshRepo) RevokeAllForUser(ctx context.Context, tenantID, userID uuid.UUID) error {
	return f.err
}

// (#187 R74) RevokeUser used to swallow EVERY internal error and the handler
// answered 200 {status:invalidated} with refresh_revoked hardcoded to 1 while
// sessions+refresh were all still alive.
func TestRevokeUser_TotalFailureSurfacesError(t *testing.T) {
	sess := &failSessionRepo{revokeErr: errors.New("db down")}
	refr := &failRefreshRepo{err: errors.New("db down")}
	mgr := NewSessionRevocationManager(sess, refr, ggidauth.NewJTIBlocklist(nil), nil, nil)

	tenantID, userID := uuid.New(), uuid.New()
	result, err := mgr.RevokeUser(context.Background(), tenantID, userID, "password_change")
	if err == nil {
		t.Fatal("total failure (both DB revocations dead) must return an error")
	}
	if result == nil {
		t.Fatal("result should still be non-nil for observability")
	}
	if result.SessionsRevoked != 0 {
		t.Errorf("SessionsRevoked must be 0 on session revoke failure, got %d", result.SessionsRevoked)
	}
	if result.RefreshRevoked != 0 {
		t.Errorf("RefreshRevoked must be 0 on refresh revoke failure, got %d", result.RefreshRevoked)
	}
}

func TestRevokeUser_PartialFailureHonest(t *testing.T) {
	// Sessions revoked fine, refresh fails: partial success is still OK, but
	// RefreshRevoked must NOT claim 1.
	sess := &failSessionRepo{}
	refr := &failRefreshRepo{err: errors.New("refresh store down")}
	mgr := NewSessionRevocationManager(sess, refr, ggidauth.NewJTIBlocklist(nil), nil, nil)

	result, err := mgr.RevokeUser(context.Background(), uuid.New(), uuid.New(), "admin_action")
	if err != nil {
		t.Fatalf("partial failure should not error: %v", err)
	}
	if result.RefreshRevoked != 0 {
		t.Errorf("RefreshRevoked must be 0 when refresh revoke failed, got %d", result.RefreshRevoked)
	}
}

func TestRevokeUser_SuccessReportsAttempted(t *testing.T) {
	sess := &failSessionRepo{}
	refr := &failRefreshRepo{}
	mgr := NewSessionRevocationManager(sess, refr, ggidauth.NewJTIBlocklist(nil), nil, nil)

	result, err := mgr.RevokeUser(context.Background(), uuid.New(), uuid.New(), "posture_drop")
	if err != nil {
		t.Fatalf("full success must not error: %v", err)
	}
	if result.RefreshRevoked != 1 {
		t.Errorf("RefreshRevoked should be 1 (attempted) on success, got %d", result.RefreshRevoked)
	}
}

// (#522 T1 R306) the total-failure error must keep BOTH store errors
// wrapped (errors.Join) so callers can errors.Is to classify - the old
// %v flattening destroyed the types.
func TestRevokeUser_TotalFailurePreservesWrappedErrors_R306(t *testing.T) {
	sessionErr := errors.New("sessions db down")
	refreshErr := errors.New("refresh db down")
	sess := &failSessionRepo{revokeErr: sessionErr}
	refr := &failRefreshRepo{err: refreshErr}
	mgr := NewSessionRevocationManager(sess, refr, ggidauth.NewJTIBlocklist(nil), nil, nil)

	_, err := mgr.RevokeUser(context.Background(), uuid.New(), uuid.New(), "password_change")
	if err == nil {
		t.Fatal("total failure must return an error")
	}
	if !errors.Is(err, sessionErr) {
		t.Fatalf("sessions store error must stay wrapped for errors.Is (got %v)", err)
	}
	if !errors.Is(err, refreshErr) {
		t.Fatalf("refresh store error must stay wrapped for errors.Is (got %v)", err)
	}
}
