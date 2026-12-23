package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A password that is right but belongs to an address nobody verified yet
// used to end in the service's English refusal and nothing else: the page
// had no way to ask for the link again, and a person who signs in with a
// username has no address to name the account by. Pin the way out.
func TestLoginPage_UnverifiedAddressCanBeResent(t *testing.T) {
	rec := httptest.NewRecorder()
	renderDynamicLoginPage(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=c", nil),
		uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		[]string{"password"}, "https://auth.example.com", false)
	page := rec.Body.String()

	for _, want := range []string{
		// hidden until the service says the address is the obstacle
		`<div id="pwVerifyWrap" style="display:none`,
		`邮箱还没有验证，所以暂时不能登录`,
		`<button type="button" id="pwResend">重新发送验证邮件</button>`,
		// the refusal is recognised before the generic error branch, and a new
		// attempt starts with the block hidden again
		`vw&&(vw.style.display='none');`,
		`if(r.status===403&&String(d.error?.message||d.error||'').toLowerCase().includes('email verification')){document.getElementById('pwVerifyWrap').style.display='block'`,
		// the link is asked for by what was typed into the username box
		`fetch(API_BASE+'/api/v1/auth/send-verification',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify({username:document.getElementById('pwUser').value})})`,
		// and the answer claims nothing about whether the account exists
		`如果这个账号存在，验证邮件已经发出`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}
