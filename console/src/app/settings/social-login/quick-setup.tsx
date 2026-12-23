"use client";
//
// Quick setup for the common social login providers.
//
// Design goal: configuring Google / GitHub / Microsoft / ... must need exactly
// the two values every provider console hands you - Client ID and Client
// Secret - plus the redirect URI to paste into that provider console. No
// issuer/endpoints/JWKS (those are fixed per provider in pkg/social), no
// protocol choice. The provider is stored as a tenant IdP config with
// idp_type "oidc" and name == provider slug, which is exactly the shape the
// login page's /api/v1/auth/social/connectors and the social login flow
// (loadSocialConfig) consume. Secrets are sealed at rest by the identity
// service and never echoed back.
//
import { useEffect, useMemo, useState } from "react";
import { CheckCircle2, Copy, ExternalLink, KeyRound, Loader2, AlertCircle, ClipboardPaste } from "lucide-react";
import { authHeader } from "@/lib/auth-helpers";
import { API_BASE_URL } from "@/lib/api-config";

export const API_BASE = API_BASE_URL;

export interface IdPConfigSummary {
  id: string;
  idp_type: string;
  name: string;
  enabled: boolean;
  has_secrets?: boolean;
}

interface ProviderDef {
  slug: string;
  label: string;
  // Where the admin registers an OAuth app.
  consoleUrl: string;
  // What the provider calls the two values (Google: "Client ID" / "Client secret", GitHub: "Client ID" / "Client secrets"...).
  idLabel: string;
  secretLabel: string;
  hint?: string;
  // Provider-specific steps shown above the form.
  steps: string[];
  // Brand colour for the tile (CSS gradient).
  color: string;
  // Accepts an uploaded/secret JSON file that already contains both values.
  jsonPaste?: { label: string; placeholder: string; parse: (raw: string) => { client_id?: string; client_secret?: string } };
}

