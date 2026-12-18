// Package router contains static HTML/JSON templates served by the Gateway.
// Extracting them into a separate file keeps the Go routing logic testable.
package router

const swaggerHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>GGID API Documentation</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
  <style>body{margin:0}</style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    window.onload=function(){
      SwaggerUIBundle({
        url:'/api-docs',
        dom_id:'#swagger-ui',
        deepLinking:true,
        presets:[SwaggerUIBundle.presets.apis],
        layout:'BaseLayout',
        requestInterceptor:function(req){
          req.headers['X-Tenant-ID']='__TENANT_ID__';
          return req;
        }
      })
    }
  </script>
</body>
</html>`

const hostedLoginHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Sign In — GGID</title>
  <style>
    *{margin:0;padding:0;box-sizing:border-box}
    body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#f0f2f5;display:flex;align-items:center;justify-content:center;min-height:100vh}
    .card{background:#fff;border-radius:12px;box-shadow:0 2px 10px rgba(0,0,0,.08);width:400px;max-width:90vw;padding:36px}
    .logo{font-size:28px;font-weight:800;text-align:center;margin-bottom:6px;color:#1a1a1a}
    .logo span{color:#4f46e5}
    .subtitle{text-align:center;color:#6b7280;font-size:14px;margin-bottom:24px}
    .field{margin-bottom:16px}
    label{display:block;font-size:13px;font-weight:600;color:#374151;margin-bottom:5px}
    input{width:100%;padding:10px 12px;border:1px solid #d1d5db;border-radius:8px;font-size:14px;outline:none;transition:border-color .2s}
    input:focus{border-color:#4f46e5;box-shadow:0 0 0 3px rgba(79,70,229,.1)}
    .btn{width:100%;padding:11px;border:none;border-radius:8px;font-size:14px;font-weight:600;cursor:pointer;transition:background .2s}
    .btn-primary{background:#4f46e5;color:#fff}
    .btn-primary:hover{background:#4338ca}
    .btn-primary:disabled{opacity:.5;cursor:not-allowed}
    .divider{display:flex;align-items:center;margin:20px 0;color:#9ca3af;font-size:12px}
    .divider::before,.divider::after{content:'';flex:1;height:1px;background:#e5e7eb}
    .divider span{padding:0 12px}
    .social{display:grid;grid-template-columns:1fr 1fr 1fr;gap:8px}
    .btn-social{padding:10px;border:1px solid #d1d5db;border-radius:8px;background:#fff;font-size:13px;font-weight:500;cursor:pointer;text-align:center;transition:background .2s}
    .btn-social:hover{background:#f9fafb}
    .error{background:#fef2f2;border:1px solid #fecaca;color:#dc2626;padding:10px 12px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}
    .success{background:#f0fdf4;border:1px solid #bbf7d0;color:#16a34a;padding:10px 12px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}
    .footer{text-align:center;margin-top:20px;font-size:12px;color:#9ca3af}
    .footer a{color:#4f46e5;text-decoration:none}
    .mfa{display:none}
    .hint{background:#eff6ff;border:1px solid #bfdbfe;color:#1e40af;padding:8px 12px;border-radius:8px;font-size:12px;margin-top:16px;text-align:center}
  </style>
</head>
<body>
<div class="card">
  <div class="logo">G<span>GID</span></div>
  <div class="subtitle" id="subtitle">Sign in to your account</div>

  <div class="error" id="err"></div>
  <div class="success" id="ok"></div>

  <!-- Login Form -->
  <div id="login-form">
    <div class="field">
      <label>Username</label>
      <input type="text" id="username" placeholder="admin" autocomplete="username">
    </div>
    <div class="field">
      <label>Password</label>
      <input type="password" id="password" placeholder="Your password" autocomplete="current-password">
    </div>
    <div class="field" id="mfa-row" style="display:none">
      <label>MFA Code</label>
      <input type="text" id="mfa-code-input" placeholder="123456" maxlength="6" autocomplete="one-time-code" style="display:none" onkeyup="if(event.keyCode===13)doLogin()">
    </div>
    <button class="btn btn-primary" id="login-btn" onclick="doLogin()">Sign In</button>

    <div class="divider"><span>or continue with</span></div>
    <div class="social">
      <button class="btn-social" onclick="socialLogin('google')">Google</button>
      <button class="btn-social" onclick="socialLogin('github')">GitHub</button>
      <button class="btn-social" onclick="socialLogin('oidc')">SSO</button>
    </div>

    <div class="hint">Use the credentials you set up during registration</div>
    <div class="footer">
      <a href="/forgot-password">Forgot password?</a> ·
      <a href="/register">Create account</a>
    </div>
  </div>

  <!-- MFA Form -->
  <div id="mfa-form" style="display:none">
    <div class="field">
      <label>Authentication Code</label>
      <input type="text" id="mfa-code" placeholder="123456" maxlength="6" onkeyup="if(event.keyCode===13)doMfa()">
    </div>
    <button class="btn btn-primary" onclick="doMfa()">Verify</button>
  </div>
</div>

<script>
const T="__TENANT_ID__";
const params=new URLSearchParams(location.search);
const redirectUri=(function(){const u=params.get("redirect_uri")||"/";try{if(u.includes("\\"))return"/";const p=new URL(u,location.origin);if(p.origin!==location.origin)return"/";/* #314 R130: an absolute same-origin URL like https://host//evil.com passes the origin check but yields the protocol-relative pathname //evil.com - window.location.href would jump off-site after auth. */if(p.pathname.startsWith("//"))return"/";return p.pathname+p.search+p.hash}catch(e){return"/"}})();

function showErr(m){const e=document.getElementById("err");e.textContent=m;e.style.display="block";setTimeout(()=>e.style.display="none",5000)}
function showOk(m){const e=document.getElementById("ok");e.textContent=m;e.style.display="block"}

async function doLogin(){
  const u=document.getElementById("username").value;
  const p=document.getElementById("password").value;
  if(!u||!p){showErr("Please enter username and password");return}
  const btn=document.getElementById("login-btn");
  btn.disabled=true;btn.textContent="Signing in...";
  try{
    const body={username:u,password:p};
    // If MFA input is visible, include the code
    const mfaInp=document.getElementById("mfa-code-input");
    if(mfaInp&&mfaInp.style.display!=="none"){
      body.mfa_code=mfaInp.value.trim();
      if(!body.mfa_code){showErr("Please enter your MFA code");return}
    }
    const r=await fetch("/api/v1/auth/verify",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify(body)});
    const d=await r.json();
    // Handle both 200 (mfa_required flag) and 403 (MFA required as error)
    if(!r.ok){
      if(r.status===403&&(d.error||"").toLowerCase().includes("mfa")){
        // Show MFA input — re-send username+password+mfa_code on next submit
        document.getElementById("mfa-row").style.display="flex";
        mfaInp.style.display="block";
        mfaInp.focus();
        btn.textContent="Verify & Sign In";
        showErr("");
        return;
      }
      showErr(d.error||d.detail||"Login failed");return;
    }
    if(d.mfa_required){
      // Show MFA input
      document.getElementById("mfa-row").style.display="flex";
      mfaInp.style.display="block";
      mfaInp.focus();
      btn.textContent="Verify & Sign In";
      showErr("");
      return;
    }
    localStorage.setItem("ggid_user_id",d.user_id);
    localStorage.setItem("ggid_tenant_id",d.tenant_id);
    showOk("Success! Redirecting...");
    // If on /oauth/authorize, redirect back with user_id to complete OAuth flow
    if(location.pathname==="/oauth/authorize"){
      const url=new URL(location.href);
      url.searchParams.set("user_id",d.user_id);
      setTimeout(()=>window.location.href=url.toString(),500);
    } else {
      setTimeout(()=>window.location.href=redirectUri,500);
    }
  }catch(e){showErr("Network error — is the API running?")}
  finally{btn.disabled=false;btn.textContent="Sign In"}
}

async function doMfa(){
  const code=document.getElementById("mfa-code").value;
  if(!code){showErr("Please enter your MFA code");return}
  const u=document.getElementById("username").value;
  const p=document.getElementById("password").value;
  try{
    const r=await fetch("/api/v1/auth/verify",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify({username:u,password:p,mfa_code:code})});
    const d=await r.json();
    if(!r.ok){showErr(d.error||"Invalid code");return}
    localStorage.setItem("ggid_access_token",d.access_token);
    localStorage.setItem("ggid_user_id",d.user_id);
    localStorage.setItem("ggid_tenant_id",d.tenant_id);
    showOk("Verified! Redirecting...");
    if(location.pathname==="/oauth/authorize"){
      const url=new URL(location.href);
      url.searchParams.set("user_id",d.user_id);
      setTimeout(()=>window.location.href=url.toString(),500);
    } else {
      setTimeout(()=>window.location.href=redirectUri,500);
    }
  }catch(e){showErr("Network error")}
}

function socialLogin(p){
  fetch("/api/v1/auth/oauth/"+p,{method:"POST",headers:{"X-Tenant-ID":T}})
    .then(r=>r.json()).then(d=>{if(d.auth_url)window.location.href=d.auth_url}).catch(()=>showErr(p+" login not configured"));
}
</script>
</body>
</html>`

const hostedRegisterHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Create Account — GGID</title>
<style>*{margin:0;padding:0;box-sizing:border-box}body{font-family:-apple-system,BlinkMacSystemFont,sans-serif;background:#f0f2f5;display:flex;align-items:center;justify-content:center;min-height:100vh}.card{background:#fff;border-radius:12px;box-shadow:0 2px 10px rgba(0,0,0,.08);width:400px;max-width:90vw;padding:36px}.logo{font-size:28px;font-weight:800;text-align:center;margin-bottom:6px}.logo span{color:#4f46e5}.sub{text-align:center;color:#6b7280;font-size:14px;margin-bottom:24px}.field{margin-bottom:16px}label{display:block;font-size:13px;font-weight:600;margin-bottom:5px}input{width:100%;padding:10px 12px;border:1px solid #d1d5db;border-radius:8px;font-size:14px}.btn{width:100%;padding:11px;border:none;border-radius:8px;background:#4f46e5;color:#fff;font-size:14px;font-weight:600;cursor:pointer}.btn:hover{background:#4338ca}.err{background:#fef2f2;border:1px solid #fecaca;color:#dc2626;padding:10px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}.ok{background:#f0fdf4;border:1px solid #bbf7d0;color:#16a34a;padding:10px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}.footer{text-align:center;margin-top:20px;font-size:12px;color:#9ca3af}.footer a{color:#4f46e5;text-decoration:none}</style>
</head><body><div class="card">
<div class="logo">G<span>GID</span></div><div class="sub">Create your account</div>
<div class="err" id="err"></div><div class="ok" id="ok"></div>
<div class="field"><label>Username</label><input type="text" id="username" placeholder="Choose a username"></div>
<div class="field"><label>Email</label><input type="email" id="email" placeholder="you@example.com"></div>
<div class="field"><label>Password</label><input type="password" id="password" placeholder="At least 8 characters"></div>
<div class="field"><label>Full Name</label><input type="text" id="name" placeholder="Your name"></div>
<button class="btn" id="btn" onclick="doRegister()">Create Account</button>
<div class="footer">Already have an account? <a href="/login">Sign in</a></div>
</div><script>
const T="__TENANT_ID__";
// NEXT is the same-origin /oauth/authorize request to resume after sign-up (server-validated).
const NEXT=__NEXT__;
function showErr(m){const e=document.getElementById("err");e.textContent=m;e.style.display="block";setTimeout(()=>e.style.display="none",5000)}
function showOk(m){const e=document.getElementById("ok");e.textContent=m;e.style.display="block"}
async function doRegister(){
  const u=document.getElementById("username").value,p=document.getElementById("password").value,e=document.getElementById("email").value,n=document.getElementById("name").value;
  if(!u||!p||!e){showErr("Username, email, and password are required");return}
  const btn=document.getElementById("btn");btn.disabled=true;btn.textContent="Creating...";
  try{
    const r=await fetch("/api/v1/auth/register",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify({username:u,email:e,password:p,name:n})});
    const d=await r.json();
    if(!r.ok){showErr(d.error||"Registration failed");return}
    showOk("Account created! Redirecting...");
    setTimeout(()=>{window.location.href=NEXT||"/login"},1500);
  }catch(err){showErr("Network error")}
  finally{btn.disabled=false;btn.textContent="Create Account"}
}
</script></body></html>`

const hostedForgotPasswordHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Reset Password — GGID</title>
<style>*{margin:0;padding:0;box-sizing:border-box}body{font-family:-apple-system,BlinkMacSystemFont,sans-serif;background:#f0f2f5;display:flex;align-items:center;justify-content:center;min-height:100vh}.card{background:#fff;border-radius:12px;box-shadow:0 2px 10px rgba(0,0,0,.08);width:400px;max-width:90vw;padding:36px}.logo{font-size:28px;font-weight:800;text-align:center;margin-bottom:6px}.logo span{color:#4f46e5}.sub{text-align:center;color:#6b7280;font-size:14px;margin-bottom:24px}.field{margin-bottom:16px}label{display:block;font-size:13px;font-weight:600;margin-bottom:5px}input{width:100%;padding:10px 12px;border:1px solid #d1d5db;border-radius:8px;font-size:14px}.btn{width:100%;padding:11px;border:none;border-radius:8px;background:#4f46e5;color:#fff;font-size:14px;font-weight:600;cursor:pointer}.ok{background:#f0fdf4;border:1px solid #bbf7d0;color:#16a34a;padding:10px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}.footer{text-align:center;margin-top:20px;font-size:12px;color:#9ca3af}.footer a{color:#4f46e5;text-decoration:none}</style>
</head><body><div class="card">
<div class="logo">G<span>GID</span></div><div class="sub">Reset your password</div>
<div class="ok" id="ok"></div>
<div class="field"><label>Email or Username</label><input type="text" id="email" placeholder="you@example.com"></div>
<button class="btn" onclick="doReset()">Send Reset Link</button>
<div class="footer"><a href="/login">Back to sign in</a></div>
</div><script>
const T="__TENANT_ID__";
function showOk(m){const e=document.getElementById("ok");e.textContent=m;e.style.display="block"}
async function doReset(){
  const e=document.getElementById("email").value;
  if(!e)return;
  try{
    await fetch("/api/v1/auth/password/forgot",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify({email:e})});
  }catch(err){}
  showOk("If that email exists, a reset link has been sent.");
}
</script></body></html>`

const hostedResetPasswordHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Reset Password — GGID</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}body{font-family:system-ui,sans-serif;background:#f0f2f5;display:flex;justify-content:center;align-items:center;min-height:100vh}
.card{background:#fff;border-radius:12px;padding:2.5rem;width:100%;max-width:400px;box-shadow:0 4px 12px rgba(0,0,0,.1)}
h1{font-size:1.5rem;margin-bottom:.5rem}label{display:block;font-size:.85rem;color:#666;margin-bottom:.3rem}
input{width:100%;padding:.6rem;border:1px solid #ddd;border-radius:6px;font-size:1rem;margin-bottom:1rem}
button{width:100%;padding:.7rem;background:#2563eb;color:#fff;border:none;border-radius:6px;font-size:1rem;cursor:pointer}
button:hover{background:#1d4ed8}.err{color:#dc2626;font-size:.85rem;margin-bottom:.5rem;min-height:1.2em}
.ok{color:#16a34a;font-size:.85rem;margin-bottom:.5rem;min-height:1.2em}
</style></head><body><div class="card">
<h1>Set New Password</h1>
<p style="color:#666;font-size:.9rem;margin-bottom:1.5rem">Enter your new password below.</p>
<div id="err" class="err"></div>
<div id="ok" class="ok"></div>
<label for="np">New Password</label>
<input type="password" id="np" placeholder="8+ chars, upper, lower, digit" />
<label for="cp">Confirm Password</label>
<input type="password" id="cp" placeholder="Repeat new password" />
<button id="btn" onclick="reset()">Reset Password</button>
</div><script>
function reset(){
 var np=document.getElementById('np').value,cp=document.getElementById('cp').value;
 var t=new URLSearchParams(location.search).get('token');
 if(!t){document.getElementById('err').textContent='Missing reset token.';return}
 if(np!==cp){document.getElementById('err').textContent='Passwords do not match.';return}
 if(np.length<8){document.getElementById('err').textContent='Password must be 8+ chars.';return}
 var btn=document.getElementById('btn');btn.disabled=true;btn.textContent='Resetting...';
 fetch('/api/v1/auth/password/reset',{method:'POST',headers:{'Content-Type':'application/json'},
  body:JSON.stringify({token:t,new_password:np})})
 .then(function(r){return r.json().then(function(d){return{ok:r.ok,data:d}})})
 .then(function(r){
  btn.disabled=false;btn.textContent='Reset Password';
  if(r.ok){document.getElementById('ok').textContent='Password reset! Redirecting to login...';
   setTimeout(function(){location.href='/login'},2000)}
  else{document.getElementById('err').textContent=r.data.error?r.data.error.message||'Reset failed':'Reset failed'}
 }).catch(function(){btn.disabled=false;btn.textContent='Reset Password';
  document.getElementById('err').textContent='Network error. Please try again.'})
}
</script></body></html>`

const hostedDeviceApproveHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Authorize Device — GGID</title>
  <style>
    *{margin:0;padding:0;box-sizing:border-box}
    body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#f0f2f5;display:flex;align-items:center;justify-content:center;min-height:100vh}
    .card{background:#fff;border-radius:12px;box-shadow:0 2px 10px rgba(0,0,0,.08);width:440px;max-width:90vw;padding:36px}
    .logo{font-size:28px;font-weight:800;text-align:center;margin-bottom:6px;color:#1a1a1a}
    .logo span{color:#4f46e5}
    .subtitle{text-align:center;color:#6b7280;font-size:14px;margin-bottom:24px}
    .field{margin-bottom:16px}
    label{display:block;font-size:13px;font-weight:600;color:#374151;margin-bottom:5px}
    input{width:100%;padding:10px 12px;border:1px solid #d1d5db;border-radius:8px;font-size:14px;outline:none;transition:border-color .2s}
    input:focus{border-color:#4f46e5;box-shadow:0 0 0 3px rgba(79,70,229,.1)}
    .btn{width:100%;padding:11px;border:none;border-radius:8px;font-size:14px;font-weight:600;cursor:pointer;transition:background .2s}
    .btn-primary{background:#4f46e5;color:#fff}
    .btn-primary:hover{background:#4338ca}
    .btn-primary:disabled{opacity:.5;cursor:not-allowed}
    .error{background:#fef2f2;border:1px solid #fecaca;color:#dc2626;padding:10px 12px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}
    .success{background:#f0fdf4;border:1px solid #bbf7d0;color:#16a34a;padding:10px 12px;border-radius:8px;font-size:13px;margin-bottom:16px;display:none}
    .code-input{text-align:center;font-size:28px;letter-spacing:4px;font-weight:700;text-transform:uppercase}
    .hint{background:#eff6ff;border:1px solid #bfdbfe;color:#1e40af;padding:8px 12px;border-radius:8px;font-size:12px;margin-top:16px;text-align:center}
    .mfa{display:none}
    .btn-ghost{background:#fff;color:#374151;border:1px solid #d1d5db}
    .btn-ghost:disabled{opacity:.5;cursor:not-allowed}
  </style>
</head>
<body>
<div class="card">
  <div class="logo">G<span>GID</span></div>
  <div class="subtitle">Authorize a device or CLI</div>

  <div class="error" id="err"></div>
  <div class="success" id="ok"></div>

  <!-- Login Form (shown if not authenticated) -->
  <div id="login-form">
    <div class="subtitle" style="margin-bottom:20px">Sign in first to approve this device</div>
    <div class="field">
      <label>Username</label>
      <input type="text" id="username" placeholder="admin" autocomplete="username">
    </div>
    <div class="field">
      <label>Password</label>
      <input type="password" id="password" placeholder="Your password" autocomplete="current-password">
    </div>
    <button class="btn btn-primary" id="login-btn" onclick="doLogin()">Sign In</button>
  </div>

  <!-- MFA Form -->
  <div id="mfa-form" style="display:none">
    <div class="field">
      <label>Authentication Code</label>
      <input type="text" id="mfa-code" placeholder="123456" maxlength="6" onkeyup="if(event.keyCode===13)doMfa()">
    </div>
    <button class="btn btn-primary" onclick="doMfa()">Verify</button>
  </div>

  <!-- Device Code Approval (shown after authentication) -->
  <div id="approve-form" style="display:none">
    <div class="hint">Enter the code displayed on your device or CLI</div>
    <div style="height:16px"></div>
    <div class="field">
      <label>Device Code</label>
      <input type="text" id="user-code" class="code-input" placeholder="XXXX-XXXX" maxlength="9" onkeyup="if(event.keyCode===13)doApprove()">
    </div>
    <button class="btn btn-primary" id="approve-btn" onclick="doApprove()">Authorize Device</button>
    <div style="height:8px"></div>
    <button class="btn btn-ghost" id="deny-btn" onclick="doDeny()">Deny</button>
  </div>
</div>

<script>
const T="__TENANT_ID__";
const params=new URLSearchParams(location.search);

function showErr(m){const e=document.getElementById("err");e.textContent=m;e.style.display="block";setTimeout(()=>e.style.display="none",5000)}
function showOk(m){const e=document.getElementById("ok");e.textContent=m;e.style.display="block"}

// The access token of the sign-in below; the approve and deny calls carry it.
let token="";

// Pre-fill code from URL param (verification_uri_complete)
if(params.get("user_code")){
  document.getElementById("user-code").value=params.get("user_code");
}

// Show login form by default.
document.getElementById("login-form").style.display="block";

function showApproveForm(){
  document.getElementById("login-form").style.display="none";
  document.getElementById("mfa-form").style.display="none";
  document.getElementById("approve-form").style.display="block";
}

async function doLogin(){
  const u=document.getElementById("username").value;
  const p=document.getElementById("password").value;
  if(!u||!p){showErr("Please enter username and password");return}
  const btn=document.getElementById("login-btn");
  btn.disabled=true;btn.textContent="Signing in...";
  try{
    const r=await fetch("/api/v1/auth/verify",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify({username:u,password:p})});
    const d=await r.json();
    if(!r.ok){showErr(d.error||d.detail||"Login failed");return}
    if(d.mfa_required){
      showErr("MFA required — use the admin console to log in.");
      return;
    }
    token=d.access_token;
    localStorage.setItem("ggid_access_token",d.access_token);
    showApproveForm();
  }catch(e){showErr("Network error — is the API running?")}
  finally{btn.disabled=false;btn.textContent="Sign In"}
}

async function doMfa(){
  const code=document.getElementById("mfa-code").value;
  try{
    const r=await fetch("/api/v1/auth/verify",{method:"POST",headers:{"Content-Type":"application/json","X-Tenant-ID":T},body:JSON.stringify({session_id:window._session,code:code})});
    const d=await r.json();
    if(!r.ok){showErr(d.error||d.detail||"Invalid code");return}
    token=d.access_token;
    localStorage.setItem("ggid_access_token",d.access_token);
    showApproveForm();
  }catch(e){showErr("Network error")}
}

// The approve and deny calls identify the user with the access token of the
// sign-in above; the gateway derives X-User-ID from it. This page used to
// name a user in a header and send no token at all, so the gateway answered
// 401 and no code could ever be approved here.
function messageOf(d,fallback){
  const e=d&&d.error;
  if(typeof e==="string")return e;
  if(e&&e.message)return e.message;
  return (d&&d.detail)||fallback;
}

async function decide(action){
  const code=document.getElementById("user-code").value.trim().toUpperCase();
  if(!code){showErr("Please enter the device code");return}
  if(!token){showErr("Sign in first");return}
  const approve=action==="approve";
  const btn=document.getElementById(approve?"approve-btn":"deny-btn");
  const label=btn.textContent;
  btn.disabled=true;btn.textContent="Working...";
  try{
    let r;
    if(approve){
      r=await fetch("/api/v1/oauth/device/approve",{
        method:"POST",
        headers:{"Content-Type":"application/x-www-form-urlencoded","Authorization":"Bearer "+token,"X-Tenant-ID":T},
        body:"user_code="+encodeURIComponent(code)
      });
    }else{
      r=await fetch("/api/v1/oauth/device/verify",{
        method:"POST",
        headers:{"Content-Type":"application/json","Authorization":"Bearer "+token,"X-Tenant-ID":T},
        body:JSON.stringify({user_code:code,action:"deny"})
      });
    }
    const d=await r.json();
    if(!r.ok){showErr(messageOf(d,approve?"Approval failed":"Deny failed"));return}
    // The token has done its job; do not leave it in storage.
    localStorage.removeItem("ggid_access_token");token="";
    showOk(approve?"Device authorized! You can close this page.":"Device request denied. You can close this page.");
    document.getElementById("approve-form").style.display="none";
  }catch(e){showErr("Network error")}
  finally{btn.disabled=false;btn.textContent=label}
}

function doApprove(){return decide("approve")}
function doDeny(){return decide("deny")}
</script>
</body>
</html>`
