package server

// (R485 sa-56 F1) pin: token-issuance error classification must use typed
// codes and fail safe on raw errors. The old substring chain returned 400
// invalid_grant for "context deadline exceeded" and pool exhaustion, and
// audited infra storms as user.login failures (feeding brute-force
// detection false positives).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	pkgerros "github.com/ggid/ggid/pkg/errors"
)

func TestClassifyTokenError_R485(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantKind   tokenErrorKind
		wantStatus int
		wantCode   string
	}{
		// console/SDK payload contract (login/page.tsx checks the literal)
		{"mfa_required typed", pkgerros.New(pkgerros.ErrUnauthenticated, "mfa_required"),
			tokenErrBusiness, http.StatusBadRequest, "mfa_required"},
		{"bad credentials typed", pkgerros.Unauthenticated("invalid credentials"),
			tokenErrBusiness, http.StatusBadRequest, "invalid_grant"},
		{"client auth wording", fmt.Errorf("client authentication failed"),
			tokenErrClient, http.StatusUnauthorized, "invalid_client"},
		// the three raw/typed shapes the old substring chain misrouted:
		{"ctx deadline (no timeout substring)", context.DeadlineExceeded,
			tokenErrInfra, http.StatusInternalServerError, "server_error"},
		{"pool exhaustion", errors.New("sorry, too many clients already"),
			tokenErrInfra, http.StatusInternalServerError, "server_error"},
		{"typed internal", pkgerros.Internal("decrypt mfa secret", errors.New("kms down")),
			tokenErrInfra, http.StatusInternalServerError, "server_error"},
	}
	for _, tc := range cases {
		kind, status, body := classifyTokenError(tc.err)
		if kind != tc.wantKind || status != tc.wantStatus || body["error"] != tc.wantCode {
			t.Errorf("%s: got kind=%d status=%d code=%q, want kind=%d status=%d code=%q",
				tc.name, kind, status, body["error"], tc.wantKind, tc.wantStatus, tc.wantCode)
		}
	}
}