export const PROVIDERS: ProviderDef[] = [
  {
    slug: "google",
    label: "Google",
    consoleUrl: "https://console.cloud.google.com/apis/credentials",
    idLabel: "Client ID",
    secretLabel: "Client secret",
    color: "from-red-500 via-yellow-500 to-blue-500",
    steps: [
      "Open Google Cloud Console → APIs & Services → Credentials → Create credentials → OAuth client ID.",
      "Application type: Web application. Add the Redirect URI below under \"Authorized redirect URIs\".",
      "Copy the Client ID and Client secret (or download the JSON and paste it below).",
    ],
    jsonPaste: {
      label: "…or paste the downloaded OAuth client JSON",
      placeholder: '{ "web": { "client_id": "...", "client_secret": "..." } }',
      parse: (raw) => {
        const j = JSON.parse(raw);
        const s = j.web || j.installed || j;
        return { client_id: s.client_id, client_secret: s.client_secret };
      },
    },
  },
  {
    slug: "github",
    label: "GitHub",
    consoleUrl: "https://github.com/settings/developers",
    idLabel: "Client ID",
    secretLabel: "Client secret",
    color: "from-gray-700 to-gray-900",
    steps: [
      "GitHub → Settings → Developer settings → OAuth Apps → New OAuth App.",
      "Homepage URL: your console URL. Authorization callback URL: the Redirect URI below.",
      "Register, then click \"Generate a new client secret\".",
    ],
  },
  {
    slug: "microsoft",
    label: "Microsoft",
    consoleUrl: "https://portal.azure.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade",
    idLabel: "Application (client) ID",
    secretLabel: "Client secret value",
    color: "from-sky-500 to-blue-700",
    steps: [
      "Azure Portal / Entra ID → App registrations → New registration (any org directory or personal Microsoft accounts).",
      "Add a Web platform redirect URI equal to the Redirect URI below.",
      "Certificates & secrets → New client secret. Copy the secret VALUE (not the secret ID).",
    ],
  },
  {
    slug: "gitlab",
    label: "GitLab",
    consoleUrl: "https://gitlab.com/-/user_settings/applications",
    idLabel: "Application ID",
    secretLabel: "Secret",
    color: "from-orange-500 to-red-600",
    steps: [
      "GitLab.com → User Settings → Applications (or a group/application on a self-managed instance).",
      "Redirect URI: the value below. Scopes: read_user, openid, email (confidential).",
      "Copy the Application ID and Secret.",
    ],
  },
  {
    slug: "linkedin",
    label: "LinkedIn",
    consoleUrl: "https://www.linkedin.com/developers/apps",
    idLabel: "Client ID",
    secretLabel: "Client secret",
    color: "from-sky-600 to-blue-800",
    steps: [
      "LinkedIn Developers → Create app, then Products → \"Sign In with LinkedIn using OpenID Connect\".",
      "Auth tab → Redirect URLs: add the Redirect URI below.",
      "Copy the Client ID and Client secret from the Auth tab.",
    ],
  },
  {
    slug: "discord",
    label: "Discord",
    consoleUrl: "https://discord.com/developers/applications",
    idLabel: "Application ID",
    secretLabel: "Client secret",
    color: "from-indigo-500 to-purple-700",
    steps: [
      "Discord Developer Portal → New Application → OAuth2.",
      "Redirects: add the Redirect URI below.",
      "Copy the Application ID (Application tab) and Client secret (OAuth2 tab).",
    ],
  },
  {
    slug: "slack",
    label: "Slack",
    consoleUrl: "https://api.slack.com/apps",
    idLabel: "Client ID",
    secretLabel: "Client secret",
    color: "from-purple-500 to-fuchsia-600",
    steps: [
      "api.slack.com/apps → Create New App → OAuth & Permissions.",
      "Redirect URLs: add the Redirect URI below. Scopes: identity.basic, identity.email, identity.avatar.",
      "Copy the Client ID and Client secret.",
    ],
  },
  {
    slug: "apple",
    label: "Apple",
    consoleUrl: "https://developer.apple.com/account/resources/identifiers/list",
    idLabel: "Services ID",
    secretLabel: "Client secret (signed JWT)",
    color: "from-gray-800 to-black",
    steps: [
      "Apple Developer → Certificates, Identifiers & Profiles → Identifiers → register a Services ID and enable \"Sign In with Apple\".",
      "Domains and Subdomains: your console host; Return URLs: the Redirect URI below.",
      "Apple requires the client secret to be a JWT signed (ES256) with a Team key (.p8), expiring within 6 months. Paste that JWT as the secret.",
    ],
  },
  // ---- China providers (non-standard OAuth2 dialects; endpoints are fixed in pkg/social) ----
  {
    slug: "wechat",
    label: "WeChat 微信",
    consoleUrl: "https://open.weixin.qq.com",
    idLabel: "AppID",
    secretLabel: "AppSecret",
    color: "from-green-500 to-emerald-600",
    steps: [
      "微信开放平台 → 管理中心 → 网站应用 → 创建网站应用（需企业资质，已认证）。授权回调域填下方 Redirect URI 的域名（只填域名，不带协议和路径）。",
      "审核通过后在应用详情复制 AppID 和 AppSecret。",
      "个人主体无法创建网站应用；公众号/小程序的 AppID 不能用于扫码登录。",
    ],
  },
  {
    slug: "qq",
    label: "QQ",
    consoleUrl: "https://connect.qq.com",
    idLabel: "AppID",
    secretLabel: "AppKey",
    color: "from-sky-400 to-blue-600",
    steps: [
      "QQ 互联网站中心 → 应用管理 → 创建网站应用。回调地址填下方 Redirect URI。",
      "审核通过后复制 AppID 和 AppKey。",
    ],
  },
  {
    slug: "dingtalk",
    label: "DingTalk 钉钉",
    consoleUrl: "https://open-dev.dingtalk.com",
    idLabel: "Client ID (AppKey)",
    secretLabel: "Client Secret (AppSecret)",
    color: "from-blue-500 to-indigo-600",
    steps: [
      "钉钉开放平台 → 应用开发 → 企业内部应用（或第三方个人应用）→ 登录与分享 → 开启扫码登录，回调域名填下方 Redirect URI 的域名。",
      "复制 AppKey (Client ID) 和 AppSecret (Client Secret)。",
      "企业内部应用登录会返回 corpId；需要在应用权限中开通「通讯录个人信息读权限」。",
    ],
  },
  {
    slug: "feishu",
    label: "Feishu 飞书",
    consoleUrl: "https://open.feishu.cn",
    idLabel: "App ID",
    secretLabel: "App Secret",
    color: "from-cyan-500 to-blue-500",
    steps: [
      "飞书开放平台 → 创建企业自建应用 → 安全设置 → 重定向 URL 添加下方 Redirect URI。",
      "凭证与基础信息 → 复制 App ID 和 App Secret。",
      "权限管理 → 开通「获取用户 user ID」「获取用户手机号 / 邮箱」等基础信息权限。",
    ],
  },
  {
    slug: "douyin",
    label: "Douyin 抖音",
    consoleUrl: "https://developer.open-douyin.com",
    idLabel: "Client Key",
    secretLabel: "Client Secret",
    color: "from-gray-800 to-rose-600",
    steps: [
      "抖音开放平台 → 控制台 → 网页应用 → 创建应用。回调地址填下方 Redirect URI。",
      "开通「用户信息」权限，复制 Client Key 和 Client Secret。",
      "抖音返回的用户标识是 open_id，不包含邮箱；首次登录会以 open_id 生成用户名。",
    ],
  },
  {
    slug: "weibo",
    label: "Weibo 微博",
    consoleUrl: "https://open.weibo.com",
    idLabel: "App Key",
    secretLabel: "App Secret",
    color: "from-amber-500 to-orange-600",
    steps: [
      "微博开放平台 → 微连接 → 网站接入 → 创建应用。授权回调页填下方 Redirect URI。",
      "复制 App Key 和 App Secret。",
    ],
  },
];

