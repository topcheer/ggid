package server

import (
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#395 R203) the CAE trigger PUT must enforce the same required-field
// contract as the create arm: the update used to accept an empty
// event/action and persist dead triggers that never match any event.
func TestCAEUpdateTriggerRequiredFields(t *testing.T) {
	h := &Handler{}
	tc := &tenant.Context{TenantID: uuid.New()}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/cae/triggers?id="+uuid.New().String(),
		strings.NewReader(`{"enabled":false}`))
	req = req.WithContext(tenant.WithContext(req.Context(), tc))
	req.Header.Set("X-Scopes", "tenant:admin") // CAE control surface is admin-only (#309)
	w := httptest.NewRecorder()

	h.handleCAE(w, req) // routed by method+path; PUT /triggers arm
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT trigger without event/action: got %d want 400 (#395)", w.Code)
	}
}

// (#778 R502) out-of-vocabulary event/action values were persisted as
// silently-dead configuration. POST must reject unknown vocab and oversize
// fields the same way.
func TestCAECreateTrigger_VocabularyGate(t *testing.T) {
	h := &Handler{}
	tc := &tenant.Context{TenantID: uuid.New()}

	cases := []struct {
		name string
		body string
	}{
		{"unknown event", `{"event":"not_a_real_event","action":"revoke"}`},
		{"unknown action", `{"event":"ip_change","action":"explode"}`},
		{"oversize condition", `{"event":"ip_change","action":"revoke","condition":"` + strings.Repeat("x", 257) + `"}`},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cae/triggers", strings.NewReader(c.body))
		req = req.WithContext(tenant.WithContext(req.Context(), tc))
		req.Header.Set("X-Scopes", "tenant:admin")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.handleCAE(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400", c.name, w.Code)
		}
	}
	// A valid pair still passes the gate (may 500 later without repo - the
	// gate itself must not over-reject).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cae/triggers",
		strings.NewReader(`{"event":"ip_change","action":"revoke","condition":"risk>0.8"}`))
	req = req.WithContext(tenant.WithContext(req.Context(), tc))
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code == http.StatusBadRequest {
		t.Fatalf("valid trigger rejected by vocabulary gate: %s", w.Body.String())
	}
}

// (#781 R503) the whole file used to hard-code "BAD_REQUEST" while every
// other auth 400 answers errors.ErrInvalidArgument ("invalid_argument") -
// clients branching on the code string split between the two families.
func TestCAETrigger_ErrorCodeContract(t *testing.T) {
	h := &Handler{}
	tc := &tenant.Context{TenantID: uuid.New()}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cae/triggers",
		strings.NewReader(`{"event":"not_a_real_event","action":"revoke"}`))
	req = req.WithContext(tenant.WithContext(req.Context(), tc))
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d want 400", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error.Code != "invalid_argument" {
		t.Fatalf("code drift: got %q want invalid_argument (#781)", body.Error.Code)
	}
}
