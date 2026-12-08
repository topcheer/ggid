"use client";
import { useState, useEffect, useCallback, useMemo } from "react";
import {
  KeyRound, Plus, Pencil, Trash2, Loader2, CheckCircle2, AlertCircle,
  Shield, ShieldCheck, Eye, EyeOff, Users, Building2, Fingerprint, Globe,
} from "lucide-react";
import { useTranslations } from "@/lib/i18n";
import { usePageTitle } from "@/lib/usePageTitle";
import { authHeader } from "@/lib/auth-helpers";
import { API_BASE_URL } from "@/lib/api-config";
import SocialQuickSetup, { SOCIAL_SLUGS } from "./quick-setup";

const API_BASE = API_BASE_URL;
const TENANT_ID = typeof window !== "undefined" ? localStorage.getItem("ggid_tenant_id") || "" : "";

// Sentinel the identity service understands: "keep the stored secret, the
// console never saw it and is not replacing it".
const KEEP_SECRET = "__GGID_KEEP__";

// Keys sealed at rest by the identity service (idpconfig.secretKeys). The API
// never returns them; the console only learns their names via secrets_stored.
const SECRET_KEYS = ["client_secret", "private_key", "sp_private_key", "bind_password", "password", "secret"];

type IdPType = "oidc" | "saml" | "ldap";

interface IdPConfig {
  id: string;
  tenant_id?: string;
  idp_type: IdPType;
  name: string;
  enabled: boolean;
  config_json: Record<string, unknown>;
  has_secrets?: boolean;
  secrets_stored?: string[];
  created_at?: string;
  updated_at?: string;
}

interface FieldSpec {
  key: string;
  label: string;
  type?: "text" | "password" | "textarea" | "bool";
  placeholder?: string;
  hint?: string;
}

// Per-protocol field layout. Fields whose key is in SECRET_KEYS are rendered as
// password inputs and handled by the keep/replace logic in buildConfigJSON.
const FIELDS: Record<IdPType, FieldSpec[]> = {
  oidc: [
    { key: "issuer_url", label: "Issuer URL", placeholder: "https://accounts.google.com" },
    { key: "authorization_endpoint", label: "Authorization Endpoint", placeholder: "https://.../authorize" },
    { key: "token_endpoint", label: "Token Endpoint", placeholder: "https://.../token" },
    { key: "userinfo_endpoint", label: "Userinfo Endpoint", placeholder: "https://.../userinfo" },
    { key: "jwks_uri", label: "JWKS URI", placeholder: "https://.../.well-known/jwks.json" },
    { key: "client_id", label: "Client ID" },
    { key: "client_secret", label: "Client Secret", type: "password" },
    { key: "scopes", label: "Scopes", placeholder: "openid profile email" },
  ],
  saml: [
    { key: "entity_id", label: "Entity ID", placeholder: "https://idp.example.com/saml" },
    { key: "sso_url", label: "SSO URL", placeholder: "https://idp.example.com/sso" },
    { key: "slo_url", label: "SLO URL", placeholder: "https://idp.example.com/slo" },
    { key: "x509_certificate", label: "X.509 Certificate (PEM)", type: "textarea", hint: "Public IdP signing certificate" },
    { key: "certificate_fingerprint_sha256", label: "Certificate Fingerprint SHA256" },
    { key: "private_key", label: "Private Key (PEM)", type: "textarea", hint: "Sealed at rest" },
    { key: "sp_private_key", label: "SP Private Key (PEM)", type: "textarea", hint: "Sealed at rest" },
  ],
  ldap: [
    { key: "ldap_url", label: "LDAP URL", placeholder: "ldap://ldap.example.com:389" },
    { key: "bind_dn", label: "Bind DN", placeholder: "cn=svc-ggid,ou=services,dc=example,dc=com" },
    { key: "bind_password", label: "Bind Password", type: "password" },
    { key: "base_dn", label: "Base DN", placeholder: "dc=example,dc=com" },
    { key: "user_filter", label: "User Filter", placeholder: "(uid={username})" },
    { key: "use_start_tls", label: "Use StartTLS", type: "bool" },
  ],
};

