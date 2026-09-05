"use client";

import { useState } from "react";
import { useEffect } from "react";
import { ArrowLeft, KeyRound } from "lucide-react";
import { API_BASE_URL, DEFAULT_TENANT_ID } from "@/lib/api-config";
import { authHeader } from "@/lib/auth-helpers";

// (#345 R160) The password-reset email links here with ?token=..., but this
// route never existed: users clicked into a 404, the token expired unused,
// and every forgot-password user needed admin intervention - while the live
// POST /api/v1/auth/password/reset endpoint (http.go:206) had no consumer.
export default function ResetPasswordPage() {
  const [token, setToken] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [done, setDone] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const t = new URLSearchParams(window.location.search).get("token") || "";
    if (!t) {
      setError("Missing reset token. Please request a new password-reset email.");
    }
    setToken(t);
  }, []);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError("");
    if (!token) {
      setError("Missing reset token. Please request a new password-reset email.");
      return;
    }
    if (password.length < 8) {
      setError("Password must be at least 8 characters.");
      return;
    }
    if (password !== confirm) {
      setError("Passwords do not match.");
      return;
    }
    setLoading(true);
    try {
      const resp = await fetch(`${API_BASE_URL}/api/v1/auth/password/reset`, {
        method: "POST",
        headers: { ...authHeader(), "Content-Type": "application/json", "X-Tenant-ID": DEFAULT_TENANT_ID },
        body: JSON.stringify({ token, new_password: password }),
      });
      if (resp.ok) {
        setDone(true);
      } else {
        const data = await resp.json().catch(() => ({}));
        setError(
          typeof data.error === "string"
            ? data.error
            : data.error?.message || data.error?.code || data.message || "Reset failed (token may be expired).",
        );
      }
    } catch {
      setError("Network error - is the API running?");
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="flex min-h-screen items-center justify-center bg-gray-50 dark:bg-gray-950">
      <div className="w-full max-w-md">
        <div className="mb-8 text-center">
          <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-xl bg-brand-600 text-white text-xl font-bold">G</div>
          <h1 className="text-2xl font-bold dark:text-gray-100">Set a new password</h1>
        </div>

        <div className="rounded-xl border border-gray-200 bg-white p-8 shadow-sm dark:border-gray-700 dark:bg-gray-800">
          {done ? (
            <div className="text-center">
              <KeyRound className="mx-auto mb-3 h-10 w-10 text-brand-600" />
              <p className="text-sm text-gray-600 dark:text-gray-300">
                Password updated. You can now sign in with your new password.
              </p>
              <a href="/login" className="mt-6 flex items-center justify-center gap-1 text-sm text-brand-600 hover:underline focus:outline-none focus:ring-2 focus:ring-blue-500">
                <ArrowLeft className="h-4 w-4" /> Back to login
              </a>
            </div>
          ) : (
            <form onSubmit={handleSubmit} className="space-y-4">
              {error && (
                <div className="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-600 dark:border-red-800 dark:bg-red-950 dark:text-red-300" role="alert">
                  {error}
                </div>
              )}
              <div>
                <label htmlFor="new-password" className="mb-1 block text-sm font-medium text-gray-700 dark:text-gray-200">
                  New password
                </label>
                <input
                  id="new-password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  required
                  minLength={8}
                  autoComplete="new-password"
                  className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm dark:border-gray-600 dark:bg-gray-700 dark:text-gray-100"
                />
              </div>
              <div>
                <label htmlFor="confirm-password" className="mb-1 block text-sm font-medium text-gray-700 dark:text-gray-200">
                  Confirm new password
                </label>
                <input
                  id="confirm-password"
                  type="password"
                  value={confirm}
                  onChange={(e) => setConfirm(e.target.value)}
                  required
                  minLength={8}
                  autoComplete="new-password"
                  className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm dark:border-gray-600 dark:bg-gray-700 dark:text-gray-100"
                />
              </div>
              <button
                type="submit"
                disabled={loading || !token}
                className="w-full rounded-lg bg-brand-600 px-4 py-2 text-sm font-medium text-white disabled:opacity-50"
              >
                {loading ? "Setting password..." : "Set new password"}
              </button>
              <a href="/forgot-password" className="flex items-center justify-center gap-1 text-sm text-brand-600 hover:underline">
                <ArrowLeft className="h-4 w-4" /> Request a new reset email
              </a>
            </form>
          )}
        </div>
      </div>
    </div>
  );
}
