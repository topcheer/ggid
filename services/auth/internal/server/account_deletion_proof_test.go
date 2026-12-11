package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
)

// deletionProofHarness is a Handler with the provider seams of the native
// sign-in and the identity-ownership seam replaced. Without a pool the
// deletion statements are skipped and the revocation manager is absent, so
// a request that gets past the proof answers 200.
type deletionProofHarness struct {
	h        *Handler
	conn     *nativeConnector
	userID   uuid.UUID
	tenantID uuid.UUID

	ownerCalls int
	ownerUser  uuid.UUID
	ownerInfo  *social.UserInfo
}

func newDeletionProofHarness(t *testing.T, identityBelongs bool) *deletionProofHarness {
	t.Helper()
	f := &deletionProofHarness{
		conn:     &nativeConnector{info: nativeAppleInfo()},
		userID:   uuid.New(),
		tenantID: uuid.New(),
	}
	cfg := &socialLoginConfig{
		ClientID:   "dev.ggid.auth.apple",
		NativeApps: map[string]string{testClientID: nativeAppID},
	}
	f.h = &Handler{
		socialConfigLoader: func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) { return cfg, nil },
		socialConnectorFactory: func(string, *socialLoginConfig) (social.Connector, error) {
			return f.conn, nil
		},
		socialIdentityOwner: func(_ context.Context, _, userID uuid.UUID, info *social.UserInfo) (bool, error) {
			f.ownerCalls++
			f.ownerUser, f.ownerInfo = userID, info
			return identityBelongs, nil
		},
	}
	return f
}

func (f *deletionProofHarness) delete(t *testing.T, body map[string]any, withTenant bool) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/account/delete", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", f.userID.String())
	if withTenant {
		req.Header.Set("X-Tenant-ID", f.tenantID.String())
	}
	w := httptest.NewRecorder()
	f.h.handleAccountDeletion(w, req)
	return w
}

type deletionAnswer struct {
	Deleted bool `json:"deleted"`
	Error   struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	ErrorCode string `json:"error_code"`
}

func decodeDeletion(t *testing.T, w *httptest.ResponseRecorder) deletionAnswer {
	t.Helper()
	var a deletionAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatalf("answer is not JSON: %v (%s)", err, w.Body.String())
	}
	return a
}

func appleProofBody() map[string]any {
	return map[string]any{"confirm": "DELETE", "apple_code": "fresh-code", "client_id": testClientID}
}

// An account that a social sign-in made has no password. The person proves
// who they are the way they signed in: a fresh authorization code, exchanged
// for the app's Apple client, whose identity has to be the account's own.
func TestAccountDeletion_AppleProofReplacesThePassword(t *testing.T) {
	f := newDeletionProofHarness(t, true)

	w := f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("status %d answer %s, want 200 deleted", w.Code, w.Body.String())
	}
	if f.conn.calls != 1 || f.conn.code != "fresh-code" || f.conn.appID != nativeAppID {
		t.Errorf("the code was exchanged %d times as %q for %q", f.conn.calls, f.conn.code, f.conn.appID)
	}
	if f.ownerCalls != 1 || f.ownerUser != f.userID || f.ownerInfo != f.conn.info {
		t.Errorf("ownership was checked %d times for %s with %+v", f.ownerCalls, f.ownerUser, f.ownerInfo)
	}
}

// The proof is worth what the identity is: another person's Apple Account,
// freshly unlocked, must not delete this account.
func TestAccountDeletion_AppleProofMustBeTheAccountsOwn(t *testing.T) {
	f := newDeletionProofHarness(t, false)

	w := f.delete(t, appleProofBody(), true)
	a := decodeDeletion(t, w)
	if w.Code != http.StatusUnauthorized || a.ErrorCode != "apple_verification_failed" {
		t.Fatalf("status %d code %q, want 401 apple_verification_failed (%s)", w.Code, a.ErrorCode, w.Body.String())
	}
	// The usual envelope stays where clients already read it.
	if a.Error.Code == "" || a.Error.Message == "" {
		t.Errorf("the envelope an existing client reads is gone: %s", w.Body.String())
	}
}

