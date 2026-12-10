package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// validateAuthMethods checks the auth_methods array of the admin client create /
// update bodies. Returns ("", true) for an absent/empty array.
func validateAuthMethods(methods []string) (string, bool) {
	// the closed set has exactly 4 members, so anything longer is garbage
	if len(methods) > 4 {
		return "too many auth_methods (max 4)", false
	}
	seen := make(map[string]bool, len(methods))
	for _, m := range methods {
		if !domain.IsValidAuthMethod(m) {
			return "unsupported auth_method (want password|passkey|sms_otp|email_otp): " + m, false
		}
		if seen[m] {
			return "duplicate auth_method: " + m, false
		}
		seen[m] = true
	}
	return "", true
}

// selfRegistrationEnabled reports whether the tenant allows self-signup, i.e.
// whether the hosted login page should show the "注册" link. The row lives in
// the auth service's tenant_registration_config table. Fail-closed: no DB, no
// row or a lookup error all hide the link.
func selfRegistrationEnabled(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) bool {
	if pool == nil {
		return false
	}
	var enabled bool
	err := pool.QueryRow(ctx, `SELECT enabled FROM tenant_registration_config WHERE tenant_id = $1`, tenantID.String()).Scan(&enabled)
	return err == nil && enabled
}

// registrationLink builds the "还没有账号？注册" footer pointing at the hosted
// registration page, carrying the current authorize request as `next` so the
// user lands back in this OAuth flow after signing up. Consumed credentials from
// earlier failed attempts (auth_ticket / user_id) are never forwarded.
func registrationLink(r *http.Request, tenantID uuid.UUID) string {
	q := r.URL.Query()
	q.Del("auth_ticket")
	q.Del("user_id")
	// QueryEscape, not PathEscape: next is one query parameter value and the
	// authorize URL itself contains & and =, which must not split it.
	next := url.QueryEscape(r.URL.Path + "?" + q.Encode())
	return fmt.Sprintf(`<p class="reg">还没有账号？<a href="/register?tenant_id=%s&amp;next=%s">注册</a></p>`, tenantID.String(), next)
}

