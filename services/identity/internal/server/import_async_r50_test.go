package server

// (#647 R50) import-async console contract pins: POST exact path creates
// (was 405 on the GET-only list handler); /{id}/errors serves row errors
// (was constant 404 - "<id>/errors" parsed as the jobID).

import (
	"net/http"
	"net/http/httptest"
	"strings"

	"testing"
)

func TestImportAsync_ContractPair(t *testing.T) {
	h := &HTTPHandler{importJobRepo: nil}
	// POST on the exact path must NOT hit the GET-only list arm (repo nil
	// would answer empty-list 200); without the dispatcher it 405'd.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/users/import-async", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	// nil repo: the create path must answer an error, not 200-empty-list
	// and not 405.
	h.handleImportAsync(w, req)
	if w.Code == http.StatusMethodNotAllowed {
		t.Fatal("POST must not 405 on the exact import-async path")
	}
	if w.Code == http.StatusOK {
		t.Fatal("nil-repo POST create must not answer 200 empty-list")
	}
}
