package httpserver

// (#476 R267) regression pins: the retention PUT arm now mirrors the POST
// validation trio (days 30..3650 / action enum / description cap), and the
// journey create arm mirrors the same-file PUT status whitelist (R203).

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRetentionPolicy_UpdateBounds(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"days-negative", `{"id":"x","event_type":"login","retention_days":-30,"action":"delete"}`},
		{"days-too-large", `{"id":"x","event_type":"login","retention_days":9999,"action":"delete"}`},
		{"bad-action", `{"id":"x","event_type":"login","retention_days":90,"action":"shred"}`},
		{"desc-too-long", `{"id":"x","event_type":"login","retention_days":90,"action":"delete","description":"` + strings.Repeat("d", 1025) + `"}`},
	}
	for _, tc := range cases {
		w := retentionReq(t, http.MethodPut, "/api/v1/audit/retention-policies?id="+uuid.New().String(), tc.body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d want 400", tc.name, w.Code)
		}
	}
}
