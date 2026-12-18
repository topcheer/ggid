"use client";
//
// The social connectors an app owns (docs/design/social-connectors-per-app.md).
//
// The sign-ins of an app use its own entry for a provider when it has one, and
// the tenant connector otherwise - what every app did before. The forms are the
// tenant settings page's (SocialQuickSetup), pointed at the entries of this
// app; the tenant's list is handed along so that the page can say which
// providers the app takes from the tenant.
//
import { useCallback, useEffect, useState } from "react";
import { AlertCircle } from "lucide-react";
import { useApi } from "@/lib/api";
import { useTranslations } from "@/lib/i18n";
import SocialQuickSetup, { type IdPConfigSummary } from "@/app/settings/social-login/quick-setup";

// listOf reads a listing's answer: { configs: [...] }.
function listOf(answer: unknown): IdPConfigSummary[] {
  if (answer && typeof answer === "object" && Array.isArray((answer as { configs?: unknown }).configs)) {
    return (answer as { configs: IdPConfigSummary[] }).configs;
  }
  return [];
}

export default function ClientSocialConnectors({ clientId }: { clientId: string }) {
  const t = useTranslations();
  const { apiFetch, TENANT_ID } = useApi();
  const [own, setOwn] = useState<IdPConfigSummary[]>([]);
  const [tenantConfigs, setTenantConfigs] = useState<IdPConfigSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [ownAnswer, tenantAnswer] = await Promise.all([
        apiFetch(`/api/v1/tenants/${TENANT_ID}/clients/${clientId}/idp-config`),
        apiFetch(`/api/v1/tenants/${TENANT_ID}/idp-config`),
      ]);
      setOwn(listOf(ownAnswer));
      setTenantConfigs(listOf(tenantAnswer));
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to load the connectors of this app");
    } finally {
      setLoading(false);
    }
  }, [apiFetch, TENANT_ID, clientId]);

  useEffect(() => {
    load();
  }, [load]);

  return (
    <div>
      <h3 className="text-sm font-semibold dark:text-gray-200">{t("oauthClients.socialConnectors")}</h3>
      <p className="mb-3 mt-1 text-sm text-gray-500 dark:text-gray-400">{t("oauthClients.socialConnectorsHint")}</p>
      {error && (
        <div className="mb-3 flex items-start gap-2 rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-900 dark:bg-red-950/40 dark:text-red-300">
          <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
          <span>{error}</span>
        </div>
      )}
      <SocialQuickSetup
        tenantId={TENANT_ID}
        appClientId={clientId}
        configs={own}
        tenantConfigs={tenantConfigs}
        loading={loading}
        onChanged={load}
      />
    </div>
  );
}
