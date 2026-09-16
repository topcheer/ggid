"use client";
import { useState, useEffect, useCallback } from "react";
import { authHeader } from "@/lib/auth-helpers";
import { DEFAULT_TENANT_ID } from "@/lib/api-config";
import {
  User, Shield, Smartphone, Loader2, AlertCircle, X, Check,
  Key, Lock, Mail, Phone, CheckCircle2, XCircle, Plus, Ban,
  RefreshCw, ChevronRight, Fingerprint, Globe, Eye, EyeOff,
} from "lucide-react";
import { useTranslations } from "@/lib/i18n";

type Tab = "profile" | "security" | "devices";

interface Device { id: string; name: string; os: string; lastSeen: string; trusted: boolean; }

export default function EnhancedProfilePage() {
  const t = useTranslations();
  const [tab, setTab] = useState<Tab>("profile");
  const [saving, setSaving] = useState(false);

  // Profile
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [phone, setPhone] = useState("");
  const [phoneVerified, setPhoneVerified] = useState(false);
  const [phoneVerifying, setPhoneVerifying] = useState(false);
  // (#795 R35) OTP send/verify failures were fully silent.
  const [phoneOtpError, setPhoneOtpError] = useState("");
  const [phoneOtp, setPhoneOtp] = useState("");
  const [phoneOtpSent, setPhoneOtpSent] = useState(false);
  const [profileLoaded, setProfileLoaded] = useState(false);
  const [passkeyCreds, setPasskeyCreds] = useState<any[]>([]);
  const [passkeyRegistering, setPasskeyRegistering] = useState(false);
  const [passkeyError, setPasskeyError] = useState("");
  const [passkeySuccess, setPasskeySuccess] = useState("");
  const [profileSaved, setProfileSaved] = useState(false);

  // Change password
  const [showChangePw, setShowChangePw] = useState(false);
  const [curPw, setCurPw] = useState("");
  const [newPw, setNewPw] = useState("");
  const [confirmPw, setConfirmPw] = useState("");
  const [showPw, setShowPw] = useState(false);
  const [pwScore, setPwScore] = useState(0);
  const [pwError, setPwError] = useState("");
  const [pwSuccess, setPwSuccess] = useState("");
  const [changingPw, setChangingPw] = useState(false);

  // Security
  const [mfaMethods, setMfaMethods] = useState<{ type: string; name: string; enabled: boolean }[]>([]);
  const [linkedAccounts, setLinkedAccounts] = useState<{ provider: string; email: string; connected: boolean }[]>([]);
  const [devices, setDevices] = useState<Device[]>([]);
  const [loadingProfile, setLoadingProfile] = useState(true);

  // MFA wizard state
  const [mfaSetup, setMfaSetup] = useState<"idle" | "qr" | "backup">("idle");
  const [deviceId, setDeviceId] = useState("");
  const [qrCodeUrl, setQrCodeUrl] = useState("");
  const [mfaSecret, setMfaSecret] = useState("");
  const [totpCode, setTotpCode] = useState("");
  const [verifying, setVerifying] = useState(false);
  const [backupCodes, setBackupCodes] = useState<string[]>([]);

  const setupTotp = async () => {
    setMfaSetup("qr"); setTotpCode("");
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/mfa/setup`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ method: "totp" }),
      });
      if (res.ok) {
        const d = await res.json();
        const rawUri = d.qr_code_uri || d.qr_code_url || d.qr_url || "";
        // If it's an otpauth:// URI, generate QR via API and extract secret
        let extractedSecret = d.secret || "";
        if (!extractedSecret && rawUri) {
          const m = rawUri.match(/secret=([^&]+)/);
          if (m) extractedSecret = decodeURIComponent(m[1]);
        }
        const qrImg = rawUri.startsWith("data:") ? rawUri
          : rawUri.startsWith("otpauth:") ? `https://api.qrserver.com/v1/create-qr-code/?size=200x200&data=${encodeURIComponent(rawUri)}`
          : rawUri;
        setQrCodeUrl(qrImg);
        setMfaSecret(extractedSecret || d.otpauth_secret || "");
        setDeviceId(d.device_id || "");
      }
    } catch { /* show error */ }
  };

  const verifyTotp = async () => {
    setVerifying(true);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/mfa/verify`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ device_id: deviceId, code: totpCode }),
      });
      if (res.ok) { const d = await res.json(); setBackupCodes(d.backup_codes || []); setMfaSetup("backup"); setMfaMethods(prev => [...prev, { type: "totp", name: "Authenticator App", enabled: true }]); }
    } catch { /* error */ }
    setVerifying(false);
  };

  const disableMfa = async (type: string) => {
    if (!confirm(`Remove ${type} MFA method?`)) return;
    try {
      await fetch(`${API_BASE}/api/v1/auth/mfa/disable`, { method: "POST", headers: { "Content-Type": "application/json", ...authHeader() }, body: JSON.stringify({ method: type }) });
      setMfaMethods(prev => prev.filter((m: any) => m.type !== type));
    } catch { /* error */ }
  };

  const unlinkAccount = async (provider: string) => {
    if (!confirm(`Unlink ${provider}?`)) return;
    try {
      // (#666 R56) server contract is exact path + ?provider= query param
      // (missing_handlers.go:308); the old /account-linking/{provider} path
      // segment 404'd and the res.ok-blind removal made unlink a silent
      // no-op that "revived" on refresh.
      const res = await fetch(`${API_BASE}/api/v1/auth/account-linking?provider=${encodeURIComponent(provider.toLowerCase())}`, { method: "DELETE", headers: { ...authHeader() } });
      if (!res.ok) {
        alert(`Failed to unlink ${provider}: HTTP ${res.status}`);
        return;
      }
      setLinkedAccounts(prev => prev.filter(a => a.provider !== provider));
    } catch (e) {
      alert(`Failed to unlink ${provider}`);
    }
  }

  const API_BASE = process.env.NEXT_PUBLIC_API_URL || "";

  // Fetch real profile data
  useEffect(() => {
    const loadProfile = async () => {
      setLoadingProfile(true);
      try {
        // Fetch MFA status
        const mfaRes = await fetch(`${API_BASE}/api/v1/auth/mfa/status`, { headers: { ...authHeader() } });
        if (mfaRes.ok) {
          const mfaData = await mfaRes.json();
          const mf = mfaData.methods || mfaData.factors || [];
          setMfaMethods(Array.isArray(mf) ? mf : []);
        }
      } catch { /* empty state */ }

      try {
        // Fetch linked accounts
        const linkRes = await fetch(`${API_BASE}/api/v1/auth/account-linking`, { headers: { ...authHeader() } });
        if (linkRes.ok) {
          const linkData = await linkRes.json();
          const la = linkData.accounts || linkData || [];
          setLinkedAccounts(Array.isArray(la) ? la : []);
        }
      } catch { /* empty state */ }

      try {
        // Fetch sessions as device proxy
        const sessRes = await fetch(`${API_BASE}/api/v1/auth/sessions`, { headers: { ...authHeader() } });
        if (sessRes.ok) {
          const sessData = await sessRes.json();
          const sessions = sessData.sessions || sessData || [];
          if (!Array.isArray(sessions)) { setDevices([]); return; }
          setDevices(sessions.map((s: Record<string, string>) => ({
            id: s.session_id || s.id,
            name: s.device || s.user_agent?.split(' ').pop() || 'Unknown Device',
            os: s.user_agent || 'Unknown',
            lastSeen: s.last_active || s.created_at || new Date().toISOString(),
            trusted: String(s.trusted) === "true",
          })));
        }
      } catch { /* empty state */ }

      // Load profile from /users/me or JWT
      try {
        const meRes = await fetch(`${API_BASE}/api/v1/users/me`, {
          headers: {
            ...authHeader(),
            "X-Tenant-ID": localStorage.getItem("ggid_tenant_id") || DEFAULT_TENANT_ID,
          },
        });
        if (meRes.ok) {
          const me = await meRes.json();
          setName(me.display_name || me.name || me.username || "");
          setEmail(me.email || "");
          setPhone(me.phone || "");
          setPhoneVerified(me.phone_verified || false);
        }
      } catch {
        // Fallback: read from JWT payload
        try {
          const token = localStorage.getItem("ggid_access_token") || "";
          if (token) {
            const payload = JSON.parse(atob(token.split(".")[1]));
            setName(payload.name || payload.username || "");
            setEmail(payload.email || "");
          }
        } catch {}
      }
      setProfileLoaded(true);

      setLoadingProfile(false);
    };
    loadProfile();
    loadPasskeys();
  }, []);

  const loadPasskeys = async () => {
    try {
      const resp = await fetch(`${API_BASE}/api/v1/auth/webauthn/credentials`, {
        headers: authHeader(),
      });
      if (resp.ok) {
        const data = await resp.json();
        setPasskeyCreds(data.credentials || data.data || (Array.isArray(data) ? data : []));
      }
    } catch {}
  };

  const registerPasskey = async () => {
    setPasskeyRegistering(true); setPasskeyError(""); setPasskeySuccess("");
    try {
      const beginResp = await fetch(`${API_BASE}/api/v1/auth/webauthn/register/begin`, {
        method: "POST", headers: { "Content-Type": "application/json", ...authHeader() }, body: "{}",
      });
      if (!beginResp.ok) { const e = await beginResp.json().catch(()=>({})); throw new Error(e.error?.message || e.error || "Failed to start registration"); }
      const options = await beginResp.json();
      // Response can be {publicKey: {...}} or flat
      const pk = options.publicKey || options.response || options;

      // Decode base64url fields to Uint8Array
      const b64urlToBuf = (s: string): Uint8Array => {
        const raw = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
        const arr = new Uint8Array(raw.length);
        for (let i = 0; i < raw.length; i++) arr[i] = raw.charCodeAt(i);
        return arr;
      };
      pk.challenge = b64urlToBuf(pk.challenge);
      if (pk.user?.id) pk.user.id = b64urlToBuf(pk.user.id);
      if (pk.excludeCredentials) {
        pk.excludeCredentials = pk.excludeCredentials.map((c: any) => ({ ...c, id: b64urlToBuf(c.id) }));
      }

      const cred = await navigator.credentials.create({ publicKey: pk });
      if (!cred) throw new Error("No credential returned");

      const pkc = cred as PublicKeyCredential;
      const attResp = pkc.response as AuthenticatorAttestationResponse;

      // Safe base64 encoder — no spread operator (avoids stack overflow on large buffers)
      const bufToB64url = (buf: ArrayBuffer): string => {
        const bytes = new Uint8Array(buf);
        let binary = "";
        const chunk = 8192;
        for (let i = 0; i < bytes.length; i += chunk) {
          binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
        }
        return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
      };

      const payload = {
        id: pkc.id,
        rawId: bufToB64url(pkc.rawId),
        type: pkc.type,
        response: {
          attestationObject: bufToB64url(attResp.attestationObject),
          clientDataJSON: bufToB64url(attResp.clientDataJSON),
        },
      };

      const finishResp = await fetch(`${API_BASE}/api/v1/auth/webauthn/register/finish`, {
        method: "POST", headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify(payload),
      });
      if (!finishResp.ok) { const e = await finishResp.json().catch(()=>({})); throw new Error(e.error?.message || e.error || "Failed to finish registration"); }
      setPasskeySuccess("Passkey registered! You can now use it to log in.");
      loadPasskeys();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      setPasskeyError(msg.includes("cancelled") || msg.includes("aborted") ? "Registration cancelled." : msg);
    } finally { setPasskeyRegistering(false); }
  };

  const removePasskey = async (id: string) => {
    if (!confirm("Remove this passkey?")) return;
    setPasskeySuccess("");
    try {
      // (#795 R35) fetch does not throw on 4xx/5xx - without the res.ok
      // check a failed DELETE still showed the "Passkey removed." success
      // toast while the credential stayed alive.
      const res = await fetch(`${API_BASE}/api/v1/auth/webauthn/credentials/${id}`, { method: "DELETE", headers: authHeader() });
      if (!res.ok) {
        setPasskeyError(res.status === 404 ? "Passkey not found." : `Failed to remove passkey (HTTP ${res.status}).`);
        return;
      }
      setPasskeyError("");
      setPasskeySuccess("Passkey removed."); loadPasskeys();
    } catch { setPasskeyError("Failed to remove passkey."); }
  };

  const saveProfile = async () => {
    setSaving(true);
    setPwError("");
    try {
      const res = await fetch(`${API_BASE}/api/v1/users/me`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ display_name: name, phone }),
      });
      if (res.ok) {
        setProfileSaved(true);
        setTimeout(() => setProfileSaved(false), 3000);
      } else {
        // (#795 R35) silent failure: spinner stopped with no feedback and
        // the user believed the profile was saved.
        setPwError(`Failed to save profile (HTTP ${res.status}).`);
      }
    } catch {
      setPwError("Failed to save profile - network error.");
    }
    setSaving(false);
  };

  const sendPhoneOtp = async () => {
    if (!phone) return;
    setPhoneVerifying(true);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/sms-otp/send`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ phone }),
      });
      if (res.ok) {
        setPhoneOtpSent(true);
        setPhoneOtpError("");
      } else {
        setPhoneOtpError(`Failed to send verification code (HTTP ${res.status}).`);
      }
    } catch {
      setPhoneOtpError("Failed to send verification code - network error.");
    }
    setPhoneVerifying(false);
  };

  const verifyPhoneOtp = async () => {
    if (!phoneOtp) return;
    setPhoneVerifying(true);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/sms-otp/verify`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ phone, code: phoneOtp }),
      });
      if (res.ok) {
        setPhoneVerified(true);
        setPhoneOtpSent(false);
        setPhoneOtp("");
        setPhoneOtpError("");
      } else {
        // (#795 R35) wrong OTP used to fail with zero feedback - the user
        // resubmitted blind.
        setPhoneOtpError(res.status === 400 ? "Incorrect code - check and retry." : `Verification failed (HTTP ${res.status}).`);
      }
    } catch {
      setPhoneOtpError("Verification failed - network error.");
    }
    setPhoneVerifying(false);
  };

  const checkPwStrength = (pw: string) => {
    if (pw.length === 0) { setPwScore(0); return; }
    let score = pw.length < 8 ? 1 : 2;
    if (/[A-Z]/.test(pw)) score++;
    if (/[0-9]/.test(pw)) score++;
    if (/[^A-Za-z0-9]/.test(pw)) score++;
    setPwScore(Math.min(score, 5));
  };

  const handleChangePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    setPwError(""); setPwSuccess("");
    if (newPw.length < 12) { setPwError("New password must be at least 12 characters"); return; }
    if (newPw !== confirmPw) { setPwError("Passwords do not match"); return; }
    if (newPw === curPw) { setPwError("New password must be different"); return; }
    setChangingPw(true);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/change-password`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ current_password: curPw, new_password: newPw }),
      });
      if (res.ok) {
        setPwSuccess("Password changed successfully.");
        setCurPw(""); setNewPw(""); setConfirmPw("");
        setShowChangePw(false);
        setTimeout(() => setPwSuccess(""), 5000);
      } else {
        const d = await res.json().catch(() => ({}));
        setPwError(d.error?.message || d.error || "Failed to change password");
      }
    } catch {
      setPwError("Network error — please try again");
    }
    setChangingPw(false);
  };

  const card = "rounded-xl border border-gray-200 bg-white p-5 shadow-sm dark:border-gray-700 dark:bg-gray-800";


  const revokeDevice = async (id: string) => {
    try {
      await fetch(`${API_BASE}/api/v1/auth/sessions/${id}`, {
        method: "DELETE",
        headers: { ...authHeader() },
      });
    } catch { /* ignore — still update local state */ }
    setDevices(prev => prev.filter(d => d.id !== id));
  };

  return (
    <div className="space-y-6">
      <div><h1 className="flex items-center gap-2 text-2xl font-bold text-gray-900 dark:text-white"><User className="h-6 w-6 text-blue-500" /> {t("profile.title")}</h1><p className="mt-1 text-sm text-gray-500 dark:text-gray-400">{t("profile.subtitle")}</p></div>

      <div className="flex gap-1 border-b border-gray-200 dark:border-gray-700 overflow-x-auto">
        {([["profile", t("profile.profile"), User], ["security", t("profile.security"), Shield], ["devices", `${t("profile.devices")} (${devices.length})`, Smartphone]] as const).map(([id, label, Icon]) => (
          <button key={id} onClick={() => setTab(id as Tab)} aria-pressed={tab === id} className={`flex items-center gap-1.5 border-b-2 px-4 py-2 text-sm font-medium transition whitespace-nowrap ${tab === id ? "border-blue-600 text-blue-600 dark:text-blue-400" : "border-transparent text-gray-500 hover:text-gray-700 dark:hover:text-gray-300"} focus:outline-none focus:ring-2 focus:ring-blue-500}`}><Icon className="h-4 w-4" /> {label}</button>
        ))}
      </div>

      {/* PROFILE */}
      {tab === "profile" && (
        <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
          <div className={card}>
            <h3 className="mb-4 text-sm font-semibold uppercase text-gray-400">{t("profile.personalInfo")}</h3>
            <div className="space-y-3">
              <div><label className="text-sm font-medium">{t("profile.fullName")}</label><input type="text" aria-label="Full name" value={name} onChange={e => setName(e.target.value)} placeholder={!profileLoaded ? "Loading..." : "Enter your name"} className="mt-1 w-full rounded-lg border dark:border-gray-700 dark:bg-gray-900 px-3 py-2 text-sm disabled:opacity-50" disabled={!profileLoaded} /></div>
              <div><label className="text-sm font-medium">{t("profile.email")}</label><div className="mt-1 flex gap-2"><div className="relative flex-1"><Mail className="absolute left-3 top-2.5 h-4 w-4 text-gray-400" /><input type="email" aria-label="Email address" value={email} onChange={e => setEmail(e.target.value)} placeholder={!profileLoaded ? "Loading..." : "you@example.com"} className="w-full rounded-lg border dark:border-gray-700 dark:bg-gray-900 pl-9 pr-3 py-2 text-sm disabled:opacity-50" disabled={!profileLoaded} /></div>{email && <span className="flex items-center gap-1 px-2 py-1 rounded text-xs bg-green-100 dark:bg-green-900/30 text-green-600"><CheckCircle2 className="h-3 w-3" /> {t("profile.verified")}</span>}</div></div>
              <div><label className="text-sm font-medium">{t("profile.phone")}</label><div className="mt-1 flex gap-2"><div className="relative flex-1"><Phone className="absolute left-3 top-2.5 h-4 w-4 text-gray-400" /><input type="tel" aria-label="Phone number" value={phone} onChange={e => setPhone(e.target.value)} className="w-full rounded-lg border dark:border-gray-700 dark:bg-gray-900 pl-9 pr-3 py-2 text-sm" /></div>{phoneVerified ? <span className="flex items-center gap-1 px-2 py-1 rounded text-xs bg-green-100 dark:bg-green-900/30 text-green-600"><CheckCircle2 className="h-3 w-3" /> {t("profile.verified")}</span> : phoneOtpSent ? <div className="flex gap-1"><input type="text" maxLength={6} value={phoneOtp} onChange={e => setPhoneOtp(e.target.value)} placeholder="6-digit code" className="w-24 rounded border dark:border-gray-700 dark:bg-gray-900 px-2 py-1 text-xs" /><button onClick={verifyPhoneOtp} disabled={phoneVerifying || phoneOtp.length !== 6} className="px-2 py-1 rounded text-xs bg-green-600 text-white disabled:opacity-50">{phoneVerifying ? "..." : "Verify"}</button></div> : <button onClick={sendPhoneOtp} disabled={phoneVerifying || !phone} className="px-2 py-1 rounded text-xs bg-blue-600 text-white disabled:opacity-50">{phoneVerifying ? "..." : t("profile.verify")}</button>}</div>{phoneOtpError && <p className="mt-1 text-xs text-red-600 dark:text-red-400">{phoneOtpError}</p>}</div>
              {profileSaved && <span className="flex items-center gap-1 text-xs text-green-600"><Check className="h-3 w-3" /> Saved</span>}
              <button onClick={saveProfile} disabled={saving || !profileLoaded} className="flex items-center gap-2 rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50 focus:outline-none focus:ring-2 focus:ring-blue-500">{saving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Check className="h-4 w-4" />} {t("profile.save")}</button>
            </div>
          </div>
          <div className={card}>
            <h3 className="mb-4 text-sm font-semibold uppercase text-gray-400">{t("profile.avatar")}</h3>
            <div className="flex items-center gap-4"><div className="flex h-20 w-20 items-center justify-center rounded-full bg-blue-100 dark:bg-blue-900/30"><span className="text-2xl font-bold text-blue-600">{name.charAt(0)}</span></div><button className="rounded-lg border border-gray-300 px-3 py-1.5 text-sm dark:border-gray-700">{t("profile.uploadPhoto")}</button></div>
          </div>
        </div>
      )}

      {/* SECURITY */}
      {tab === "security" && (
        <div className="space-y-6">
          <div className={card}>
            <h3 className="mb-3 flex items-center gap-2 text-sm font-semibold uppercase text-gray-400"><Lock className="h-4 w-4" /> {t("profile.password")}</h3>
            {pwSuccess && <div className="mb-3 flex items-center gap-2 rounded-lg border border-green-200 bg-green-50 px-3 py-2 text-sm text-green-700 dark:border-green-800 dark:bg-green-950"><Check className="h-4 w-4" /> {pwSuccess}</div>}
            {pwError && <div className="mb-3 flex items-center gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-800 dark:bg-red-950"><AlertCircle className="h-4 w-4" /> {pwError}</div>}
            {showChangePw ? (
              <form onSubmit={handleChangePassword} className="space-y-3">
                <div>
                  <label className="text-xs font-medium text-gray-500">Current Password</label>
                  <input type={showPw ? "text" : "password"} aria-label="Current password" value={curPw} onChange={(e) => setCurPw(e.target.value)} required className="mt-1 w-full rounded-lg border border-gray-300 dark:border-gray-700 dark:bg-gray-900 px-3 py-2 text-sm" placeholder="••••••••" />
                </div>
                <div>
                  <label className="text-xs font-medium text-gray-500">New Password</label>
                  <div className="relative">
                    <input type={showPw ? "text" : "password"} aria-label="New password" value={newPw} onChange={(e) => { setNewPw(e.target.value); checkPwStrength(e.target.value); }} required className="mt-1 w-full rounded-lg border border-gray-300 dark:border-gray-700 dark:bg-gray-900 px-3 py-2 pr-9 text-sm" placeholder="At least 12 characters" />
                    <button type="button" onClick={() => setShowPw(!showPw)} className="absolute right-3 top-3 text-gray-400">{showPw ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}</button>
                  </div>
                  {pwScore > 0 && (
                    <div className="mt-1 flex gap-1">
                      {[1,2,3,4,5].map(n => <div key={n} className={`h-1 flex-1 rounded-full ${n <= pwScore ? (pwScore <= 2 ? "bg-red-500" : pwScore <= 3 ? "bg-amber-500" : "bg-green-500") : "bg-gray-200 dark:bg-gray-700"}`} />)}
                    </div>
                  )}
                </div>
                <div>
                  <label className="text-xs font-medium text-gray-500">Confirm New Password</label>
                  <input type={showPw ? "text" : "password"} aria-label="Confirm new password" value={confirmPw} onChange={(e) => setConfirmPw(e.target.value)} required className="mt-1 w-full rounded-lg border border-gray-300 dark:border-gray-700 dark:bg-gray-900 px-3 py-2 text-sm" placeholder="••••••••" />
                </div>
                <div className="flex gap-2">
                  <button type="submit" disabled={changingPw} className="rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50 focus:outline-none focus:ring-2 focus:ring-blue-500">{changingPw ? <Loader2 className="h-4 w-4 animate-spin" /> : "Change Password"}</button>
                  <button type="button" onClick={() => { setShowChangePw(false); setCurPw(""); setNewPw(""); setConfirmPw(""); setPwError(""); }} className="rounded-lg border border-gray-300 dark:border-gray-700 px-4 py-2 text-sm">Cancel</button>
                </div>
              </form>
            ) : (
              <button onClick={() => setShowChangePw(true)} className="rounded-lg border border-gray-300 px-4 py-2 text-sm dark:border-gray-700">{t("profile.changePassword")}</button>
            )}
          </div>
          <div className={card}>
            <h3 className="mb-3 flex items-center gap-2 text-sm font-semibold uppercase text-gray-400"><Key className="h-4 w-4" /> {t("profile.mfaMethods")}</h3>

            {/* MFA Setup Wizard */}
            {mfaSetup === "qr" && (
              <div className="mb-4 rounded-lg border border-blue-200 dark:border-blue-900 bg-blue-50 dark:bg-blue-950/20 p-4">
                <h4 className="text-sm font-medium mb-2">Scan QR Code</h4>
                {qrCodeUrl ? (
                  <img src={qrCodeUrl} alt="MFA QR Code" className="w-48 h-48 mx-auto rounded-lg" />
                ) : (
                  <div className="w-48 h-48 mx-auto flex items-center justify-center text-gray-400"><Loader2 className="w-8 h-8 animate-spin" /></div>
                )}
                {mfaSecret && (
                  <div className="mt-2 rounded-lg bg-gray-100 dark:bg-gray-800 p-3 text-center">
                    <p className="text-xs text-gray-500 mb-1">Or enter this key manually:</p>
                    <code className="font-mono text-sm text-gray-900 dark:text-gray-100 select-all break-all">{mfaSecret}</code>
                    <button
                      onClick={() => { navigator.clipboard.writeText(mfaSecret); }}
                      className="ml-2 text-xs text-blue-600 hover:underline focus:outline-none focus:ring-2 focus:ring-blue-500"
                    >Copy</button>
                  </div>
                )}
                <div className="mt-3">
                  <input type="text" aria-label="TOTP verification code" maxLength={6} value={totpCode} onChange={(e) => setTotpCode(e.target.value)} placeholder="Enter 6-digit code" className="w-full px-3 py-2 rounded-lg border border-gray-300 dark:border-gray-700 text-center text-lg font-mono tracking-widest" />
                </div>
                <div className="mt-2 flex gap-2">
                  <button onClick={verifyTotp} disabled={totpCode.length !== 6 || verifying} className="flex-1 rounded-lg bg-blue-600 px-3 py-1.5 text-sm font-medium text-white disabled:opacity-50">
                    {verifying ? <Loader2 className="w-4 h-4 animate-spin" /> : "Verify"}
                  </button>
                  <button onClick={() => { setMfaSetup("idle"); setQrCodeUrl(""); setTotpCode(""); }} className="rounded-lg border border-gray-300 px-3 py-1.5 text-sm">Cancel</button>
                </div>
              </div>
            )}

            {mfaSetup === "backup" && (
              <div className="mb-4 rounded-lg border border-green-200 dark:border-green-900 bg-green-50 dark:bg-green-950/20 p-4">
                <h4 className="text-sm font-medium mb-2">Save Your Backup Codes</h4>
                <div className="grid grid-cols-2 gap-1 font-mono text-sm">
                  {backupCodes.map((code: string, i: any) => <div key={i} className="px-2 py-1 rounded bg-white dark:bg-gray-800">{code}</div>)}
                </div>
                <p className="text-xs text-gray-500 mt-2">Store these safely — each can be used once.</p>
                <button onClick={() => setMfaSetup("idle")} className="mt-2 rounded-lg bg-green-600 px-3 py-1.5 text-sm font-medium text-white">I've Saved Them</button>
              </div>
            )}

            {/* Existing MFA methods */}
            <div className="space-y-2">
              {mfaMethods.length === 0 && mfaSetup === "idle" && (
                <p className="text-sm text-gray-400 py-2">No MFA methods enrolled. Enable TOTP to secure your account.</p>
              )}
              {mfaMethods.map((m: any, i: any) => (
                <div key={i} className="flex items-center justify-between rounded-lg border p-3 dark:border-gray-700">
                  <div className="flex items-center gap-3">{m.type === "webauthn" ? <Fingerprint className="h-5 w-5 text-green-500" /> : m.type === "totp" ? <Smartphone className="h-5 w-5 text-blue-500" /> : <Phone className="h-5 w-5 text-gray-400" />}<div><span className="text-sm font-medium">{m.name}</span><p className="text-xs text-gray-400">{m.type}</p></div></div>
                  <button onClick={() => disableMfa(m.type)} className="rounded-lg border border-red-300 px-2 py-1 text-xs text-red-600 hover:bg-red-50 dark:hover:bg-red-950 focus:outline-none focus:ring-2 focus:ring-blue-500">Disable</button>
                </div>
              ))}
              {mfaSetup === "idle" && (
                <button onClick={setupTotp} className="mt-2 flex items-center gap-1 rounded-lg bg-blue-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-blue-700 focus:outline-none focus:ring-2 focus:ring-blue-500">
                  <Plus className="h-3 w-3" /> Enable TOTP
                </button>
              )}
            </div>
          </div>

          {/* Passkey Registration */}
          <div className={card}>
            <h3 className="mb-3 flex items-center gap-2 text-sm font-semibold uppercase text-gray-400"><Fingerprint className="h-4 w-4" /> Passkeys</h3>
            <p className="mb-3 text-xs text-gray-500">Register a passkey for passwordless login. Passkeys are more secure than passwords.</p>
            {passkeyError && <div className="mb-3 flex items-center gap-2 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-800 dark:bg-red-950"><AlertCircle className="h-4 w-4" /> {passkeyError}</div>}
            {passkeySuccess && <div className="mb-3 flex items-center gap-2 rounded-lg border border-green-200 bg-green-50 px-3 py-2 text-sm text-green-700 dark:border-green-800 dark:bg-green-950"><CheckCircle2 className="h-4 w-4" /> {passkeySuccess}</div>}
            <div className="space-y-2">
              {passkeyCreds.length === 0 && <p className="text-sm text-gray-400 py-2">No passkeys registered.</p>}
              {passkeyCreds.map((c: any) => (
                <div key={c.id} className="flex items-center justify-between rounded-lg border p-3 dark:border-gray-700">
                  <div className="flex items-center gap-3"><Fingerprint className="h-5 w-5 text-green-500" /><div><span className="text-sm font-medium">{c.name || c.device_name || `Passkey ${String(c.id).slice(0,8)}`}</span><p className="text-xs text-gray-400">{c.platform || "Unknown"}{c.created_at ? ` · ${new Date(c.created_at).toLocaleDateString()}` : ""}</p></div></div>
                  <button onClick={() => removePasskey(c.id)} className="rounded-lg border border-red-300 px-2 py-1 text-xs text-red-600 hover:bg-red-50 dark:hover:bg-red-950">Remove</button>
                </div>
              ))}
            </div>
            <button onClick={registerPasskey} disabled={passkeyRegistering} className="mt-3 flex items-center gap-1 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50 focus:outline-none focus:ring-2 focus:ring-indigo-500">
              {passkeyRegistering ? <Loader2 className="h-3 w-3 animate-spin" /> : <Plus className="h-3 w-3" />} Add Passkey
            </button>
          </div>

          {/* Social Accounts */}
          <div className={card}>
            <h3 className="mb-3 flex items-center gap-2 text-sm font-semibold uppercase text-gray-400"><Globe className="h-4 w-4" /> {t("profile.linkedAccounts")}</h3>
            <div className="space-y-2">
              {linkedAccounts.length === 0 && <p className="text-sm text-gray-400 py-2">No linked social accounts.</p>}
              {linkedAccounts.map((acc: any, i: any) => (
                <div key={i} className="flex items-center justify-between rounded-lg border p-3 dark:border-gray-700">
                  <div className="flex items-center gap-3"><Globe className="h-5 w-5 text-gray-400" /><div><span className="text-sm font-medium">{acc.provider}</span>{acc.email && <p className="text-xs text-gray-400">{acc.email}</p>}</div></div>
                  {acc.connected ? (
                    <button onClick={() => unlinkAccount(acc.provider)} className="rounded-lg border border-red-300 px-2 py-1 text-xs text-red-600 hover:bg-red-50 dark:hover:bg-red-950 focus:outline-none focus:ring-2 focus:ring-blue-500">Unlink</button>
                  ) : (
                    <a href={`${API_BASE}/api/v1/auth/social/${acc.provider.toLowerCase()}/connect`} className="rounded-lg border border-gray-300 px-3 py-1 text-xs dark:border-gray-700 hover:bg-gray-50 dark:hover:bg-gray-800 focus:outline-none focus:ring-2 focus:ring-blue-500">Connect</a>
                  )}
                </div>
              ))}
              {/* Always-available providers */}
              {["Google", "GitHub"].filter(p => !linkedAccounts.some(a => a.provider === p)).map(provider => (
                <div key={provider} className="flex items-center justify-between rounded-lg border p-3 dark:border-gray-700">
                  <div className="flex items-center gap-3"><Globe className="h-5 w-5 text-gray-400" /><span className="text-sm font-medium">{provider}</span></div>
                  <a href={`${API_BASE}/api/v1/auth/social/${provider.toLowerCase()}/connect`} className="rounded-lg border border-gray-300 px-3 py-1 text-xs dark:border-gray-700 hover:bg-gray-50 focus:outline-none focus:ring-2 focus:ring-blue-500">Connect</a>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}

      {/* DEVICES */}
      {tab === "devices" && (
        <div className="space-y-2">
          {devices.map(d => (
            <div key={d.id} className={`${card} flex items-center justify-between !p-3`}>
              <div className="flex items-center gap-3"><div className="flex h-9 w-9 items-center justify-center rounded-lg bg-gray-100 dark:bg-gray-700"><Smartphone className="h-4 w-4 text-gray-500" /></div><div><div className="flex items-center gap-2"><span className="text-sm font-medium">{d.name}</span>{d.trusted && <span className="px-1.5 py-0.5 rounded text-xs bg-green-100 dark:bg-green-900/30 text-green-600">{t("profile.trusted")}</span>}</div><p className="text-xs text-gray-400">{d.os} · {t("profile.lastSeen")} {new Date(d.lastSeen).toLocaleDateString()}</p></div></div>
              <button onClick={() => revokeDevice(d.id)} aria-label={"Revoke " + d.name} className="rounded p-1.5 text-red-400 hover:bg-red-50 dark:hover:bg-red-900/20 focus:outline-none focus:ring-2 focus:ring-blue-500"><Ban className="h-3.5 w-3.5" /></button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
