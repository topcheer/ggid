package server

import (
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	stderrors "errors"

	"github.com/ggid/ggid/services/auth/internal/service"
)

// finishEmailVerification consumes the token and records the email as
// verified. The link in the mail is opened by a browser, which gets a page;
// anything else gets the JSON these endpoints always answered.
func (h *Handler) finishEmailVerification(w http.ResponseWriter, r *http.Request, token string) {
	if token == "" {
		writeError(w, http.StatusBadRequest, "token is required")
		return
	}
	tenantID, userID, err := h.authSvc.CompleteEmailVerification(r.Context(), token)
	switch {
	case err == nil:
		h.publishAuditEvent("user.email_verify", "success", tenantID, userID)
		if wantsHTML(r) {
			writeEmailVerificationPage(w, r, emailVerifyPageVerified)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "verified"})
	case stderrors.Is(err, service.ErrVerificationTokenInvalid):
		if wantsHTML(r) {
			writeEmailVerificationPage(w, r, emailVerifyPageExpired)
			return
		}
		writeError(w, http.StatusUnauthorized, "invalid or expired verification token")
	default:
		slog.Error("email verification: could not record the verification", "err", err)
		if wantsHTML(r) {
			writeEmailVerificationPage(w, r, emailVerifyPageRetry)
			return
		}
		writeError(w, http.StatusServiceUnavailable, "could not verify email, try again")
	}
}

// wantsHTML reports whether the caller is a browser: links are opened by
// one, and API clients do not ask for text/html.
func wantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

type emailVerifyPage int

const (
	emailVerifyPageVerified emailVerifyPage = iota
	emailVerifyPageExpired
	emailVerifyPageRetry
)

var emailVerifyPageText = map[string][3][2]string{
	// [outcome]{heading, body}
	//
	// The expired page must not send the reader to sign in first: sign-in is
	// refused until the address is verified. The way forward is a new mail,
	// which the app or console requests without a token
	// (POST /api/v1/auth/send-verification, with X-Tenant-ID).
	"en": {
		emailVerifyPageVerified: {"Email verified", "Your email address is verified. You can sign in now and close this page."},
		emailVerifyPageExpired:  {"This link is no longer valid", "The link has expired or was already used. Ask for a new verification email in the app you signed up with, then open the new link."},
		emailVerifyPageRetry:    {"Not done yet", "The address could not be recorded as verified just now. Open this link again in a minute."},
	},
	"zh": {
		emailVerifyPageVerified: {"邮箱已验证", "你的邮箱地址已验证，现在可以登录，然后关闭这个页面。"},
		emailVerifyPageExpired:  {"链接已失效", "链接已过期或已被使用。请在注册时使用的应用里重新申请验证邮件，然后打开新的链接。"},
		emailVerifyPageRetry:    {"还没有完成", "暂时无法把该地址记为已验证，请稍后再打开一次这个链接。"},
	},
}

type emailVerifyPageData struct {
	Lang    string
	Heading string
	Body    string
}

// emailVerifyPageTmpl is the result page of a verification link. The token
// is in the address of the request that shows it, so the page carries
// nothing a referrer could leak to and is never stored.
var emailVerifyPageTmpl = template.Must(template.New("email_verify").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>{{.Heading}}</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f4f5f7;color:#1d2129;font:16px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif}
main{box-sizing:border-box;width:100%;max-width:420px;margin:24px;padding:32px 28px;background:#fff;border-radius:14px;box-shadow:0 8px 30px rgba(0,0,0,.09)}
h1{font-size:22px;margin:0 0 10px}
p{margin:0;color:#5c6370}
@media (prefers-color-scheme:dark){body{background:#111;color:#e8eaed}main{background:#1d2129;box-shadow:none}p{color:#aeb4bf}}
</style></head>
<body><main>
<h1>{{.Heading}}</h1>
<p>{{.Body}}</p>
</main></body></html>
`))

func writeEmailVerificationPage(w http.ResponseWriter, r *http.Request, page emailVerifyPage) {
	lang := "en"
	if strings.Contains(strings.ToLower(r.Header.Get("Accept-Language")), "zh") {
		lang = "zh"
	}
	text := emailVerifyPageText[lang][page]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := emailVerifyPageTmpl.Execute(w, emailVerifyPageData{Lang: lang, Heading: text[0], Body: text[1]}); err != nil {
		slog.Error("email verification: render result page", "err", err)
	}
}
