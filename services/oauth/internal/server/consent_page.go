package server

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
)

// Hosted consent screen.
//
// The authorize endpoint answers an extended-scope request that carries no
// consent token with 200 JSON {"status":"consent_required","consent_url":...}.
// That body is a contract for API clients, which follow consent_url themselves.
// A browser that the hosted login page just navigated to authorize cannot act
// on a JSON document: the user is left looking at a raw object and the app
// never receives its callback. For document navigations (text/html in Accept)
// the decision is therefore rendered as an HTML page whose only actions are
// the two outcomes the JSON contract already implies: follow consent_url
// (approve) or return to the client with error=access_denied (deny).

// scopeDescriptions labels the well-known scopes for the consent screen.
// Unknown scopes are listed verbatim so nothing an app asks for is hidden.
var scopeDescriptions = map[string]string{
	"openid":         "确认您的身份",
	"profile":        "读取您的基本资料（用户名、显示名称）",
	"email":          "读取您的邮箱地址",
	"address":        "读取您的地址信息",
	"phone":          "读取您的手机号",
	"offline_access": "在您离线时保持访问（签发刷新令牌）",
}

// acceptsHTML reports whether the request is a browser navigation for a
// document rather than an API call. Only an explicit text/html in Accept
// counts: "*/*" callers (curl, SDKs, service accounts) keep the JSON contract.
func acceptsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// responseModeJSON is the one response mode this endpoint adds to OAuth's
// query / fragment / form_post: the redirect target in a JSON body, for an
// app that cannot follow a redirect to its own URL scheme (a React Native
// app, whose HTTP layer follows every redirect and cannot read a Location).
const responseModeJSON = "json"

// wantsJSONRedirect reports whether the authorize request asked for
// response_mode=json.
func wantsJSONRedirect(r *http.Request) bool {
	return r.FormValue("response_mode") == responseModeJSON
}

// writeAuthorizeSuccess answers a successful authorization: the 302 to the
// client's redirect_uri, or - when the request asked for response_mode=json -
// the same target in a JSON body. On request only, never inferred from
// Accept: released SDKs read the code out of the 302's Location header and
// take a 200 for a rejected ticket. The caller has set the no-store headers.
func writeAuthorizeSuccess(w http.ResponseWriter, r *http.Request, redirectURL, state string) {
	if wantsJSONRedirect(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "authorized",
			"redirect": redirectURL,
			"state":    state,
		})
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// consentDenyURL builds the client return URL for a denied request:
// redirect_uri with error=access_denied and the original state (RFC 6749
// section 4.1.2.1). redirectURI must already be validated against the
// client's registered redirect URIs -- this function does not re-check it.
func consentDenyURL(redirectURI, state string) string {
	sep := "?"
	if strings.Contains(redirectURI, "?") {
		sep = "&"
	}
	deny := redirectURI + sep + "error=access_denied"
	if state != "" {
		deny += "&state=" + url.QueryEscape(state)
	}
	return deny
}

// consentRequest is what the consent decision needs to know about an
// extended-scope authorize request.
type consentRequest struct {
	ClientName  string
	ClientID    string
	Scopes      []string
	ApproveURL  string // server-signed single-use consent URL (authorize + consent token + fresh auth ticket)
	RedirectURI string // already validated against the client's registered redirect URIs
	State       string
}

// writeConsentRequired asks the user to approve an extended-scope request: an
// HTML decision page for browser navigations, the consent_required JSON for
// API clients.
func writeConsentRequired(w http.ResponseWriter, r *http.Request, c consentRequest) {
	if acceptsHTML(r) {
		renderConsentPage(w, c.ClientName, c.Scopes, c.ApproveURL, consentDenyURL(c.RedirectURI, c.State))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "consent_required",
		"client_id":        c.ClientID,
		"requested_scopes": c.Scopes,
		"state":            c.State,
		"message":          "User consent is required for the requested scopes.",
		"consent_url":      c.ApproveURL,
	})
}

// renderConsentPage writes the hosted consent page: client name, the requested
// permissions, and two plain links. Nothing here approves automatically -- the
// signed consent URL is only followed by the user's own click, and the page is
// not frameable (CSP frame-ancestors 'none' is set by the server middleware).
func renderConsentPage(w http.ResponseWriter, clientName string, scopes []string, approveURL, denyURL string) {
	var list strings.Builder
	for _, s := range scopes {
		label, known := scopeDescriptions[s]
		if !known {
			label = "访问权限：" + s
		}
		fmt.Fprintf(&list, "<li><span class=\"scope\">%s</span><span class=\"desc\">%s</span></li>",
			html.EscapeString(s), html.EscapeString(label))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The consent URL is a live credential (consent token + auth ticket): never cache.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>GGID 授权</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:linear-gradient(135deg,#667eea 0%%,#764ba2 100%%);min-height:100vh;display:flex;align-items:center;justify-content:center;padding:16px}
.card{background:#fff;border-radius:12px;padding:36px;width:400px;max-width:90vw;box-shadow:0 20px 60px rgba(0,0,0,.15)}
h1{text-align:center;color:#1677ff;margin-bottom:8px;font-size:22px}
.sub{text-align:center;color:#999;margin-bottom:24px;font-size:14px}
.who{text-align:center;color:#333;font-size:15px;margin-bottom:18px;overflow-wrap:anywhere}
ul{list-style:none;margin-bottom:24px}
li{display:flex;flex-direction:column;gap:2px;padding:10px 12px;border:1px solid #eee;border-radius:8px;margin-bottom:8px}
.scope{color:#1677ff;font-size:13px;font-weight:600;overflow-wrap:anywhere}
.desc{color:#555;font-size:14px}
.btn{display:block;width:100%%;padding:12px;background:#1677ff;color:#fff;border-radius:8px;font-size:14px;text-align:center;text-decoration:none}
.btn:hover{background:#0958d9}
.deny{display:block;width:100%%;padding:12px;margin-top:8px;background:#fff;color:#666;border:1px solid #ddd;border-radius:8px;font-size:14px;text-align:center;text-decoration:none}
.deny:hover{border-color:#999;color:#333}
.note{margin-top:18px;text-align:center;font-size:12px;color:#bbb}
</style>
</head>
<body>
<div class="card">
<h1>GGID 授权</h1>
<p class="sub">以下应用请求访问您的账号</p>
<p class="who"><strong>%s</strong></p>
<ul>%s</ul>
<a class="btn" href="%s">授权并继续</a>
<a class="deny" href="%s">取消</a>
<p class="note">点击“授权并继续”后将返回该应用。</p>
</div>
</body>
</html>`, html.EscapeString(clientName), list.String(), html.EscapeString(approveURL), html.EscapeString(denyURL))
}