// renderDynamicLoginPage generates an HTML login page based on the client's
// configured auth methods. Shows only the forms for enabled methods.
func renderDynamicLoginPage(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, authMethods []string, apiBase string, registrationEnabled bool) {
	hasPassword := contains(authMethods, "password")
	hasPasskey := contains(authMethods, "passkey")
	hasSMS := contains(authMethods, "sms_otp")
	hasEmail := contains(authMethods, "email_otp")

	// Default to password if nothing configured
	if !hasPassword && !hasPasskey && !hasSMS && !hasEmail {
		hasPassword = true
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	// Build tab buttons
	var tabsHTML string
	tabIdx := 0
	if hasPassword {
		tabsHTML += tabBtn(tabIdx, "密码登录")
		tabIdx++
	}
	if hasPasskey {
		tabsHTML += tabBtn(tabIdx, "Passkey")
		tabIdx++
	}
	if hasSMS {
		tabsHTML += tabBtn(tabIdx, "短信验证码")
		tabIdx++
	}
	if hasEmail {
		tabsHTML += tabBtn(tabIdx, "邮箱验证码")
		tabIdx++
	}

	// Build tab panels
	var panelsHTML string
	panelIdx := 0
	if hasPassword {
		panelsHTML += passwordPanel(apiBase, tenantID.String(), panelIdx)
		panelIdx++
	}
	if hasPasskey {
		panelsHTML += passkeyPanel(apiBase, tenantID.String(), panelIdx)
		panelIdx++
	}
	if hasSMS {
		panelsHTML += otpPanel(apiBase, tenantID.String(), panelIdx, "sms")
		panelIdx++
	}
	if hasEmail {
		panelsHTML += otpPanel(apiBase, tenantID.String(), panelIdx, "email")
		panelIdx++
	}

	regHTML := ""
	if registrationEnabled {
		regHTML = registrationLink(r, tenantID)
	}

	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>GGID 登录</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:linear-gradient(135deg,#667eea 0%%,#764ba2 100%%);min-height:100vh;display:flex;align-items:center;justify-content:center}
.card{background:#fff;border-radius:12px;padding:40px;width:400px;max-width:90vw;min-width:0;box-shadow:0 20px 60px rgba(0,0,0,.15)}
h1{text-align:center;color:#1677ff;margin-bottom:8px;font-size:24px}
.sub{text-align:center;color:#999;margin-bottom:24px;font-size:14px}
.err{color:#e74c3c;font-size:13px;margin:8px 0;display:none}
label{display:block;margin-bottom:6px;font-weight:600;font-size:14px;color:#333}
input{width:100%%;padding:12px;border:1px solid #ddd;border-radius:8px;font-size:14px;margin-bottom:16px}
input:focus{outline:none;border-color:#1677ff}
button{width:100%%;padding:12px;background:#1677ff;color:#fff;border:none;border-radius:8px;font-size:14px;cursor:pointer}
button:hover{background:#0958d9}
button:disabled{opacity:.6;cursor:not-allowed}
.tabs-wrap{overflow-x:auto;overflow-y:hidden;margin-bottom:20px;-webkit-overflow-scrolling:touch;scrollbar-width:thin}
.tabs-wrap::-webkit-scrollbar{height:4px}
.tabs-wrap::-webkit-scrollbar-thumb{background:#e5e5e5;border-radius:2px}
.tabs{display:flex;gap:4px;width:max-content;min-width:100%%;border-bottom:2px solid #eee}
.tab{flex:0 0 auto;padding:10px 8px;font-size:13px;line-height:1.2;white-space:nowrap;cursor:pointer;border-bottom:2px solid transparent;margin-bottom:-2px;color:#999}
.tab.active{color:#1677ff;border-color:#1677ff;font-weight:600}
.panel{display:none}
.panel.active{display:block}
.otp-row{display:flex;gap:8px}
.otp-row input{flex:1;margin-bottom:0}
.otp-btn{width:auto;padding:12px 16px;white-space:nowrap;background:#f0f5ff;color:#1677ff;border:1px solid #91caff}
.redirect-info{margin-top:16px;text-align:center;font-size:12px;color:#bbb}
.reg{margin-top:18px;text-align:center;font-size:13px;color:#666}.reg a{color:#1677ff;text-decoration:none;font-weight:600}
@media (max-width:480px){.card{padding:28px 18px}.tab{padding:10px 6px}}
</style>
</head>
<body>
<div class="card">
<h1>🔐 GGID</h1>
<p class="sub">登录以继续</p>
<div class="tabs-wrap"><div class="tabs">%s</div></div>
<div id="err" class="err"></div>
%s
%s
</div>
<script>
const API_BASE='%s',TENANT_ID='%s';
function showTab(i){document.querySelectorAll('.tab').forEach((t,idx)=>t.classList.toggle('active',idx===i));document.querySelectorAll('.panel').forEach((p,idx)=>p.classList.toggle('active',idx===i));document.getElementById('err').style.display='none';}
document.querySelectorAll('.tab').forEach((t,idx)=>t.onclick=()=>showTab(idx));
function redirectWithParam(key,val){const u=new URL(window.location.href),a=u.pathname+u.search,s=a.includes('?')?'&':'?';window.location.href=a+s+key+'='+val;}

// Password login. A 403 carrying "MFA required" means the account has TOTP
// enrolled: reveal the code field and resubmit with mfa_code. Never fall back
// to a ?user_id= round-trip - the authorize endpoint ignores it, which used to
// render the login form again in an endless loop.
let pwNeedsMfa=false;
document.getElementById('pwForm')&&document.getElementById('pwForm').addEventListener('submit',async(e)=>{e.preventDefault();const b=document.getElementById('pwBtn');const er=document.getElementById('err');const idle=()=>{b.disabled=false;b.textContent=pwNeedsMfa?'验证并登录':'登录';};b.disabled=true;b.textContent='登录中...';er.style.display='none';const vw=document.getElementById('pwVerifyWrap');vw&&(vw.style.display='none');try{const body={username:document.getElementById('pwUser').value,password:document.getElementById('pwPass').value,tenant_id:TENANT_ID};if(pwNeedsMfa)body.mfa_code=document.getElementById('pwMfa').value;const r=await fetch(API_BASE+'/api/v1/auth/verify',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify(body)});const d=await r.json();if(r.status===403&&!pwNeedsMfa&&String(d.error?.message||d.error||'').toLowerCase().includes('mfa')){pwNeedsMfa=true;document.getElementById('pwMfaWrap').style.display='block';document.getElementById('pwMfa').focus();idle();er.style.color='#1677ff';er.textContent='该账号已开启两步验证，请输入验证码';er.style.display='block';return;}if(r.status===403&&String(d.error?.message||d.error||'').toLowerCase().includes('email verification')){document.getElementById('pwVerifyWrap').style.display='block';idle();return;}if(!r.ok){er.style.color='#e74c3c';er.textContent=d.error?.message||d.error||'登录失败';er.style.display='block';idle();return;}if(d.auth_ticket){redirectWithParam('auth_ticket',d.auth_ticket);}else{er.style.color='#e74c3c';er.textContent='登录服务暂不可用，请稍后重试';er.style.display='block';idle();}}catch(err){er.style.color='#e74c3c';er.textContent='网络错误';er.style.display='block';idle();}});

// Resend the verification link to the account named by the username box
document.getElementById('pwResend')&&document.getElementById('pwResend').addEventListener('click',async()=>{const b=document.getElementById('pwResend');const er=document.getElementById('err');const idle=()=>{b.disabled=false;b.textContent='重新发送验证邮件'};b.disabled=true;b.textContent='发送中...';er.style.display='none';try{const r=await fetch(API_BASE+'/api/v1/auth/send-verification',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify({username:document.getElementById('pwUser').value})});if(r.status===429){er.style.color='#e74c3c';er.textContent='发送得太频繁了，请一分钟后再试'}else if(!r.ok){er.style.color='#e74c3c';er.textContent='发送失败，请稍后再试'}else{er.style.color='#1677ff';er.textContent='如果这个账号存在，验证邮件已经发出，请查收，垃圾邮件文件夹里也找一下'}er.style.display='block'}catch(err){er.style.color='#e74c3c';er.textContent='网络错误';er.style.display='block'}idle()});

// Passkey login
async function passkeyLogin(){const btn=document.getElementById('pkBtn');if(!btn)return;btn.disabled=true;btn.textContent='请稍候...';const er=document.getElementById('err');er.style.display='none';try{const br=await fetch(API_BASE+'/api/v1/auth/webauthn/login/begin',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID}});if(!br.ok)throw new Error('无法启动Passkey认证');const opts=await br.json();const cred=await navigator.credentials.get({publicKey:opts.response});const body={id:cred.id,rawId:btoa(String.fromCharCode(...new Uint8Array(cred.rawId))),type:cred.type,response:{authenticatorData:btoa(String.fromCharCode(...new Uint8Array(cred.response.authenticatorData))),clientDataJSON:btoa(String.fromCharCode(...new Uint8Array(cred.response.clientDataJSON))),signature:btoa(String.fromCharCode(...new Uint8Array(cred.response.signature))),userHandle:cred.response.userHandle?btoa(String.fromCharCode(...new Uint8Array(cred.response.userHandle))):null}};const fr=await fetch(API_BASE+'/api/v1/auth/webauthn/login/finish',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify(body)});const res=await fr.json();if(!fr.ok)throw new Error(res.error||'Passkey验证失败');if(res.auth_ticket){redirectWithParam('auth_ticket',res.auth_ticket);}else throw new Error('未收到认证票据');}catch(e){if(e.name==='NotAllowedError')er.textContent='Passkey认证被取消';else er.textContent=e.message;er.style.display='block';btn.disabled=false;btn.textContent='使用Passkey登录';}}
document.getElementById('pkBtn')&&document.getElementById('pkBtn').addEventListener('click',passkeyLogin);

// OTP (SMS/Email) login
function setupOTP(prefix,channel){const sendBtn=document.getElementById(prefix+'SendBtn');if(!sendBtn)return;const verifyBtn=document.getElementById(prefix+'VerifyBtn');const er=document.getElementById('err');let countdown=0;sendBtn.addEventListener('click',async()=>{const id=document.getElementById(prefix+'Id').value;if(!id){er.textContent='请输入标识';er.style.display='block';return;}sendBtn.disabled=true;er.style.display='none';try{const r=await fetch(API_BASE+'/api/v1/auth/otp/send',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify({identifier:id,channel:channel})});const d=await r.json();if(!r.ok)throw new Error(d.error||'发送失败');er.textContent='验证码已发送';er.style.color='#52c41a';er.style.display='block';document.getElementById(prefix+'CodeWrap').style.display='block';countdown=60;const tick=()=>{if(countdown>0){sendBtn.textContent=countdown+'s';sendBtn.disabled=true;countdown--;setTimeout(tick,1000);}else{sendBtn.textContent='重新发送';sendBtn.disabled=false;}};tick();}catch(e){er.textContent=e.message;er.style.display='block';sendBtn.disabled=false;}});verifyBtn.addEventListener('click',async()=>{const id=document.getElementById(prefix+'Id').value;const code=document.getElementById(prefix+'Code').value;if(!code){er.textContent='请输入验证码';er.style.display='block';return;}verifyBtn.disabled=true;er.style.display='none';try{const r=await fetch(API_BASE+'/api/v1/auth/otp/verify',{method:'POST',headers:{'Content-Type':'application/json','X-Tenant-ID':TENANT_ID},body:JSON.stringify({identifier:id,code:code,channel:channel})});const d=await r.json();if(!r.ok)throw new Error(d.error||'验证失败');if(d.auth_ticket){redirectWithParam('auth_ticket',d.auth_ticket);}else throw new Error('未收到认证票据');}catch(e){er.textContent=e.message;er.style.display='block';verifyBtn.disabled=false;}});}
setupOTP('sms','sms');
setupOTP('email','email');
</script>
</body>
</html>`, tabsHTML, panelsHTML, regHTML, apiBase, tenantID.String())
}
func tabBtn(idx int, label string) string {
	active := ""
	if idx == 0 {
		active = " active"
	}
	return fmt.Sprintf(`<div class="tab%s" data-idx="%d">%s</div>`, active, idx, label)
}

func passwordPanel(apiBase, tenantID string, idx int) string {
	active := ""
	if idx == 0 {
		active = " active"
	}
	return fmt.Sprintf(`<div class="panel%s" id="panel-pw">
<form id="pwForm">
<label>用户名</label>
<input id="pwUser" type="text" required autocomplete="username" placeholder="输入用户名">
<label>密码</label>
<input id="pwPass" type="password" required autocomplete="current-password" placeholder="输入密码">
<div id="pwMfaWrap" style="display:none">
<label>两步验证码</label>
<input id="pwMfa" type="text" inputmode="numeric" autocomplete="one-time-code" maxlength="6" placeholder="输入 6 位验证码">
</div>
<button type="submit" id="pwBtn">登录</button>
</form>
<div id="pwVerifyWrap" style="display:none;margin-top:16px">
<p style="color:#856404;background:#fff3cd;padding:10px 12px;border-radius:8px;font-size:13px;line-height:1.6;margin-bottom:10px">邮箱还没有验证，所以暂时不能登录。请打开验证邮件里的链接完成验证；邮件找不到的话，可以重新发送一封。</p>
<button type="button" id="pwResend">重新发送验证邮件</button>
</div>
</div>`, active)
}

func passkeyPanel(apiBase, tenantID string, idx int) string {
	active := ""
	if idx == 0 {
		active = " active"
	}
	return fmt.Sprintf(`<div class="panel%s" id="panel-pk">
<div style="text-align:center;padding:20px 0">
<p style="color:#999;margin-bottom:16px">使用指纹、面容或安全密钥登录</p>
<button id="pkBtn" type="button">使用 Passkey 登录</button>
</div>
</div>`, active)
}

func otpPanel(apiBase, tenantID string, idx int, channel string) string {
	active := ""
	if idx == 0 {
		active = " active"
	}
	prefix := channel
	label := "手机号"
	placeholder := "+86 138 0000 0000"
	if channel == "email" {
		label = "邮箱地址"
		placeholder = "user@example.com"
	}
	return fmt.Sprintf(`<div class="panel%s" id="panel-%s">
<label>%s</label>
<input id="%sId" type="text" placeholder="%s">
<div id="%sCodeWrap" style="display:none">
<label>验证码</label>
<div class="otp-row">
<input id="%sCode" type="text" maxlength="6" placeholder="6位数字">
<button class="otp-btn" id="%sVerifyBtn" type="button">验证</button>
</div>
</div>
<button id="%sSendBtn" type="button" style="margin-top:12px">发送验证码</button>
</div>`, active, prefix, label, prefix, placeholder, prefix, prefix, prefix, prefix)
}
