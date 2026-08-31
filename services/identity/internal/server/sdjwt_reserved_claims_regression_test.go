package server

// (#90 R40) Regression: SD-JWT issue must reject caller claims that override
// reserved JWT claim names (exp/sub/iss/...), reject the _sd_ prefix, and
// bound ttl_seconds to 1..86400.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sdjwtIssueReq90(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/sd-jwt/issue", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin") // (#114 R48) issue is admin-gated now
	return req
}

func TestSDJWTIssue_RejectsReservedClaimOverrides(t *testing.T) {
	h := &HTTPHandler{}

	cases := []string{
		`{"subject":"a","claims":{"exp":4102444800}}`,
		`{"subject":"a","claims":{"sub":"victim-admin"}}`,
		`{"subject":"a","claims":{"iss":"trusted-idp"}}`,
		`{"subject":"a","claims":{"iat":0}}`,
		`{"subject":"a","claims":{"jti":"fake"}}`,
		`{"subject":"a","claims":{"aud":"other"}}`,
		`{"subject":"a","claims":{"nbf":0}}`,
		`{"subject":"a","claims":{"_sd_email":"forged-hash"}}`,
	}
	for _, body := range cases {
		rr := httptest.NewRecorder()
		h.handleSDJWTIssue(rr, sdjwtIssueReq90(body))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("body %s: got %d want 400 (#90)", body, rr.Code)
		}
	}

	// Ordinary custom claims still work (201 or non-400).
	rr := httptest.NewRecorder()
	h.handleSDJWTIssue(rr, sdjwtIssueReq90(`{"subject":"a","ttl_seconds":60,"claims":{"email":"x@y.z"}}`))
	if rr.Code == http.StatusBadRequest {
		t.Fatalf("ordinary claim rejected: %s (#90)", rr.Body.String())
	}
}

func TestSDJWTIssue_TTLBounded(t *testing.T) {
	h := &HTTPHandler{}

	cases := []string{
		`{"subject":"a","ttl_seconds":-1}`,            // negative
		`{"subject":"a","ttl_seconds":86401}`,         // > 24h
		`{"subject":"a","ttl_seconds":9223372036854}`, // ~292y, Duration overflow territory
	}
	for _, body := range cases {
		rr := httptest.NewRecorder()
		h.handleSDJWTIssue(rr, sdjwtIssueReq90(body))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("ttl case %s: got %d want 400 (#90)", body, rr.Code)
		}
	}

	// In-range TTLs pass validation.
	for _, body := range []string{
		`{"subject":"a","ttl_seconds":1}`,
		`{"subject":"a","ttl_seconds":86400}`,
		`{"subject":"a"}`, // default 3600
	} {
		rr := httptest.NewRecorder()
		h.handleSDJWTIssue(rr, sdjwtIssueReq90(body))
		if rr.Code == http.StatusBadRequest {
			t.Fatalf("valid ttl case %s rejected: %s (#90)", body, rr.Body.String())
		}
	}
}
