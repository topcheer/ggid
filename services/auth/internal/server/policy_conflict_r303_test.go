package server

import (
	"fmt"
	"testing"

	"github.com/ggid/ggid/pkg/errors"
)

// (#522 R303) typed classification replaces substring matching: the repo
// translates PG 23505 to a typed already_exists error; AsGGIDError must
// see through wrap chains; foreign errors must not match.
func TestPolicyConflict_R303(t *testing.T) {
	typed := errors.AlreadyExists("auth method policy", "g1")
	wrapped := fmt.Errorf("create: %w", typed)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{{
		name: "typed already_exists", err: typed, want: true,
	}, {
		name: "wrapped already_exists (errors.As unwraps)", err: wrapped, want: true,
	}, {
		name: "different code (not_found)", err: errors.NotFound("auth method policy", "g1"), want: false,
	}, {
		name: "plain error mentioning duplicate (old substring bait)", err: fmt.Errorf("duplicate key value violates unique constraint"), want: false,
	}, {
		name: "nil-safe foreign error", err: fmt.Errorf("connection refused"), want: false,
	}} {
		if got := policyConflict(tc.err); got != tc.want {
			t.Fatalf("%s: policyConflict=%v want %v (#522 R303)", tc.name, got, tc.want)
		}
	}
}
