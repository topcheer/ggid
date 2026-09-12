package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#520 R302) mirrors the twin policy_set_evaluate_handler (#487 R276):
// count cap, per-element non-empty + <=64, name/version length caps.
func bundleReq302(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/v1/policy-bundles", strings.NewReader(body))
}

func TestBundle_PolicyIDsValidated_R302(t *testing.T) {
	s := &HTTPServer{}

	ids := make([]string, 101)
	for i := range ids {
		ids[i] = "pppppppp"
	}
	many := `["` + strings.Join(ids, `","`) + `]`

	for _, tc := range []struct {
		name string
		body string
		want int
	}{{
		name: "over 100 ids", body: `{"name":"b","policy_ids":` + many + `}`, want: http.StatusBadRequest,
	}, {
		name: "empty id", body: `{"name":"b","policy_ids":[""]}`, want: http.StatusBadRequest,
	}, {
		name: "id too long", body: `{"name":"b","policy_ids":["` + strings.Repeat("x", 65) + `"]}`, want: http.StatusBadRequest,
	}, {
		name: "name too long", body: `{"name":"` + strings.Repeat("n", 257) + `","policy_ids":["p1"]}`, want: http.StatusBadRequest,
	}, {
		name: "valid", body: `{"name":"b","policy_ids":["p1","p2"],"version":"1"}`, want: http.StatusCreated,
	}} {
		rr := httptest.NewRecorder()
		s.handleBundles(rr, bundleReq302(tc.body))
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d body=%s (#520 R302)", tc.name, rr.Code, tc.want, rr.Body.String())
		}
	}
}
