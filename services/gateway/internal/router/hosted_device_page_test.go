package router

import (
	"strings"
	"testing"
)

// The hosted /device page must identify the approving user with the access
// token of its own sign-in. It used to send an X-User-ID header and no token
// at all, so the gateway answered 401 to every approval made on the page and
// the device flow could not be completed in a browser (r263).
func TestHostedDevicePageIdentifiesTheUserWithTheToken(t *testing.T) {
	page := hostedDeviceApproveHTML
	for _, want := range []string{
		// the sign-in whose token the page uses
		`fetch("/api/v1/auth/verify"`,
		// approve and deny both carry it
		`fetch("/api/v1/oauth/device/approve"`,
		`fetch("/api/v1/oauth/device/verify"`,
		`action:"deny"`,
		// and no code can be approved without a sign-in
		`if(!token){showErr("Sign in first");return}`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the device page must contain %s", want)
		}
	}
	// Every call the page makes with the token carries it: the two
	// Authorization headers are as many as the authenticated calls.
	if got := strings.Count(page, `"Authorization":"Bearer "+token`); got != 2 {
		t.Errorf("the approve and the deny call must both carry the token, found %d Authorization headers", got)
	}
	// A user id named by the page is not an identity.
	for _, unwanted := range []string{`"X-User-ID"`, `user_id=`, `window._userId`} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the device page must not send %s: the gateway derives the user from the token", unwanted)
		}
	}
	if !strings.Contains(page, `onclick="doDeny()"`) {
		t.Error("the device page must offer a way to deny the request")
	}
}
