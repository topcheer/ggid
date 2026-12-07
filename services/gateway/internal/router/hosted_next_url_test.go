package router

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The OAuth hosted login page links to /register?next=<authorize request> so a
// newly signed-up user resumes the authorize flow. next must never turn the
// hosted page into an open redirect or an XSS sink.
func TestHostedNextURL_SameOriginAuthorizeOnly(t *testing.T) {
	cases := []struct {
		name    string
		next    string
		allowed bool
	}{
		{"empty", "", false},
		{"authorize request is kept", "/oauth/authorize?client_id=gcid_1&state=s", true},
		{"authorize request with a nested url", "/oauth/authorize?client_id=gcid_1&redirect_uri=https%3A%2F%2Fapp.example.com%2Fcb&state=s", true},
		{"foreign origin", "https://evil.example/oauth/authorize?x=1", false},
		{"protocol relative", "//evil.example/oauth/authorize?x=1", false},
		{"bare path without query", "/oauth/authorize", false},
		{"other path", "/logout?next=/oauth/authorize?x=1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/register?next="+url.QueryEscape(tc.next), nil)
			got := hostedNextURL(req)
			var decoded string
			if err := json.Unmarshal([]byte(got), &decoded); err != nil {
				t.Fatalf("not a JSON string literal: %q (%v)", got, err)
			}
			if tc.allowed && decoded != tc.next {
				t.Fatalf("got %q, want the original authorize request", decoded)
			}
			if !tc.allowed && decoded != "/login" {
				t.Fatalf("got %q, want /login", decoded)
			}
		})
	}
}

func TestHostedNextURL_ScriptInjectionEscaped(t *testing.T) {
	next := `/oauth/authorize?client_id="></script><script>alert(1)</script>&state=s`
	got := hostedNextURL(httptest.NewRequest("GET", "/register?next="+url.QueryEscape(next), nil))
	if strings.ContainsAny(got, "<>") {
		t.Fatalf("markup must be escaped inside the script literal: %s", got)
	}
	var decoded string
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded != next {
		t.Fatalf("must be a JSON string literal that round-trips: %q (%v)", got, err)
	}
}
