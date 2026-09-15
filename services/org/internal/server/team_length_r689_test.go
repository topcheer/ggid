package httpserver

// (#689 R66) team free-text length caps at the handler boundary: teams.name
// is VARCHAR(100) - over-long names used to reach pgx and surface as 500.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateTeamFields_LengthCaps_R66(t *testing.T) {
	cases := []struct {
		name, desc string
		want       int
	}{
		{"ok", "d", http.StatusOK},
		{"", "d", http.StatusBadRequest},                         // create requires name
		{strings.Repeat("x", 101), "d", http.StatusBadRequest},   // > VARCHAR(100)
		{"ok", strings.Repeat("d", 4097), http.StatusBadRequest}, // > 4096
	}
	for _, c := range cases {
		rr := httptest.NewRecorder()
		if validateTeamFields(rr, c.name, c.desc) != (c.want == http.StatusOK) {
			t.Errorf("%q: helper verdict mismatch, status=%d", c.name[:min(8, len(c.name))], rr.Code)
		}
	}
}
