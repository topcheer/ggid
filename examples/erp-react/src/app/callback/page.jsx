'use client';
import { Suspense, useEffect } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { useGGIDAuth } from '@ggid/sdk-react/useGGIDAuth';

function CallbackHandler() {
  const router = useRouter();
  const params = useSearchParams();
  const { handleOAuthCallback } = useGGIDAuth();

  useEffect(() => {
    const code = params.get('code');
    const state = params.get('state');
    if (!code) { router.push('/login'); return; }

    handleOAuthCallback(code, state ?? undefined).then(success => {
      if (success) router.push('/dashboard');
      else router.push('/login');
    }).catch(() => router.push('/login'));
  }, [router, params, handleOAuthCallback]);

  return (
    <div style={{ display: 'flex', justifyContent: 'center', alignItems: 'center', height: '100vh', fontFamily: 'system-ui' }}>
      <p>Processing login...</p>
    </div>
  );
}

export default function CallbackPage() {
  return (
    <Suspense fallback={<div>Loading...</div>}>
      <CallbackHandler />
    </Suspense>
  );
}
