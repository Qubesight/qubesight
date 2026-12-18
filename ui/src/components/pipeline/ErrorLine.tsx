// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Error line: when the server does not answer (502/503/504, upstream_unavailable) a readable sentence + small detail + "Try again"; otherwise the message.

import React from 'react';
import { RotateCw } from 'lucide-react';
import { useI18n } from '@/i18n';
import Notice from '@/components/ui/Notice';
import { isServerDown, serverDownDetail } from './friendlyError';

export default function ErrorLine({ err, onRetry, className = '' }: { err: string | null | undefined; onRetry?: () => void; className?: string }) {
  const { t } = useI18n();
  if (!err) return null;
  if (!isServerDown(err)) return <Notice tone="danger" role="alert" size="xs" className={className}>{err}</Notice>;
  return (
    <div className={`space-y-1 ${className}`} role="alert" data-testid="server-down">
      <Notice tone="warn" role="status" size="xs">{t('pipeWiz.select.serverDown')}</Notice>
      <p className="flex items-center gap-2 text-xs text-muted">
        <span className="font-mono">{serverDownDetail(err)}</span>
        {onRetry && (
          <button type="button" onClick={onRetry} className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-border text-foreground hover:border-primary cursor-pointer" data-testid="server-down-retry">
            <RotateCw className="w-3 h-3" aria-hidden /> {t('pipeWiz.select.retry')}
          </button>
        )}
      </p>
    </div>
  );
}