func TestAccountDeletion_ProofFailures(t *testing.T) {
	cases := map[string]struct {
		prepare func(t *testing.T, f *deletionProofHarness)
		mutate  func(map[string]any)
		status  int
		code    string
		// exchanges is how many times the failure may have cost a call to
		// the provider.
		exchanges int
	}{
		"client not registered for native sign-in": {
			mutate: func(b map[string]any) { b["client_id"] = "gcid_other_app" },
			status: http.StatusForbidden, code: "native_not_enabled",
		},
		"no client id": {
			mutate: func(b map[string]any) { delete(b, "client_id") },
			status: http.StatusBadRequest, code: "invalid_request",
		},
		"code rejected by Apple": {
			prepare: func(t *testing.T, f *deletionProofHarness) {
				f.conn.err = fmt.Errorf("apple token exchange: %w (invalid_grant)", social.ErrCodeRejected)
			},
			status: http.StatusBadRequest, code: "invalid_code", exchanges: 1,
		},
		"provider unreachable": {
			prepare: func(t *testing.T, f *deletionProofHarness) {
				f.conn.err = errors.New(`apple token exchange: Post "https://appleid.apple.com/auth/token": dial tcp: i/o timeout`)
			},
			status: http.StatusInternalServerError, code: "", exchanges: 1,
		},
		"provider not configured for the tenant": {
			prepare: func(t *testing.T, f *deletionProofHarness) {
				f.h.socialConfigLoader = func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) {
					return nil, errSocialProviderNotConfigured
				}
			},
			status: http.StatusForbidden, code: "native_not_enabled",
		},
		"configuration unavailable": {
			prepare: func(t *testing.T, f *deletionProofHarness) {
				f.h.socialConfigLoader = func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) {
					return nil, errors.New("database is down")
				}
			},
			status: http.StatusServiceUnavailable, code: "server_error",
		},
		"provider without native sign-in": {
			prepare: func(t *testing.T, f *deletionProofHarness) {
				f.h.socialConnectorFactory = func(string, *socialLoginConfig) (social.Connector, error) {
					return &fakeSocialConnector{}, nil
				}
			},
			status: http.StatusBadRequest, code: "invalid_request",
		},
	}
	for name, c := range cases {
		f := newDeletionProofHarness(t, true)
		if c.prepare != nil {
			c.prepare(t, f)
		}
		body := appleProofBody()
		if c.mutate != nil {
			c.mutate(body)
		}
		w := f.delete(t, body, true)
		a := decodeDeletion(t, w)
		if w.Code != c.status || a.ErrorCode != c.code {
			t.Errorf("%s: status %d code %q, want %d %q (%s)", name, w.Code, a.ErrorCode, c.status, c.code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "dial tcp") || strings.Contains(w.Body.String(), "database is down") {
			t.Errorf("%s: the answer carries the internal error: %s", name, w.Body.String())
		}
		if f.conn.calls != c.exchanges {
			t.Errorf("%s: connector calls = %d, want %d", name, f.conn.calls, c.exchanges)
		}
		if f.ownerCalls != 0 {
			t.Errorf("%s: ownership was checked for a proof that was never established", name)
		}
	}
}

// Nothing is deleted on a bare request: the password is still asked for
// where it exists, and the new proof is asked for by name where it does not.
func TestAccountDeletion_StillNeedsAProof(t *testing.T) {
	f := newDeletionProofHarness(t, true)

	w := f.delete(t, map[string]any{"confirm": "DELETE"}, true)
	if a := decodeDeletion(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "reauth_required" {
		t.Fatalf("a request without a proof answered %d %s, want 400 reauth_required", w.Code, w.Body.String())
	}

	w = f.delete(t, map[string]any{"confirm": "delete please"}, true)
	a := decodeDeletion(t, w)
	if w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_request" || a.Error.Message != "confirmation text must be 'DELETE'" {
		t.Fatalf("a wrong confirmation answered %d %s, want 400 invalid_request with the usual message", w.Code, w.Body.String())
	}

	// No pool, so no stored hash: a password cannot verify, exactly as before.
	w = f.delete(t, map[string]any{"confirm": "DELETE", "password": "hunter2"}, true)
	if a := decodeDeletion(t, w); w.Code != http.StatusUnauthorized || a.ErrorCode != "password_verification_failed" {
		t.Fatalf("a wrong password answered %d %s, want 401 password_verification_failed", w.Code, w.Body.String())
	}
	if f.conn.calls != 0 {
		t.Errorf("a password proof must not call the provider, got %d calls", f.conn.calls)
	}
}

// A password proof that cannot read the stored hash verifies nothing, and is
// not mistaken for an account without a password: password_not_set is said only
// by a lookup that finds no enabled password credential.
func TestAccountDeletion_PasswordProofFailsClosed(t *testing.T) {
	f := newDeletionProofHarness(t, true)

	if verified, notSet := f.h.proveAccountDeletionWithPassword(context.Background(), f.userID.String(), "hunter2"); verified || notSet {
		t.Fatalf("with no database to read the hash from, the proof answered verified=%t notSet=%t, want both false", verified, notSet)
	}
	if verified, notSet := (&Handler{}).proveAccountDeletionWithPassword(context.Background(), "not-a-uuid", "hunter2"); verified || notSet {
		t.Fatalf("for an id that is not a UUID the proof answered verified=%t notSet=%t, want both false", verified, notSet)
	}
}

func TestAccountDeletion_ProofNeedsTheAccountContext(t *testing.T) {
	f := newDeletionProofHarness(t, true)

	w := f.delete(t, appleProofBody(), false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("a request without a tenant answered %d %s, want 403", w.Code, w.Body.String())
	}
	if f.conn.calls != 0 {
		t.Errorf("the code was exchanged without knowing the account's tenant")
	}
}
