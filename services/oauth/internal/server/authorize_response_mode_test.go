package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// response_mode=json: an app that cannot follow a redirect to its own URL
// scheme asks for the redirect target in a JSON body. On request only - the
// default answer stays the 302 that released SDKs read the code from, and
// nothing is inferred from the Accept header.

// authorizedJSON holds the body of a response_mode=json success.
type authorizedJSON struct {
	status   string
	redirect string
	state    string
}

func decodeAuthorized(t *testing.T, r rmResult) authorizedJSON {
	t.Helper()
	if r.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%s", r.Code, r.body)
	}
	if ct := r.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, r.body)
	}
	out := authorizedJSON{}
	out.status, _ = got["status"].(string)
	out.redirect, _ = got["redirect"].(string)
	out.state, _ = got["state"].(string)
	return out
}

// Without the request parameter every caller gets the code redirect it
// always got, whatever its Accept header says.
func TestAuthorize_DefaultAnswerIsTheRedirect(t *testing.T) {
	h := rmHandler(t, nil)
	for _, accept := range []string{"", "application/json", "*/*", "text/html,application/xhtml+xml,*/*;q=0.8"} {
		r := rmAuthorize(t, h, accept, rmBasicScope, "")
		if !r.isCodeRedirect() {
			t.Fatalf("Accept=%q: want the code redirect, got %s body=%s", accept, r.describe(), r.body)
		}
	}
}

// An unknown response mode changes nothing: the redirect, as before.
func TestAuthorize_UnknownResponseModeIsIgnored(t *testing.T) {
	h := rmHandler(t, nil)
	r := rmAuthorize(t, h, "application/json", rmBasicScope, "&response_mode=form_post")
	requireCodeRedirect(t, r, "unknown response_mode")
}

func TestAuthorize_ResponseBodyOnRequest(t *testing.T) {
	h := rmHandler(t, nil)
	// An API client, and - the request is explicit - a browser Accept too.
	for _, accept := range []string{"application/json", "", "text/html"} {
		r := rmAuthorize(t, h, accept, rmBasicScope, "&response_mode=json")
		got := decodeAuthorized(t, r)

		if got.status != "authorized" {
			t.Errorf("Accept=%q: status = %q, want authorized", accept, got.status)
		}
		if !strings.HasPrefix(got.redirect, rmRedirect+"?code=") || !strings.HasSuffix(got.redirect, "&state=s1") {
			t.Errorf("Accept=%q: redirect = %q, want %s?code=...&state=s1", accept, got.redirect, rmRedirect)
		}
		if got.state != "s1" {
			t.Errorf("Accept=%q: state = %q, want s1", accept, got.state)
		}
		if loc := r.Header().Get("Location"); loc != "" {
			t.Errorf("Accept=%q: a Location header was also sent (%q): one answer, not two", accept, loc)
		}
		// The body carries the code: it must not sit in a cache or a Referer.
		if cc := r.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Accept=%q: Cache-Control = %q, want no-store", accept, cc)
		}
		if rp := r.Header().Get("Referrer-Policy"); rp != "no-referrer" {
			t.Errorf("Accept=%q: Referrer-Policy = %q, want no-referrer", accept, rp)
		}
	}
}

// The consent round trip is two authorize requests: the mode must survive
// into the link the consent answer carries, or the approval would come back
// as a redirect the app cannot follow.
func TestAuthorize_ResponseModeSurvivesConsent(t *testing.T) {
	h := rmHandler(t, nil)

	first := rmAuthorize(t, h, "application/json", rmFullScope, "&response_mode=json")
	if !first.isConsentJSON() {
		t.Fatalf("want consent_required JSON, got %s body=%s", first.describe(), first.body)
	}
	var consent map[string]any
	if err := json.Unmarshal([]byte(first.body), &consent); err != nil {
		t.Fatalf("consent answer is not JSON: %v", err)
	}
	consentURL, _ := consent["consent_url"].(string)
	if consentURL == "" {
		t.Fatal("consent answer carries no consent_url")
	}
	if !strings.Contains(consentURL, "response_mode=json") {
		t.Fatalf("the consent link lost the response mode: %s", consentURL)
	}

	// The approval: the same link, read by the same app.
	req := httptest.NewRequest(http.MethodGet, consentURL, nil)
	req.Header.Set("X-Tenant-ID", rmTenantID)
	req.Header.Set("X-User-ID", rmUserID)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	second := rmResult{ResponseRecorder: w, body: w.Body.String(), loc: w.Header().Get("Location")}

	got := decodeAuthorized(t, second)
	if got.status != "authorized" {
		t.Fatalf("approval: status = %q, want authorized (body=%s)", got.status, second.body)
	}
	if !strings.HasPrefix(got.redirect, rmRedirect+"?code=") || !strings.HasSuffix(got.redirect, "&state=s1") {
		t.Fatalf("approval: redirect = %q, want %s?code=...&state=s1", got.redirect, rmRedirect)
	}

	// Without the mode the same approval is still the redirect.
	plain := rmAuthorize(t, h, "application/json", rmBasicScope, "")
	requireCodeRedirect(t, plain, "after the round trip")
}

// The parameter is the client's statement about the answer it wants, not a
// way past authentication: with no identity the answer is the login page,
// never a body that could pass for a success.
func TestAuthorize_ResponseModeDoesNotBypassLogin(t *testing.T) {
	h := rmHandler(t, nil)
	t.Setenv("GGID_INTERNAL_SECRET", "unit-test-consent-secret")
	q := url.Values{
		"client_id": {rmClientID}, "redirect_uri": {rmRedirect}, "response_type": {"code"},
		"scope": {rmBasicScope}, "state": {"s1"}, "response_mode": {responseModeJSON},
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
	req.Header.Set("X-Tenant-ID", rmTenantID)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if strings.Contains(w.Body.String(), `"authorized"`) {
		t.Fatalf("an unauthenticated request was answered as a success: status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); strings.HasPrefix(ct, "application/json") {
		t.Fatalf("an unauthenticated request got a JSON body (%d): the SDKs read a 200 without JSON as a rejected ticket", w.Code)
	}
}
