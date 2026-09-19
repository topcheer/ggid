package server

import (
	"context"
	"testing"
)

// (#929 R48) verification_tokens MarkUsed: the atomic guard (AND used_at
// IS NULL + RowsAffected==0 -> error) requires a live PG pool; this pins
// the no-pool no-op contract while the SQL guard is documented in #929.
func TestVerificationMarkUsed_NilPool_R929(t *testing.T) {
	r := newVerificationRepo(nil)
	if err := r.MarkUsed(context.Background(), "any"); err != nil {
		t.Fatalf("nil pool must stay a no-op, got %v", err)
	}
}
