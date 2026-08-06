'use client';
import { useGGIDAuth } from '@ggid/sdk-react/useGGIDAuth';
import { ERPLayout } from './ERPLayout';
import Forbidden403 from './Forbidden403';

export function PermissionGate({ perm, children }) {
  const { user, hasPermission } = useGGIDAuth();
  if (!hasPermission(perm)) return <ERPLayout user={user}><Forbidden403 perm={perm} /></ERPLayout>;
  return <>{children}</>;
}
