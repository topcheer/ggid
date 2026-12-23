package service

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// The device flow hands out an access token that has to open the gateway's
// authenticated routes. The gateway accepts a token outside its configured
// audience only as a client-audience access token, and such a token that
// names a client in its claims must list that client among its audiences.
//
// The token used to carry the literal audience "ggid". It was signed and
// returned with 200, and every authenticated route then answered 401: seen
// on the production deployment on 2026-12-10, where the configured audience
// is the console client. So the flow "worked" and was unusable.
func TestDeviceAccessTokenNamesItsClientAsAudience(t *testing.T) {
	dcRepo := newMockClientRepo()
	svc := NewOAuthService(dcRepo, newMockCodeRepo(), &mockTokenRepo{}, newMockKeyProvider(), "https://test.ggid.dev")
	seedDeviceClientID(t, dcRepo, "device-app")
	userID := uuid.New()

	resp, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: testTenantID,
		ClientID: "device-app",
		Scope:    []string{"openid", "profile"},
		Issuer:   "https://test.ggid.dev",
	})
	if err != nil {
		t.Fatalf("CreateDeviceAuthorization: %v", err)
	}
	if err := svc.ApproveDeviceCode(resp.UserCode, userID, uuid.Nil); err != nil {
		t.Fatalf("ApproveDeviceCode: %v", err)
	}
	tok, err := svc.PollDeviceToken(t.Context(), resp.DeviceCode, "device-app")
	if err != nil {
		t.Fatalf("PollDeviceToken after approval: %v", err)
	}

	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tok.AccessToken, claims); err != nil {
		t.Fatalf("parse the device access token: %v", err)
	}
	want := map[string]any{
		"iss":       "https://test.ggid.dev",
		"sub":       userID.String(),
		"aud":       "device-app",
		"client_id": "device-app",
		"tenant_id": testTenantID.String(),
		"scope":     "openid profile",
	}
	for key, value := range want {
		if claims[key] != value {
			t.Errorf("%s = %v, want %v", key, claims[key], value)
		}
	}
	if jti, _ := claims["jti"].(string); jti == "" {
		t.Error("jti is empty: it is how the gateway and introspection tell an access token from an ID token")
	}
	for _, marker := range []string{"nonce", "at_hash", "c_hash", "token_use"} {
		if _, ok := claims[marker]; ok {
			t.Errorf("the access token carries %q, which marks an ID token", marker)
		}
	}
	exp, ok := claims["exp"].(float64)
	if !ok || time.Until(time.Unix(int64(exp), 0)) < 59*time.Minute {
		t.Errorf("exp = %v, want about an hour from now", claims["exp"])
	}
	if tok.Scope != "openid profile" {
		t.Errorf("response scope = %q", tok.Scope)
	}
}
