package scim

import (
	"testing"
	"time"

	"github.com/ggid/ggid/services/identity/internal/domain"
)

// (#797 R37) op.Version must gate bulk PATCH/PUT exactly like If-Match gates
// the single-op path (etag.go): absent -> allowed, matching -> allowed,
// stale -> 412, with W/"n" / "n" / * forms all accepted.
func TestCheckBulkVersion_R797(t *testing.T) {
	updated := time.Now()
	existing := &domain.User{UpdatedAt: updated}
	current := ComputeETag(existing)
	opBase := BulkOperationRequest{Method: "PATCH", BulkID: "b1"}

	cases := []struct {
		name    string
		version string
		ok      bool
		status  string
	}{
		{"absent allows", "", true, ""},
		{"current W-form allows", current, true, ""},
		{"bare form allows", current[2:], true, ""}, // strip W/
		{"star allows", "*", true, ""},
		{"stale rejects 412", "W/\"1\"", false, "412"},
		{"garbage rejects 412", "W/\"not-a-number\"", false, "412"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := opBase
			op.Version = tc.version
			ok, resp := checkBulkVersion(existing, op)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v", ok, tc.ok)
			}
			if !tc.ok {
				if resp.Status != tc.status {
					t.Fatalf("status=%q want %q", resp.Status, tc.status)
				}
				if resp.BulkID != "b1" {
					t.Fatalf("BulkID must echo for correlation: %q", resp.BulkID)
				}
			}
		})
	}
}
