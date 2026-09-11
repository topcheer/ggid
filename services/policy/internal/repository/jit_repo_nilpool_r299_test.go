package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// (#514 R299) Create with a nil pool must NOT fake success: callers
// believed the JIT request persisted and Approve/Revoke later found
// nothing. Honest error instead of silent skip on a mutating path.
func TestJITRepoCreate_NilPoolErrors_R299(t *testing.T) {
	r := NewJITRequestRepository(nil)
	err := r.Create(context.Background(), &JITRequest{
		ID:       uuid.New(),
		TenantID: uuid.New(),
		UserID:   uuid.New(),
		RoleID:   uuid.New(),
		Status:   "pending",
	})
	if err == nil {
		t.Fatal("Create with nil pool must return an error, got nil (silent fake success) (#514 R299)")
	}
}