const TYPE_LABEL: Record<IdPType, string> = { oidc: "OIDC", saml: "SAML", ldap: "LDAP" };
const TYPE_STYLE: Record<IdPType, string> = {
  oidc: "bg-cyan-100 text-cyan-800 dark:bg-cyan-900/40 dark:text-cyan-300",
  saml: "bg-purple-100 text-purple-800 dark:bg-purple-900/40 dark:text-purple-300",
  ldap: "bg-orange-100 text-orange-800 dark:bg-orange-900/40 dark:text-orange-300",
};

function isSecretField(key: string): boolean {
  return SECRET_KEYS.includes(key);
}
const isSecret = isSecretField;

const inputCls =
  "w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-800 px-3 py-2 text-sm text-gray-900 dark:text-gray-100 placeholder:text-gray-400 focus:outline-none focus:ring-2 focus:ring-blue-500";

export default function SocialLoginPage() {
  usePageTitle("Social Login");
  const t = useTranslations();

  const [configs, setConfigs] = useState<IdPConfig[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [success, setSuccess] = useState("");

  // Editor state — null means the list view.
  const [editing, setEditing] = useState<IdPConfig | null>(null);
  const [newType, setNewType] = useState<IdPType | null>(null);
  const [formName, setFormName] = useState("");
  const [formEnabled, setFormEnabled] = useState(true);
  const [formValues, setFormValues] = useState<Record<string, string>>({});
  const [storedSecrets, setStoredSecrets] = useState<string[]>([]);
  const [showSecrets, setShowSecrets] = useState<Record<string, boolean>>({});

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await fetch(`${API_BASE}/api/v1/tenants/${TENANT_ID}/idp-config`, {
        headers: { ...authHeader() },
      });
      if (res.status === 403) {
        setError("Administrator scope is required to manage identity providers.");
        setConfigs([]);
        return;
      }
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || `Failed to load identity providers (${res.status})`);
      }
      const d = await res.json();
      const list: IdPConfig[] = Array.isArray(d?.configs) ? d.configs : Array.isArray(d) ? d : [];
      setConfigs(list.map((c) => ({ ...c, config_json: c.config_json && typeof c.config_json === "object" ? c.config_json : {} })));
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to load identity providers");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  const openCreate = (type: IdPType) => {
    setEditing(null);
    setNewType(type);
    setFormName("");
    setFormEnabled(true);
    setFormValues({});
    setStoredSecrets([]);
    setShowSecrets({});
    setError("");
    setSuccess("");
  };

  const openEdit = (cfg: IdPConfig) => {
    setEditing(cfg);
    setNewType(null);
    setFormName(cfg.name);
    setFormEnabled(cfg.enabled);
    const values: Record<string, string> = {};
    for (const [k, v] of Object.entries(cfg.config_json || {})) {
      if (isSecret(k)) continue; // never present, but be defensive
      if (typeof v === "string") values[k] = v;
      else if (typeof v === "number" || typeof v === "boolean") values[k] = String(v);
      else if (v !== null && v !== undefined) values[k] = JSON.stringify(v);
    }
    // Keep every non-secret key the server knows about even if not in FIELDS
    // (custom fields survive an edit instead of being silently dropped).
    setFormValues(values);
    setStoredSecrets(cfg.secrets_stored || []);
    setShowSecrets({});
    setError("");
    setSuccess("");
  };

  const setValue = (key: string, value: string) => {
    setFormValues((prev) => ({ ...prev, [key]: value }));
  };

  // Builds config_json for PUT/POST. Secret fields:
  //   - typed value      → sent as-is (server seals it)
  //   - blank + stored   → KEEP sentinel (server substitutes the sealed value)
  //   - blank + unstored → omitted
  // Non-secret fields not in FIELDS (custom keys from the stored config) are
  // preserved as-is when editing.
  const buildConfigJSON = (type: IdPType): Record<string, unknown> => {
    const out: Record<string, unknown> = {};
    const specs = FIELDS[type];
    const covered = new Set(specs.map((s) => s.key));
    if (editing) {
      for (const [k, v] of Object.entries(editing.config_json || {})) {
        if (!covered.has(k) && !isSecret(k)) out[k] = v;
      }
    }
    // Stored secrets that have no visible field (custom keys) are kept via the sentinel.
    for (const k of storedSecrets) {
      if (!covered.has(k) && !isSecretField(k)) out[k] = KEEP_SECRET;
    }
    for (const spec of specs) {
      const raw = (formValues[spec.key] ?? "").trim();
      if (spec.type === "bool") {
        if (raw === "true") out[spec.key] = true;
        else if (raw === "false" || editing) out[spec.key] = raw === "true";
        continue;
      }
      if (isSecret(spec.key)) {
        if (raw) out[spec.key] = raw;
        else if (storedSecrets.includes(spec.key)) out[spec.key] = KEEP_SECRET;
        continue;
      }
      if (raw !== "") out[spec.key] = spec.type === "textarea" ? raw : raw;
    }
    return out;
  };

  const handleSave = async () => {
    const type = editing ? editing.idp_type : newType;
    if (!type) return;
    if (!formName.trim()) {
      setError("Name is required");
      return;
    }
    setSaving(true);
    setError("");
    setSuccess("");
    try {
      const isUpdate = !!editing;
      const url = isUpdate
        ? `${API_BASE}/api/v1/tenants/${TENANT_ID}/idp-config/${editing!.id}`
        : `${API_BASE}/api/v1/tenants/${TENANT_ID}/idp-config`;
      const res = await fetch(url, {
        method: isUpdate ? "PUT" : "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({
          idp_type: type,
          name: formName.trim(),
          config_json: buildConfigJSON(type),
          enabled: formEnabled,
        }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || `Failed to save identity provider (${res.status})`);
      }
      setSuccess(isUpdate ? "Identity provider updated" : "Identity provider created");
      setEditing(null);
      setNewType(null);
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to save identity provider");
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (cfg: IdPConfig) => {
    if (!window.confirm(`Delete identity provider "${cfg.name}"? Users will no longer be able to sign in with it.`)) return;
    setDeletingId(cfg.id);
    setError("");
    setSuccess("");
    try {
      const res = await fetch(`${API_BASE}/api/v1/tenants/${TENANT_ID}/idp-config/${cfg.id}`, {
        method: "DELETE",
        headers: { ...authHeader() },
      });
      if (!res.ok && res.status !== 204) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || `Failed to delete (${res.status})`);
      }
      setSuccess("Identity provider deleted");
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to delete identity provider");
    } finally {
      setDeletingId(null);
    }
  };

  const handleToggle = async (cfg: IdPConfig) => {
    setError("");
    setSuccess("");
    try {
      const res = await fetch(`${API_BASE}/api/v1/tenants/${TENANT_ID}/idp-config/${cfg.id}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json", ...authHeader() },
        // No config_json → server keeps the stored config (pure enable/disable).
        body: JSON.stringify({ name: cfg.name, enabled: !cfg.enabled }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || `Failed to update (${res.status})`);
      }
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to update identity provider");
    }
  };

  const type = editing ? editing.idp_type : newType;

  // Quick-setup rows (google/github/...) are managed by the SocialQuickSetup
  // card; the advanced list only shows hand-built OIDC/SAML/LAPE providers.
  const advancedConfigs = useMemo(
    () => configs.filter((c) => !(c.idp_type === "oidc" && SOCIAL_SLUGS.has(c.name.toLowerCase()))),
    [configs]
  );

  const specs = type ? FIELDS[type] : [];

  return (
    <div className="p-6 lg:p-8 max-w-5xl mx-auto space-y-6">
      {/* Header */}
      <div>
        <h1 className="text-2xl font-bold text-gray-900 dark:text-white flex items-center gap-2">
          <KeyRound className="w-6 h-6 text-blue-500" />
          Social Login Providers
        </h1>
        <p className="text-sm text-gray-500 dark:text-gray-400 mt-1">
          Configure social login (Google, GitHub, Microsoft…) with just a Client ID and secret, or add a custom OIDC / SAML / LDAP provider.
          Secrets are encrypted at rest and never displayed after saving.
        </p>
      </div>

      {error && (
        <div className="flex items-start gap-2 rounded-lg border border-red-200 dark:border-red-900 bg-red-50 dark:bg-red-950/40 px-4 py-3 text-sm text-red-700 dark:text-red-300">
          <AlertCircle className="w-4 h-4 mt-0.5 shrink-0" />
          <span>{error}</span>
        </div>
      )}
      {success && (
        <div className="flex items-center gap-2 rounded-lg border border-green-200 dark:border-green-900 bg-green-50 dark:bg-green-950/40 px-4 py-3 text-sm text-green-700 dark:text-green-300">
          <CheckCircle2 className="w-4 h-4" />
          <span>{success}</span>
        </div>
      )}

      {!type && (
        <>
          <SocialQuickSetup tenantId={TENANT_ID} configs={configs} loading={loading} onChanged={load} />

          {/* Advanced: custom providers */}
          <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5">
            <h2 className="text-sm font-semibold text-gray-700 dark:text-gray-300 mb-1">Advanced - custom provider</h2>
            <p className="text-xs text-gray-500 dark:text-gray-400 mb-3">Only for providers not listed above: any generic OIDC, SAML or LDAP identity provider.</p>
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              {(["oidc", "saml", "ldap"] as IdPType[]).map((tp) => (
                <button
                  key={tp}
                  onClick={() => openCreate(tp)}
                  className="group flex items-center gap-3 rounded-lg border border-gray-200 dark:border-gray-700 px-4 py-3 text-left hover:border-blue-400 dark:hover:border-blue-500 hover:bg-blue-50/50 dark:hover:bg-blue-950/30 transition"
                >
                  <span className={`rounded-md px-2 py-1 text-xs font-semibold ${TYPE_STYLE[tp]}`}>{TYPE_LABEL[tp]}</span>
                  <span className="text-sm font-medium text-gray-800 dark:text-gray-200 flex-1">
                    {tp === "oidc" ? t("big1.idpConfig.addOIDC") : tp === "saml" ? t("big1.idpConfig.addSAML") : t("big1.idpConfig.addLDAP")}
                  </span>
                  <Plus className="w-4 h-4 text-gray-400 group-hover:text-blue-500" />
                </button>
              ))}
            </div>
          </div>

          {/* List */}
          <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900">
            <div className="flex items-center justify-between px-5 py-4 border-b border-gray-200 dark:border-gray-800">
              <h2 className="text-sm font-semibold text-gray-700 dark:text-gray-300">Custom providers</h2>
              <span className="text-xs text-gray-500 dark:text-gray-400">{advancedConfigs.length} total</span>
            </div>
            {loading ? (
              <div className="flex items-center gap-2 text-sm text-gray-500 dark:text-gray-400 px-5 py-8">
                <Loader2 className="w-4 h-4 animate-spin" /> Loading…
              </div>
            ) : advancedConfigs.length === 0 ? (
              <div className="px-5 py-10 text-center">
                <Users className="w-8 h-8 mx-auto text-gray-300 dark:text-gray-600 mb-2" />
                <p className="text-sm text-gray-500 dark:text-gray-400">
                  No custom providers. Use quick setup above for Google, GitHub, Microsoft and other common providers.
                </p>
              </div>
            ) : (
              <ul className="divide-y divide-gray-200 dark:divide-gray-800">
                {advancedConfigs.map((cfg) => (
                  <li key={cfg.id} className="px-5 py-4 flex flex-col sm:flex-row sm:items-center gap-3">
                    <div className="flex-1 min-w-0">
                      <div className="flex items-center gap-2 flex-wrap">
                        <span className="font-medium text-gray-900 dark:text-gray-100">{cfg.name}</span>
                        <span className={`rounded-md px-2 py-0.5 text-xs font-semibold ${TYPE_STYLE[cfg.idp_type]}`}>{TYPE_LABEL[cfg.idp_type]}</span>
                        <span className={`rounded-md px-2 py-0.5 text-xs font-medium ${cfg.enabled ? "bg-green-100 text-green-700 dark:bg-green-900/40 dark:text-green-300" : "bg-gray-100 text-gray-600 dark:bg-gray-800 dark:text-gray-400"}`}>
                          {cfg.enabled ? "Enabled" : "Disabled"}
                        </span>
                      </div>
                      <div className="mt-1 flex items-center gap-3 flex-wrap text-xs text-gray-500 dark:text-gray-400">
                        {cfg.idp_type === "oidc" && typeof cfg.config_json?.issuer_url === "string" && (
                          <span className="truncate max-w-[28rem]">{cfg.config_json.issuer_url}</span>
                        )}
                        {cfg.idp_type === "saml" && typeof cfg.config_json?.entity_id === "string" && (
                          <span className="truncate max-w-[28rem]">{cfg.config_json.entity_id}</span>
                        )}
                        {cfg.idp_type === "ldap" && typeof cfg.config_json?.ldap_url === "string" && (
                          <span className="truncate max-w-[28rem]">{cfg.config_json.ldap_url}</span>
                        )}
                        {cfg.has_secrets && (
                          <span className="inline-flex items-center gap-1 text-green-700 dark:text-green-400">
                            <ShieldCheck className="w-3.5 h-3.5" />
                            {cfg.secrets_stored?.length ? cfg.secrets_stored.join(", ") + " stored" : "secret stored"}
                          </span>
                        )}
                      </div>
                    </div>
                    <div className="flex items-center gap-2 shrink-0">
                      <label className="inline-flex items-center gap-2 text-xs text-gray-600 dark:text-gray-400 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={cfg.enabled}
                          onChange={() => handleToggle(cfg)}
                          className="h-4 w-4 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
                        />
                        Enabled
                      </label>
                      <button
                        onClick={() => openEdit(cfg)}
                        className="inline-flex items-center gap-1 rounded-lg border border-gray-200 dark:border-gray-700 px-3 py-1.5 text-xs font-medium text-gray-700 dark:text-gray-300 hover:bg-gray-50 dark:hover:bg-gray-800"
                      >
                        <Pencil className="w-3.5 h-3.5" /> Edit
                      </button>
                      <button
                        onClick={() => handleDelete(cfg)}
                        disabled={deletingId === cfg.id}
                        className="inline-flex items-center gap-1 rounded-lg border border-red-200 dark:border-red-900 px-3 py-1.5 text-xs font-medium text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/40 disabled:opacity-50"
                      >
                        {deletingId === cfg.id ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Trash2 className="w-3.5 h-3.5" />}
                        Delete
                      </button>
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </div>

          {/* How it works */}
          <div className="rounded-xl border border-blue-200 dark:border-blue-900 bg-blue-50 dark:bg-blue-950/30 p-5 text-sm text-blue-900 dark:text-blue-200 space-y-2">
            <div className="flex items-center gap-2 font-semibold"><Shield className="w-4 h-4" /> How secrets are handled</div>
            <ul className="list-disc pl-5 space-y-1 text-blue-800/90 dark:text-blue-200/80">
              <li>Client secrets, private keys and bind passwords are sealed with AES-256-GCM before storage.</li>
              <li>The API never returns secret values; the console only shows which secrets are configured.</li>
              <li>Leave a secret field blank when editing to keep the stored value.</li>
            </ul>
          </div>
        </>
      )}

      {/* Editor */}
      {type && (
        <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-5">
          <div className="flex items-center justify-between">
            <h2 className="text-lg font-semibold text-gray-900 dark:text-white flex items-center gap-2">
              <span className={`rounded-md px-2 py-0.5 text-xs font-semibold ${TYPE_STYLE[type]}`}>{TYPE_LABEL[type]}</span>
              {editing ? "Edit provider" : "New provider"}
            </h2>
            <button
              onClick={() => { setEditing(null); setNewType(null); setError(""); }}
              className="text-sm text-gray-500 dark:text-gray-400 hover:text-gray-700 dark:hover:text-gray-200"
            >
              Back to list
            </button>
          </div>

          {/* Identity */}
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div className="sm:col-span-2">
              <label className="block text-xs font-medium text-gray-600 dark:text-gray-400 mb-1">Name</label>
              <input className={inputCls} value={formName} onChange={(e) => setFormName(e.target.value)} placeholder="e.g. Corporate Okta" maxLength={100} />
            </div>
            <div className="flex items-end">
              <label className="inline-flex items-center gap-2 pb-2 text-sm text-gray-700 dark:text-gray-300 cursor-pointer">
                <input
                  type="checkbox"
                  checked={formEnabled}
                  onChange={(e) => setFormEnabled(e.target.checked)}
                  className="h-4 w-4 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
                />
                Enabled
              </label>
            </div>
          </div>

          {/* Protocol fields */}
          <div className="space-y-4">
            {specs.map((spec) => {
              const secret = isSecret(spec.key);
              const configured = secret && storedSecrets.includes(spec.key);
              if (spec.type === "bool") {
                return (
                  <label key={spec.key} className="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={formValues[spec.key] === "true"}
                      onChange={(e) => setValue(spec.key, e.target.checked ? "true" : editing ? "false" : "")}
                      className="h-4 w-4 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
                    />
                    {spec.label}
                  </label>
                );
              }
              const shown = showSecrets[spec.key];
              return (
                <div key={spec.key}>
                  <div className="flex items-center justify-between mb-1">
                    <label className="text-xs font-medium text-gray-600 dark:text-gray-400">
                      {spec.label}
                      {secret && <span className="ml-2 text-[11px] text-gray-400">encrypted at rest</span>}
                    </label>
                    {configured && (
                      <span className="inline-flex items-center gap-1 text-[11px] text-green-700 dark:text-green-400">
                        <ShieldCheck className="w-3 h-3" /> configured — leave blank to keep
                      </span>
                    )}
                  </div>
                  <div className="relative">
                    {spec.type === "textarea" ? (
                      <textarea
                        className={`${inputCls} font-mono text-xs leading-relaxed`}
                        rows={5}
                        value={formValues[spec.key] ?? ""}
                        onChange={(e) => setValue(spec.key, e.target.value)}
                        placeholder={secret && configured ? "••••••••  (stored)" : spec.placeholder}
                        spellCheck={false}
                      />
                    ) : (
                      <input
                        type={secret && !shown ? "password" : "text"}
                        className={inputCls}
                        value={formValues[spec.key] ?? ""}
                        onChange={(e) => setValue(spec.key, e.target.value)}
                        placeholder={secret && configured ? "••••••••  (stored)" : spec.placeholder}
                        autoComplete="off"
                        spellCheck={false}
                      />
                    )}
                    {secret && (
                      <button
                        type="button"
                        onClick={() => setShowSecrets((s) => ({ ...s, [spec.key]: !s[spec.key] }))}
                        className="absolute right-2 top-2 text-gray-400 hover:text-gray-600 dark:hover:text-gray-300"
                        title={shown ? "Hide" : "Show"}
                      >
                        {shown ? <EyeOff className="w-4 h-4" /> : <Eye className="w-4 h-4" />}
                      </button>
                    )}
                  </div>
                  {spec.hint && <p className="mt-1 text-[11px] text-gray-400">{spec.hint}</p>}
                </div>
              );
            })}
          </div>
          {/* Stored secrets with no visible field (e.g. custom keys) still get the KEEP sentinel on save */}
          {storedSecrets.filter((k) => !specs.some((s) => s.key === k)).length > 0 && (
            <p className="text-xs text-gray-500 dark:text-gray-400">
              Also kept unchanged: {storedSecrets.filter((k) => !specs.some((s) => s.key === k)).join(", ")}
            </p>
          )}

          <div className="flex items-center gap-3 pt-2 border-t border-gray-200 dark:border-gray-800">
            <button
              onClick={handleSave}
              disabled={saving}
              className="inline-flex items-center gap-2 rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-60"
            >
              {saving ? <Loader2 className="w-4 h-4 animate-spin" /> : <CheckCircle2 className="w-4 h-4" />}
              {editing ? "Save changes" : "Create provider"}
            </button>
            <button
              onClick={() => { setEditing(null); setNewType(null); setError(""); }}
              className="rounded-lg px-4 py-2 text-sm text-gray-600 dark:text-gray-400 hover:bg-gray-100 dark:hover:bg-gray-800"
            >
              Cancel
            </button>
          </div>
        </div>
      )}

      {/* Footer meta */}
      <div className="flex items-center gap-4 text-xs text-gray-400 dark:text-gray-500">
        <span className="inline-flex items-center gap-1"><Building2 className="w-3.5 h-3.5" /> Tenant {TENANT_ID ? `${TENANT_ID.slice(0, 8)}…` : "(not set)"}</span>
        <span className="inline-flex items-center gap-1"><Fingerprint className="w-3.5 h-3.5" /> AES-256-GCM at rest</span>
        <span className="inline-flex items-center gap-1"><Globe className="w-3.5 h-3.5" /> OIDC · SAML · LDAP</span>
      </div>
    </div>
  );
}
