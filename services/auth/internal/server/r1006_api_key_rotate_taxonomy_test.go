package server

// (#1006 R80) rotate error-taxonomy pins: the old code mapped EVERY repo
// failure to 404 - including (a) infra failures on a dead store (key
// reported gone while still active) and (b) the post-rotate read-back,
// where the rotation was already committed and audited: the old secret was
// dead, the new plaintext secret was delivered only through the response
// that never arrived, so the key was permanently locked out while the
// audit trail said success.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// rotateFakeStore drives the rotate taxonomy through the #1006 seam.
type rotateFakeStore struct {
	rotateRows   int   // Exec rows-affected shape: 1 = rotated, 0 = not-found
	rotateErr    error // infra failure on Rotate
	getByIDErr   error // post-rotate read-back failure
	getByIDNil   bool  // read-back finds nothing (theoretical)
	rotatedCalls int
}

func (f *rotateFakeStore) CreateWithID(_ context.Context, _, _ uuid.UUID, _, _ string, _ []string, _ *time.Time) (*APIKeyRecord, error) {
	return nil, nil
}
func (f *rotateFakeStore) ListByTenant(_ context.Context, _ uuid.UUID) ([]APIKeyRecord, error) {
	return nil, nil
}
func (f *rotateFakeStore) GetByID(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*APIKeyRecord, error) {
	if f.getByIDErr != nil {
		return nil, f.getByIDErr
	}
	if f.getByIDNil {
		return nil, nil
	}
	return &APIKeyRecord{ID: uuid.New(), TenantID: uuid.New(), Status: "active"}, nil
}
func (f *rotateFakeStore) UpdateStatus(_ context.Context, _, _ uuid.UUID, _ string) error { return nil }
func (f *rotateFakeStore) Rotate(_ context.Context, _, _ uuid.UUID, _ string) (bool, error) {
	f.rotatedCalls++
	if f.rotateErr != nil {
		return false, f.rotateErr
	}
	return f.rotateRows > 0, nil
}

func r1006RotateReq(t *testing.T) (*httptest.ResponseRecorder, *rotateFakeStore) {
	t.Helper()
	store := &rotateFakeStore{}
	h := &Handler{apiKeysStore: store}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+uuid.New().String()+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	return w, store
}

// Zero rows (unknown/tenant-mismatch/revoked key) stays 404 - the #68 R32
// security semantic, now expressed as (false, nil) instead of a shared
// error string.
func TestAPIKeysRotate_ZeroRowsIs404_R1006(t *testing.T) {
	// rotateFakeStore zero-value rotateRows is already the 0-rows shape.
	w, store := r1006RotateReq(t)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for zero-rows rotate, got %d: %s", w.Code, w.Body.String())
	}
	if store.rotatedCalls != 1 {
		t.Fatalf("rotate attempted once, got %d", store.rotatedCalls)
	}
}

// Infra failure on Rotate is 500, not a fake 404 "key gone".
func TestAPIKeysRotate_InfraFailureIs500_R1006(t *testing.T) {
	store := &rotateFakeStore{rotateErr: errors.New("pool exhausted")}
	h := &Handler{apiKeysStore: store}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+uuid.New().String()+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for infra failure, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "not found") {
		t.Fatalf("infra failure must not read as not-found: %s", w.Body.String())
	}
}

// Committed rotation + read-back failure: 500 with an explicit recovery
// path (rotate again), NEVER a 404 that permanently loses the secret.
func TestAPIKeysRotate_CommittedReadbackFailureIs500Not404_R1006(t *testing.T) {
	store := &rotateFakeStore{rotateRows: 1, getByIDErr: errors.New("conn reset")}
	h := &Handler{apiKeysStore: store}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+uuid.New().String()+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for committed-but-undeliverable, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "rotate again") {
		t.Fatalf("500 body must carry the recovery path, got: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "not found") {
		t.Fatalf("committed rotation must not read as 404/not-found: %s", w.Body.String())
	}
}

// Happy path: 200 + the one-time plaintext secret in the body.
func TestAPIKeysRotate_SuccessDeliversSecret_R1006(t *testing.T) {
	store := &rotateFakeStore{rotateRows: 1}
	h := &Handler{apiKeysStore: store}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+uuid.New().String()+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "ggid_sk_") {
		t.Fatalf("one-time plaintext secret must be delivered in the 200 body, got: %s", w.Body.String())
	}
}
