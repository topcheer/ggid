package server

// (#984 R67) tap.batch_issue used to record "success" unconditionally -
// an all-failed batch still wrote success count=0 into the audit trail.

import "testing"

func TestTapBatchAuditStatus_R984(t *testing.T) {
	cases := []struct {
		requested, issued, failed int
		want                      string
	}{
		{3, 3, 0, "success"},
		{3, 0, 3, "failure"},
		{3, 1, 2, "partial"},
		{3, 2, 1, "partial"},
	}
	for _, c := range cases {
		if got := tapBatchAuditStatus(c.requested, c.issued, c.failed); got != c.want {
			t.Fatalf("tapBatchAuditStatus(%d,%d,%d) = %q, want %q", c.requested, c.issued, c.failed, got, c.want)
		}
	}
}
