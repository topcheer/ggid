package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Hosted consent screen: an extended-scope authorize that needs consent must
// not dead-end the browser on a JSON body. Navigations (text/html) get the
// HTML decision page; every other Accept keeps the consent_required JSON.

const testConsentURL = "/oauth/authorize?consent=tok123&client_id=gcid_vc&scope=openid%20profile%20email%20offline_access&state=s1&auth_ticket=t1"

func vcConsent() consentRequest {
	return consentRequest{
		ClientName:  "VirtualCourt iOS",
		ClientID:    "gcid_vc",
		Scopes:      []string{"openid", "profile", "email", "offline_access"},
		ApproveURL:  testConsentURL,
		RedirectURI: "https://vc.example.com/oauth/callback",
		State:       "s1",
	}
}

func TestWriteConsentRequired_HTMLForBrowserNavigation(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	writeConsentRequired(rec, req, vcConsent())

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store (the page carries a live consent URL)", cc)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"VirtualCourt iOS",
		"在您离线时保持访问",
		`href="/oauth/authorize?consent=tok123&amp;client_id=gcid_vc`,
		`href="https://vc.example.com/oauth/callback?error=access_denied&amp;state=s1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("consent page is missing %q", want)
		}
	}
	if strings.Contains(body, "consent_required") {
		t.Error("browser navigation must not be answered with the API JSON contract")
	}
}

func TestWriteConsentRequired_EscapesClientNameAndScopes(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	req.Header.Set("Accept", "text/html")

	c := vcConsent()
	c.ClientName = `<script>alert(1)</script>`
	c.Scopes = []string{"openid", `<img src=x onerror=alert(2)>`}
	c.RedirectURI, c.State = "https://app.example.com/cb", ""
	writeConsentRequired(rec, req, c)

	body := rec.Body.String()
	for _, raw := range []string{"<script>alert(1)</script>", "<img src=x"} {
		if strings.Contains(body, raw) {
			t.Errorf("client-controlled %q injected into the page unescaped", raw)
		}
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("client name should be HTML-escaped")
	}
	// No state in the request -> the deny link carries no state parameter either.
	if !strings.Contains(body, `href="https://app.example.com/cb?error=access_denied">取消</a>`) {
		t.Error("deny link without state should be redirect_uri?error=access_denied with nothing appended")
	}
	// An unknown scope is still shown, escaped, so nothing an app asks for is hidden.
	if !strings.Contains(body, "&lt;img src=x onerror=alert(2)&gt;") {
		t.Error("unknown scope should be listed verbatim (escaped)")
	}
}

func TestWriteConsentRequired_JSONForAPIClients(t *testing.T) {
	for _, accept := range []string{"", "*/*", "application/json"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}

		writeConsentRequired(rec, req, vcConsent())

		if rec.Code != http.StatusOK {
			t.Fatalf("Accept=%q: status = %d, want 200", accept, rec.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("Accept=%q: body is not JSON: %v", accept, err)
		}
		if got["status"] != "consent_required" || got["consent_url"] != testConsentURL || got["client_id"] != "gcid_vc" || got["state"] != "s1" {
			t.Errorf("Accept=%q: unexpected JSON contract %v", accept, got)
		}
		if scopes, _ := got["requested_scopes"].([]any); len(scopes) != 4 {
			t.Errorf("Accept=%q: requested_scopes = %v", accept, got["requested_scopes"])
		}
	}
}

func TestConsentDenyURL(t *testing.T) {
	cases := map[string]struct{ redirectURI, state, want string }{
		"plain https":    {"https://vc.example.com/oauth/callback", "s1", "https://vc.example.com/oauth/callback?error=access_denied&state=s1"},
		"no state":       {"https://vc.example.com/oauth/callback", "", "https://vc.example.com/oauth/callback?error=access_denied"},
		"existing query": {"https://vc.example.com/cb?x=1", "a b", "https://vc.example.com/cb?x=1&error=access_denied&state=a+b"},
		"custom scheme":  {"com.example.app:/oauth/callback", "s", "com.example.app:/oauth/callback?error=access_denied&state=s"},
	}
	for name, c := range cases {
		if got := consentDenyURL(c.redirectURI, c.state); got != c.want {
			t.Errorf("%s: consentDenyURL = %q, want %q", name, got, c.want)
		}
	}
}
