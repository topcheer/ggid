package server

import (
	"fmt"
	"testing"

	"github.com/ggid/ggid/pkg/errors"
)

// (#522 R303) typed classification replaces substring matching on the
// DELETE client path: service/repo return typed not_found errors;
// AsGGIDError must see through wrap chains; text mentioning "not found"
// in a foreign error must NOT classify as 404 anymore.
func TestClientNotFound_R303(t *testing.T) {
	typed := errors.New(errors.ErrNotFound, "client not found: gcid_x")
	wrapped := fmt.Errorf("delete: %w", typed)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{{
		name: "typed not_found", err: typed, want: true,
	}, {
		name: "wrapped not_found (errors.As unwraps)", err: wrapped, want: true,
	}, {
		name: "different code (already_exists)", err: errors.New(errors.ErrAlreadyExists, "x"), want: false,
	}, {
		name: "foreign error containing the words (old substring bait)", err: fmt.Errorf("row not found in cache"), want: false,
	}, {
		name: "internal error", err: fmt.Errorf("connection refused"), want: false,
	}} {
		if got := clientNotFound(tc.err); got != tc.want {
			t.Fatalf("%s: clientNotFound=%v want %v (#522 R303)", tc.name, got, tc.want)
		}
	}
}
