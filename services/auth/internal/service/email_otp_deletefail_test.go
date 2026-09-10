package service

// (#sa-199 R268) Single-use enforcement fail-closed: when the post-match
// DeleteOTP fails, VerifyOTP must NOT report success - the code would stay
// replayable until TTL behind a green checkmark.

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// deleteFailStore delegates to the in-memory store but fails every delete.
type deleteFailStore struct {
	*memOTPStore
}

func (d *deleteFailStore) DeleteOTP(_ context.Context, _ string) error {
	return context.DeadlineExceeded
}

func TestEmailOTP_VerifyDeleteFailureFailsClosed(t *testing.T) {
	svc := NewEmailOTPService(&deleteFailStore{memOTPStore: newMemOTPStore()})
	ctx := testOTPCtx()
	userID := uuid.New()

	code, err := svc.SendOTP(ctx, userID)
	if err != nil {
		t.Fatalf("SendOTP: %v", err)
	}
	if err := svc.VerifyOTP(ctx, userID, code); err == nil {
		t.Fatal("expected VerifyOTP to fail closed when single-use delete fails, got success")
	}
}
