package webauthn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/auth/internal/webauthn/webauthntest"
	"github.com/google/uuid"
)

// A passkey lives in its own table and outlives the account it was made for.
// The sign-in step therefore asks an account rule whether the account may
// sign in, once the passkey has proved itself. These tests register a real
// passkey - a software authenticator's ES256 key, attestation "none" - and
// sign in with a real assertion, so the refusal they check is the rule's doing
// and not a signature that fails.

// registerRealPasskey runs the two registration steps for the account.
func registerRealPasskey(t *testing.T, h *Handler, a *webauthntest.Authenticator, tenantID, userID uuid.UUID) {
	t.Helper()

	rr := httptest.NewRecorder()
	req := newReq(http.MethodPost, "/api/v1/webauthn/register/begin", "")
	req.Header.Set("X-Tenant-ID", tenantID.String())
	req.Header.Set("X-User-ID", userID.String())
	h.beginRegistration(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("begin registration: status %d; body=%s", rr.Code, rr.Body.String())
	}

	body, err := a.Registration("localhost", extractChallenge(t, rr.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	req = newReq(http.MethodPost, "/api/v1/webauthn/register/finish", body)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	req.Header.Set("X-User-ID", userID.String())
	h.finishRegistration(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("finish registration: status %d, want 201; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"registered"`) {
		t.Fatalf("the passkey was not registered; body=%s", rr.Body.String())
	}
}

// signInWithPasskey runs the two sign-in steps with a fresh assertion, and
// returns the answer of the second.
func signInWithPasskey(t *testing.T, h *Handler, a *webauthntest.Authenticator, tenantID, userID uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()

	rr := httptest.NewRecorder()
	req := newReq(http.MethodPost, "/api/v1/webauthn/auth/begin", "")
	req.Header.Set("X-Tenant-ID", tenantID.String())
	h.beginAuthentication(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("begin sign-in: status %d; body=%s", rr.Code, rr.Body.String())
	}

	body, err := a.Assertion("localhost", extractChallenge(t, rr.Body.Bytes()), userID[:])
	if err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	req = newReq(http.MethodPost, "/api/v1/webauthn/auth/finish", body)
	req.Header.Set("X-Tenant-ID", tenantID.String())
	h.finishAuthentication(rr, req)
	return rr
}

func TestPasskeySignInAsksTheAccountRule(t *testing.T) {
	tenantID := uuid.MustParse(testTenantIDStr)
	userID := uuid.MustParse(testUserIDStr)
	refused := errors.New("account is deleted")

	for _, c := range []struct {
		name    string
		rule    error // what the account rule answers; nil admits the account
		status  int
		tickets int
	}{
		{name: "the rule admits the account", rule: nil, status: http.StatusOK, tickets: 1},
		{name: "the rule refuses the account", rule: refused, status: http.StatusUnauthorized},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := testHandler(t, &mockStore{})
			a, err := webauthntest.New()
			if err != nil {
				t.Fatal(err)
			}
			registerRealPasskey(t, h, a, tenantID, userID)

			tickets := 0
			h.SetTicketIssuer(func(context.Context, uuid.UUID, uuid.UUID, []string) (string, error) {
				tickets++
				return "auth-ticket", nil
			})
			asked := 0
			h.SetAccountChecker(func(_ context.Context, askedTenant, askedUser uuid.UUID) error {
				asked++
				if askedTenant != tenantID || askedUser != userID {
					t.Errorf("the rule was asked about tenant %s account %s, want %s %s", askedTenant, askedUser, tenantID, userID)
				}
				return c.rule
			})

			rr := signInWithPasskey(t, h, a, tenantID, userID)
			if rr.Code != c.status {
				t.Fatalf("sign-in answered %d, want %d; body=%s", rr.Code, c.status, rr.Body.String())
			}
			if asked != 1 {
				t.Errorf("the rule was asked %d time(s), want once", asked)
			}
			if tickets != c.tickets {
				t.Errorf("%d ticket(s) issued, want %d", tickets, c.tickets)
			}
			if c.status == http.StatusUnauthorized {
				// The password login's answer to such an account: no reason, no ticket.
				for _, not := range []string{"auth-ticket", "deleted", "account is"} {
					if strings.Contains(rr.Body.String(), not) {
						t.Errorf("the refusal says %q; body=%s", not, rr.Body.String())
					}
				}
			}
		})
	}
}

// Without a rule nothing is asked: the assertion alone signs the account in.
// That is what a handler has before the server wires the rule, so a wiring
// that is dropped would bring this back - the server package tests the wiring.
func TestPasskeySignInWithoutAnAccountRule(t *testing.T) {
	tenantID := uuid.MustParse(testTenantIDStr)
	userID := uuid.MustParse(testUserIDStr)
	h := testHandler(t, &mockStore{})
	a, err := webauthntest.New()
	if err != nil {
		t.Fatal(err)
	}
	registerRealPasskey(t, h, a, tenantID, userID)

	tickets := 0
	h.SetTicketIssuer(func(context.Context, uuid.UUID, uuid.UUID, []string) (string, error) {
		tickets++
		return "auth-ticket", nil
	})
	if rr := signInWithPasskey(t, h, a, tenantID, userID); rr.Code != http.StatusOK || tickets != 1 {
		t.Fatalf("without a rule the sign-in answered %d with %d ticket(s), want 200 and one; body=%s", rr.Code, tickets, rr.Body.String())
	}
}
