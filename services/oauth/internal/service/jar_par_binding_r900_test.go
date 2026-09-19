package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

// (#900 R35 / sa-288) service-layer defense-in-depth mirror of the
// HTTP-layer binding check: a request_uri pushed by a different client must
// not resolve for this caller.
func TestCovJAR_AuthReq_RequestURI_ClientMismatch_R900(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	uri := "urn:ietf:params:oauth:request_uri:test-par-mismatch"
	parStore.Store(uri, parEntry{
		Request: &PushedAuthorizationRequest{
			ClientID:     "other-client",
			RedirectURI:  "https://app.example.com/callback",
			ResponseType: "code",
			Scope:        "openid",
		},
		ExpiresAt: time.Now().Add(5 * time.Minute),
	})
	_, err := svc.ValidateAuthorizationRequest(context.Background(), "c1", "", uri)
	if err == nil {
		t.Fatal("expected error for request_uri pushed by a different client")
	}
	if !strings.Contains(err.Error(), "different client") {
		t.Errorf("expected different-client error, got: %v", err)
	}
}
