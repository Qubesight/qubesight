// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { ShieldAlert, X } from 'lucide-react';
import Notice from '@/components/ui/Notice';
import Button from '@/components/ui/Button';
import { useI18n } from '@/i18n';
import { NETWORK_ERROR_EVENT } from '@/lib/netwatch';

const WINDOW_MS = 60_000;
const THRESHOLD = 2;
const CHUNK_RELOAD_KEY = 'qubesight-chunk-reload';

/**
 * When requests to the server fail at network level (over HTTPS most often because the web certificate the browser accepted has changed),
 * a notice above every page says why and what to do. A page chunk that cannot load (ChunkLoadError) reloads the page once instead of leaving
 * the "Application error" screen.
 */
export default function CertTrustBanner() {
  const { t } = useI18n();
  const [visible, setVisible] = useState(false);
  const [dismissed, setDismissed] = useState(false);

  useEffect(() => {
    let hits: number[] = [];
    const onNetErr = () => {
      const now = Date.now();
      hits = hits.filter((x) => now - x < WINDOW_MS).concat(now);
      if (hits.length >= THRESHOLD && navigator.onLine !== false) setVisible(true);
    };
    const onError = (e: ErrorEvent | PromiseRejectionEvent) => {
      const err = 'reason' in e ? e.reason : e.error;
      const name = (err && (err as Error).name) || '';
      const msg = (err && (err as Error).message) || ('message' in e ? e.message : '') || '';
      if (name !== 'ChunkLoadError' && !/Loading chunk|Failed to load chunk/i.test(msg)) return;
      onNetErr();
      try {
        const last = Number(sessionStorage.getItem(CHUNK_RELOAD_KEY) || 0);
        if (Date.now() - last > WINDOW_MS) {
          sessionStorage.setItem(CHUNK_RELOAD_KEY, String(Date.now()));
          window.location.reload();
        }
      } catch {
        /* without storage the page is not reloaded, so it cannot loop */
      }
    };
    window.addEventListener(NETWORK_ERROR_EVENT, onNetErr);
    window.addEventListener('error', onError);
    window.addEventListener('unhandledrejection', onError);
    return () => {
      window.removeEventListener(NETWORK_ERROR_EVENT, onNetErr);
      window.removeEventListener('error', onError);
      window.removeEventListener('unhandledrejection', onError);
    };
  }, []);

  if (!visible || dismissed) return null;
  const https = typeof window !== 'undefined' && window.location.protocol === 'https:';
  return (
    <Notice variant="strip" tone="warn" className="mx-4 mt-3 lg:mx-6">
      <div className="flex items-start gap-3">
        <Notice tone="warn" icon={ShieldAlert} role="alert" testId="cert-trust-banner" className="flex-1">
          <span className="block font-medium">{t('tls.netBanner.title')}</span>
          <span className="block text-muted">{https ? t('tls.netBanner.bodyHttps') : t('tls.netBanner.bodyHttp')}</span>
        </Notice>
        <Button size="sm" variant="secondary" onClick={() => window.location.reload()}>{t('tls.netBanner.reload')}</Button>
        <Button size="icon-sm" variant="ghost" aria-label={t('tls.netBanner.dismiss')} title={t('tls.netBanner.dismiss')} onClick={() => setDismissed(true)} icon={<X className="h-4 w-4" />} />
      </div>
    </Notice>
  );
}
