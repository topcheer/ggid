package httpserver

// (#R50-backlog, landed R51) Regression: retention_days bounds (a
// retention_days=1 + action=delete policy would purge the tenant's audit
// events older than one day on the next executor run) and the action
// whitelist aligned with what the executor actually implements.

import (
	"testing"
)

func TestRetentionPolicy_CreateBounds(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"days-too-small", `{"event_type":"login","retention_days":1}`},
		{"days-too-large", `{"event_type":"login","retention_days":9999}`},
		{"bad-action", `{"event_type":"login","retention_days":90,"action":"shred"}`},
		{"archive-unimplemented", `{"event_type":"login","retention_days":90,"action":"archive"}`},
	}
	for _, tc := range cases {
		w := retentionReq(t, "POST", "/api/v1/audit/retention-policies", tc.body)
		if w.Code != 400 {
			t.Errorf("%s: got %d want 400", tc.name, w.Code)
		}
	}
}