export const SOCIAL_SLUGS = new Set(PROVIDERS.map((p) => p.slug));

export function socialCallbackUrl(slug: string): string {
  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const base = API_BASE ? (API_BASE.startsWith("http") ? API_BASE : `${origin}${API_BASE}`) : origin;
  return `${base.replace(/\/+$/, "")}/api/v1/auth/social/${slug}/callback`;
}

/** Brand mark for a provider slug (inline SVG, no network assets). */
export function SocialBrandIcon({ slug, className = "w-5 h-5" }: { slug: string; className?: string }) {
  const common = { className, viewBox: "0 0 24 24", fill: "currentColor", "aria-hidden": true } as const;
  switch (slug) {
    case "google":
      return (
        <svg {...common}>
          <path d="M21.6 12.2c0-.7-.06-1.4-.18-2H12v3.9h5.4a4.6 4.6 0 0 1-2 3v2.5h3.2c1.9-1.7 3-4.3 3-7.4z" fill="#4285F4" />
          <path d="M12 22c2.7 0 5-.9 6.6-2.4l-3.2-2.5c-.9.6-2 1-3.4 1-2.6 0-4.8-1.8-5.6-4.1H3.1v2.6A10 10 0 0 0 12 22z" fill="#34A853" />
          <path d="M6.4 14a6 6 0 0 1 0-3.9V7.5H3.1a10 10 0 0 0 0 9z" fill="#FBBC05" />
          <path d="M12 6c1.5 0 2.8.5 3.8 1.5l2.9-2.9A10 10 0 0 0 3.1 7.5L6.4 10c.8-2.3 3-4 5.6-4z" fill="#EA4335" />
        </svg>
      );
    case "github":
      return (
        <svg {...common}>
          <path d="M12 2a10 10 0 0 0-3.2 19.5c.5.1.7-.2.7-.5v-1.8c-2.8.6-3.4-1.2-3.4-1.2-.4-1.2-1.1-1.5-1.1-1.5-.9-.6.1-.6.1-.6 1 .1 1.6 1 1.6 1 .9 1.6 2.4 1.1 3 .9.1-.7.4-1.1.6-1.4-2.2-.3-4.6-1.1-4.6-5a3.9 3.9 0 0 1 1-2.7 3.6 3.6 0 0 1 .1-2.7s.8-.3 2.8 1a9.5 9.5 0 0 1 5 0c2-1.3 2.8-1 2.8-1 .5 1.4.2 2.4.1 2.7a3.9 3.9 0 0 1 1 2.7c0 3.9-2.4 4.7-4.6 5 .4.3.7.9.7 1.9v2.8c0 .3.2.6.7.5A10 10 0 0 0 12 2z" />
        </svg>
      );
    case "microsoft":
      return (
        <svg {...common}>
          <path d="M3 3h8.5v8.5H3z" fill="#F25022" />
          <path d="M12.5 3H21v8.5h-8.5z" fill="#7FBA00" />
          <path d="M3 12.5h8.5V21H3z" fill="#00A4EF" />
          <path d="M12.5 12.5H21V21h-8.5z" fill="#FFB900" />
        </svg>
      );
    case "gitlab":
      return (
        <svg {...common}>
          <path d="m22 13-1.4-4.3-2.8-8.6a.5.5 0 0 0-.9 0L14.1 8.6H9.9L7.1.1a.5.5 0 0 0-.9 0L3.4 8.7 2 13a.9.9 0 0 0 .3 1l9.3 7 9.3-7a.9.9 0 0 0 .3-1z" fill="#FC6D26" />
          <path d="M12 21 8.5 8.6h7z" fill="#E24329" />
        </svg>
      );
    case "linkedin":
      return (
        <svg {...common}>
          <path d="M4.98 3.5a2.5 2.5 0 1 1 0 5 2.5 2.5 0 0 1 0-5zM3 9h4v12H3zM9 9h3.8v1.7h.1c.5-1 1.8-2 3.7-2 4 0 4.7 2.6 4.7 6V21h-4v-5.5c0-1.3 0-3-1.9-3s-2.1 1.4-2.1 2.9V21H9z" fill="#0A66C2" />
        </svg>
      );
    case "discord":
      return (
        <svg {...common}>
          <path d="M19.3 5.3A17 17 0 0 0 15.1 4l-.5 1a15.7 15.7 0 0 0-5.2 0L8.9 4a17 17 0 0 0-4.2 1.3C2 9.2 1.3 13 1.6 16.7A17.2 17.2 0 0 0 6.8 19l1.1-1.8a11 11 0 0 1-1.7-.8l.4-.3a12.2 12.2 0 0 0 10.8 0l.4.3c-.5.3-1.1.6-1.7.8L17.2 19a17.2 17.2 0 0 0 5.2-2.4c.4-4.3-.7-8-3.1-11.3zM8.7 14.4c-1 0-1.8-.9-1.8-2s.8-2 1.8-2 1.9.9 1.8 2c0 1.1-.8 2-1.8 2zm6.6 0c-1 0-1.8-.9-1.8-2s.8-2 1.8-2 1.9.9 1.8 2c0 1.1-.8 2-1.8 2z" fill="#5865F2" />
        </svg>
      );
    case "slack":
      return (
        <svg {...common}>
          <path d="M5.1 15.2a2.1 2.1 0 1 1-2.1-2.1h2.1zM6.2 15.2a2.1 2.1 0 0 1 4.2 0v5.3a2.1 2.1 0 0 1-4.2 0z" fill="#E01E5A" />
          <path d="M8.8 5.1a2.1 2.1 0 1 1 2.1-2.1v2.1zM8.8 6.2a2.1 2.1 0 0 1 0 4.2H3.5a2.1 2.1 0 0 1 0-4.2z" fill="#36C5F0" />
          <path d="M18.9 8.8a2.1 2.1 0 1 1 2.1 2.1h-2.1zM17.8 8.8a2.1 2.1 0 0 1-4.2 0V3.5a2.1 2.1 0 0 1 4.2 0z" fill="#2EB67D" />
          <path d="M15.2 18.9a2.1 2.1 0 1 1-2.1 2.1v-2.1zM15.2 17.8a2.1 2.1 0 0 1 0-4.2h5.3a2.1 2.1 0 0 1 0 4.2z" fill="#ECB22E" />
        </svg>
      );
    case "apple":
      return (
        <svg {...common}>
          <path d="M16.7 12.9c0-2.4 2-3.6 2-3.6a4.4 4.4 0 0 0-3.5-1.9c-1.5-.1-2.9.9-3.6.9s-1.9-.9-3.2-.8A4.6 4.6 0 0 0 4.5 10c-1.7 2.9-.4 7.2 1.2 9.6.8 1.1 1.7 2.4 3 2.4 1.2-.1 1.7-.8 3.1-.8s1.9.8 3.2.8 2.1-1.2 2.9-2.3a10 10 0 0 0 1.3-2.7 4.1 4.1 0 0 1-2.5-4.1zM14.4 5.6A4 4 0 0 0 15.4 2.7a4.1 4.1 0 0 0-2.7 1.4 3.9 3.9 0 0 0-1 2.9 3.4 3.4 0 0 0 2.7-1.4z" />
        </svg>
      );
    default:
      return <KeyRound className={className} />;
  }
}

