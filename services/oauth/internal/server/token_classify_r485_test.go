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
	"github.com/ggid/ggid/services/oauth/internal/service"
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
		// a right password for an unverified email names the next step
		{"email verification required", service.ErrEmailVerificationRequired,
			tokenErrBusiness, http.StatusBadRequest, "invalid_grant"},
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
		// (R485 sa-61 follow-up) typed non-Internal codes are client-shaped
		// 4xx (old behavior) - the first cut flipped ~30 such sites to 500.
		{"typed invalid argument", pkgerros.InvalidArgument("missing assertion"),
			tokenErrBusiness, http.StatusBadRequest, "invalid_grant"},
		// "client not found" wording hits the legacy client-auth branch
		// first (401) - faithful old behavior.
		{"typed not found", pkgerros.New(pkgerros.ErrNotFound, "client not found"),
			tokenErrClient, http.StatusUnauthorized, "invalid_client"},
		{"typed not found other", pkgerros.New(pkgerros.ErrNotFound, "refresh token unknown"),
			tokenErrBusiness, http.StatusBadRequest, "invalid_grant"},
		// CIBA polling: RFC 9126 codes must surface verbatim (400), else
		// polling clients abort on 500.
		{"ciba pending", &service.CIBAError{Err: "authorization_pending", Desc: "not yet"},
			tokenErrBusiness, http.StatusBadRequest, "authorization_pending"},
		{"ciba slow down", &service.CIBAError{Err: "slow_down", Desc: "back off"},
			tokenErrBusiness, http.StatusBadRequest, "slow_down"},
	}
	for _, tc := range cases {
		kind, status, body := classifyTokenError(tc.err)
		if kind != tc.wantKind || status != tc.wantStatus || body["error"] != tc.wantCode {
			t.Errorf("%s: got kind=%d status=%d code=%q, want kind=%d status=%d code=%q",
				tc.name, kind, status, body["error"], tc.wantKind, tc.wantStatus, tc.wantCode)
		}
	}
}

// The verification answer carries the field a client can act on, under the
// name the registration response already uses.
func TestClassifyTokenError_EmailVerificationRequired(t *testing.T) {
	_, status, body := classifyTokenError(service.ErrEmailVerificationRequired)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" ||
		body["error_description"] != "email verification required" ||
		body["email_verification_required"] != "true" {
		t.Fatalf("got status=%d body=%v", status, body)
	}
}
