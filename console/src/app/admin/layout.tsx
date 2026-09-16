"use client";

// (#792 R34) direct-link guard: the five platform-only admin pages
// (/admin/impersonate|secrets|key-rotation|backup|health - backends in
// rbac.go platformOnlyPaths) previously rendered fully for tenant admins
// who navigated by URL, dead-ending on 403s from every API call. The
// sidebar now hides the group (requiredScope "platform"); this layout
// covers the direct-link path. Pages under /admin that are NOT in the set
// (e.g. feature-flags, tenants) are unaffected.
import { usePathname } from "next/navigation";
import { PermissionGuard } from "@/components/PermissionGuard";

const PLATFORM_ONLY = new Set([
  "/admin/impersonate",
  "/admin/secrets",
  "/admin/key-rotation",
  "/admin/backup",
  "/admin/health",
]);

export default function AdminLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  const pathname = usePathname();
  if (PLATFORM_ONLY.has(pathname)) {
    return <PermissionGuard requiredScope="platform">{children}</PermissionGuard>;
  }
  return <>{children}</>;
}