interface Props {
  tenantId: string;
  // appClientId: manage the connectors this app owns (client_idp_configs) rather
  // than the tenant's. An app's entry is what its sign-ins use for the
  // provider, in place of the tenant's (docs/design/social-connectors-per-app.md).
  appClientId?: string;
  configs: IdPConfigSummary[];
  // tenantConfigs: the tenant's own, to say when an app inherits a provider.
  tenantConfigs?: IdPConfigSummary[];
  loading: boolean;
  onChanged: () => void | Promise<void>;
}

export default function SocialQuickSetup({ tenantId, appClientId, configs, tenantConfigs, loading, onChanged }: Props) {
  const configured = useMemo(() => {
    const m = new Map<string, IdPConfigSummary>();
    for (const c of configs) {
      if (c.idp_type === "oidc" && SOCIAL_SLUGS.has(c.name.toLowerCase())) m.set(c.name.toLowerCase(), c);
    }
    return m;
  }, [configs]);

  // The providers an app with no entry of its own takes from the tenant.
  const inherited = useMemo(
    () => new Set((tenantConfigs ?? []).filter((c) => c.idp_type === "oidc" && c.enabled && SOCIAL_SLUGS.has(c.name.toLowerCase())).map((c) => c.name.toLowerCase())),
    [tenantConfigs],
  );
  const base = appClientId
    ? `${API_BASE}/api/v1/tenants/${tenantId}/clients/${appClientId}/idp-config`
    : `${API_BASE}/api/v1/tenants/${tenantId}/idp-config`;

  const [active, setActive] = useState<ProviderDef | null>(null);
  const [clientId, setClientId] = useState("");
  const [clientSecret, setClientSecret] = useState("");
  const [jsonText, setJsonText] = useState("");
  const [showSecret, setShowSecret] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [success, setSuccess] = useState("");
  const [copied, setCopied] = useState(false);

  const open = (p: ProviderDef) => {
    setActive(p);
    setClientId("");
    setClientSecret("");
    setJsonText("");
    setShowSecret(false);
    setError("");
    setSuccess("");
    setCopied(false);
  };

  const callbackUrl = active ? socialCallbackUrl(active.slug) : "";

  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      /* clipboard unavailable: the value stays selectable */
    }
  };

  const applyJson = () => {
    if (!active?.jsonPaste) return;
    try {
      const v = active.jsonPaste.parse(jsonText);
      if (v.client_id) setClientId(v.client_id);
      if (v.client_secret) setClientSecret(v.client_secret);
      setError("");
    } catch {
      setError("Could not read that JSON - paste the file exactly as downloaded.");
    }
  };

  const save = async () => {
    if (!active) return;
    const existing = configured.get(active.slug);
    if (!clientId.trim()) {
      setError(`${active.idLabel} is required`);
      return;
    }
    if (!clientSecret.trim() && !existing) {
      setError(`${active.secretLabel} is required`);
      return;
    }
    setSaving(true);
    setError("");
    setSuccess("");
    try {
      // Config shape consumed by loadSocialConfig: client_id + client_secret
      // (+ optional redirect_uri override). Omitting client_secret on update
      // keeps the stored sealed secret.
      const config_json: Record<string, string> = { client_id: clientId.trim() };
      if (clientSecret.trim()) config_json.client_secret = clientSecret.trim();
      const url = existing ? `${base}/${existing.id}` : base;
      const res = await fetch(url, {
        method: existing ? "PUT" : "POST",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: JSON.stringify({ idp_type: "oidc", name: active.slug, enabled: true, config_json }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || `Failed to save ${active.label} (${res.status})`);
      }
      setSuccess(
        appClientId
          ? `${active.label} is set for this app - its sign-ins use these credentials from now on.`
          : `${active.label} is ready - the sign-in button now appears on the login page.`,
      );
      setActive(null);
      await onChanged();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to save provider");
    } finally {
      setSaving(false);
    }
  };

  useEffect(() => {
    if (!success) return;
    const t = setTimeout(() => setSuccess(""), 6000);
    return () => clearTimeout(t);
  }, [success]);

  // An app's entry can be switched off (the provider is then not offered to
  // the app) or removed (the app goes back to the tenant's connector).
  const changeEntry = async (p: ProviderDef, off: boolean) => {
    const existing = configured.get(p.slug);
    if (!existing) return;
    setSaving(true);
    setError("");
    try {
      const res = await fetch(`${base}/${existing.id}`, {
        method: off ? "PUT" : "DELETE",
        headers: { "Content-Type": "application/json", ...authHeader() },
        body: off ? JSON.stringify({ enabled: false }) : undefined,
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d?.error?.message || d?.error || `Failed to update ${p.label} (${res.status})`);
      }
      setActive(null);
      await onChanged();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to update provider");
    } finally {
      setSaving(false);
    }
  };

  const enabledCount = [...configured.values()].filter((c) => c.enabled).length;

  return (
    <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900">
      <div className="px-5 py-4 border-b border-gray-200 dark:border-gray-800">
        <h2 className="text-sm font-semibold text-gray-700 dark:text-gray-300">
          {appClientId ? "Social connectors of this app" : "Quick setup - common providers"}
        </h2>
        <p className="text-sm text-gray-500 dark:text-gray-400 mt-1">
          {appClientId ? (
            <>An entry here is what sign-ins of this app use for the provider, instead of the tenant connector. A provider without an entry keeps using the tenant connector; other apps are not affected.</>
          ) : (
            <>
              All you need is the Client ID and Client Secret from the provider. Provider-specific endpoints are built in.
              {enabledCount > 0 && <> {enabledCount} provider{enabledCount > 1 ? "s" : ""} live on the login page.</>}
            </>
          )}
        </p>
      </div>

      {success && (
        <div className="flex items-center gap-2 mx-5 mt-4 rounded-lg border border-green-200 dark:border-green-900 bg-green-50 dark:bg-green-950/40 px-4 py-3 text-sm text-green-700 dark:text-green-300">
          <CheckCircle2 className="w-4 h-4" />
          <span>{success}</span>
        </div>
      )}

      <div className="p-5 grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-3">
        {PROVIDERS.map((p) => {
          const cfg = configured.get(p.slug);
          const live = !!cfg?.enabled;
          return (
            <button
              key={p.slug}
              onClick={() => open(p)}
              className={`group flex items-center gap-3 rounded-lg border px-4 py-3 text-left transition ${
                live
                  ? "border-green-300 dark:border-green-800 bg-green-50/40 dark:bg-green-950/20 hover:border-green-400"
                  : "border-gray-200 dark:border-gray-700 hover:border-blue-400 dark:hover:border-blue-500 hover:bg-blue-50/50 dark:hover:bg-blue-950/30"
              }`}
            >
              <span className={`shrink-0 rounded-lg bg-gradient-to-br ${p.color} p-1.5 text-white`}>
                <SocialBrandIcon slug={p.slug} className="w-5 h-5" />
              </span>
              <span className="min-w-0 flex-1">
                <span className="block text-sm font-medium text-gray-800 dark:text-gray-200 truncate">{p.label}</span>
                <span className={`block text-xs ${live ? "text-green-700 dark:text-green-400" : cfg ? "text-gray-500 dark:text-gray-400" : "text-gray-400 dark:text-gray-500"}`}>
                  {live ? "Enabled" : cfg ? (appClientId ? "Off for this app" : "Disabled") : inherited.has(p.slug) ? "Tenant settings" : "Not configured"}
                </span>
              </span>
              {live ? (
                <CheckCircle2 className="w-4 h-4 text-green-600 dark:text-green-400 shrink-0" />
              ) : (
                <span className="text-xs font-medium text-blue-600 dark:text-blue-400 opacity-0 group-hover:opacity-100 transition shrink-0">
                  {cfg ? "Edit" : "Set up"}
                </span>
              )}
            </button>
          );
        })}
      </div>

      {active && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4" onClick={() => !saving && setActive(null)}>
          <div
            className="w-full max-w-lg rounded-xl bg-white dark:bg-gray-900 border border-gray-200 dark:border-gray-800 shadow-xl"
            onClick={(e) => e.stopPropagation()}
            role="dialog"
            aria-modal="true"
            aria-label={`Configure ${active.label}`}
          >
            <div className="flex items-center gap-3 px-5 py-4 border-b border-gray-200 dark:border-gray-800">
              <span className={`rounded-lg bg-gradient-to-br ${active.color} p-1.5 text-white`}>
                <SocialBrandIcon slug={active.slug} className="w-5 h-5" />
              </span>
              <div className="flex-1 min-w-0">
                <h3 className="font-semibold text-gray-900 dark:text-white">Set up {active.label}</h3>
                <p className="text-xs text-gray-500 dark:text-gray-400">{configured.get(active.slug) ? "Update credentials" : "Takes about two minutes"}</p>
              </div>
              <a
                href={active.consoleUrl}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-xs text-blue-600 dark:text-blue-400 hover:underline"
              >
                {active.label} console <ExternalLink className="w-3 h-3" />
              </a>
            </div>

            <div className="px-5 py-4 space-y-4 text-sm">
              <ol className="list-decimal pl-5 space-y-1 text-gray-600 dark:text-gray-400">
                {active.steps.map((s, i) => (
                  <li key={i}>{s}</li>
                ))}
              </ol>
              {active.hint && <p className="text-xs text-amber-700 dark:text-amber-400">{active.hint}</p>}

              <div>
                <label className="block text-xs font-medium text-gray-500 dark:text-gray-400 mb-1">Redirect URI (paste into {active.label})</label>
                <div className="flex items-center gap-2">
                  <code className="flex-1 min-w-0 truncate rounded-md bg-gray-100 dark:bg-gray-800 px-3 py-2 text-xs font-mono text-gray-800 dark:text-gray-200">{callbackUrl}</code>
                  <button
                    type="button"
                    onClick={() => copy(callbackUrl)}
                    className="inline-flex items-center gap-1 rounded-md border border-gray-200 dark:border-gray-700 px-2.5 py-2 text-xs hover:bg-gray-50 dark:hover:bg-gray-800"
                  >
                    {copied ? <CheckCircle2 className="w-3.5 h-3.5 text-green-600" /> : <Copy className="w-3.5 h-3.5" />}
                    {copied ? "Copied" : "Copy"}
                  </button>
                </div>
              </div>

              {active.jsonPaste && (
                <div>
                  <label className="inline-flex items-center gap-1.5 text-xs font-medium text-gray-500 dark:text-gray-400 mb-1">
                    <ClipboardPaste className="w-3.5 h-3.5" /> {active.jsonPaste.label}
                  </label>
                  <div className="flex gap-2">
                    <textarea
                      value={jsonText}
                      onChange={(e) => setJsonText(e.target.value)}
                      placeholder={active.jsonPaste.placeholder}
                      rows={2}
                      className="flex-1 min-w-0 rounded-md border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-800 px-3 py-2 text-xs font-mono text-gray-900 dark:text-gray-100"
                    />
                    <button
                      type="button"
                      onClick={applyJson}
                      disabled={!jsonText.trim()}
                      className="self-stretch rounded-md border border-gray-200 dark:border-gray-700 px-3 text-xs hover:bg-gray-50 dark:hover:bg-gray-800 disabled:opacity-40"
                    >
                      Fill
                    </button>
                  </div>
                </div>
              )}

              <div>
                <label className="block text-xs font-medium text-gray-500 dark:text-gray-400 mb-1">{active.idLabel}</label>
                  <input
                    value={clientId}
                    onChange={(e) => setClientId(e.target.value)}
                    autoComplete="off"
                    className="w-full rounded-md border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-800 px-3 py-2 text-sm text-gray-900 dark:text-gray-100"
                  />
              </div>

              <div>
                <label className="block text-xs font-medium text-gray-500 dark:text-gray-400 mb-1">
                  {active.secretLabel}
                  {configured.get(active.slug) && <span className="ml-1 text-gray-400">(leave blank to keep the stored secret)</span>}
                </label>
                <div className="relative">
                  <input
                    type={showSecret ? "text" : "password"}
                    value={clientSecret}
                    onChange={(e) => setClientSecret(e.target.value)}
                    autoComplete="new-password"
                    className="w-full rounded-md border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-800 px-3 py-2 pr-16 text-sm text-gray-900 dark:text-gray-100"
                  />
                  <button
                    type="button"
                    onClick={() => setShowSecret((v) => !v)}
                    className="absolute right-2 top-1/2 -translate-y-1/2 text-xs text-gray-500 hover:text-gray-700 dark:hover:text-gray-300"
                  >
                    {showSecret ? "Hide" : "Show"}
                  </button>
                </div>
                <p className="mt-1 text-[11px] text-gray-400 dark:text-gray-500">Encrypted at rest. Never displayed again after saving.</p>
              </div>

              {error && (
                <div className="flex items-start gap-2 rounded-md border border-red-200 dark:border-red-900 bg-red-50 dark:bg-red-950/40 px-3 py-2 text-xs text-red-700 dark:text-red-300">
                  <AlertCircle className="w-3.5 h-3.5 mt-0.5 shrink-0" />
                  <span>{error}</span>
                </div>
              )}
            </div>

            <div className="flex items-center justify-end gap-2 px-5 py-4 border-t border-gray-200 dark:border-gray-800">
              {appClientId && configured.get(active.slug) && (
                <div className="flex flex-1 flex-wrap gap-3 text-xs">
                  {configured.get(active.slug)!.enabled && (
                    <button type="button" disabled={saving} onClick={() => changeEntry(active, true)} className="text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 disabled:opacity-40">
                      Switch off for this app
                    </button>
                  )}
                  <button type="button" disabled={saving} onClick={() => changeEntry(active, false)} className="text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 disabled:opacity-40">
                    Remove - use the tenant connector
                  </button>
                </div>
              )}
              <button type="button" onClick={() => setActive(null)} disabled={saving} className="rounded-md px-3 py-2 text-sm text-gray-600 dark:text-gray-400 hover:bg-gray-100 dark:hover:bg-gray-800">
                Cancel
              </button>
              <button
                type="button"
                onClick={save}
                disabled={saving || loading}
                className="inline-flex items-center gap-2 rounded-md bg-blue-600 hover:bg-blue-700 px-4 py-2 text-sm font-medium text-white disabled:opacity-60"
              >
                {saving && <Loader2 className="w-4 h-4 animate-spin" />}
                {configured.get(active.slug)?.enabled ? "Update" : "Save & enable"}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
