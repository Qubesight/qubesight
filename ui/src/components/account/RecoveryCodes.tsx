// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { Check, Copy, Download } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import { copyText, downloadText } from '@/lib/clipboard';

/**
 * One-time display of new recovery codes. The server keeps only their hashes, so the codes cannot be shown again once this closes: Finish
 * needs the "I saved them" box, and leaving the page asks first.
 */
export default function RecoveryCodes({
  codes,
  title,
  account,
  finishLabel,
  onFinish,
}: {
  codes: string[];
  title: string;
  account?: string;
  finishLabel: string;
  onFinish: () => void | Promise<void>;
}) {
  const { t } = useI18n();
  const [saved, setSaved] = useState(false);
  const [copied, setCopied] = useState<'ok' | 'fail' | ''>('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (saved) return;
    const warn = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = '';
    };
    // beforeunload only catches closing or reloading; an in-app link click navigates without a load and the codes would be lost silently.
    // Listen in the capture phase (before Next's own click handler) and stop the navigation if the user cancels.
    const guardLinks = (e: MouseEvent) => {
      if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const a = (e.target as Element | null)?.closest?.('a[href]') as HTMLAnchorElement | null;
      if (!a || (a.target && a.target !== '_self') || a.hasAttribute('download')) return;
      let url: URL;
      try {
        url = new URL(a.href, window.location.href);
      } catch {
        return;
      }
      if (url.origin === window.location.origin && url.pathname === window.location.pathname && url.search === window.location.search) return;
      if (!window.confirm(t('mfa.account.enroll.leaveConfirm'))) {
        e.preventDefault();
        e.stopPropagation();
        return;
      }
      window.removeEventListener('beforeunload', warn); // confirmed: no second prompt on a hard navigation
    };
    window.addEventListener('beforeunload', warn);
    document.addEventListener('click', guardLinks, true);
    return () => {
      window.removeEventListener('beforeunload', warn);
      document.removeEventListener('click', guardLinks, true);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [saved]);

  const copy = async () => {
    const ok = await copyText(codes.join('\n'));
    setCopied(ok ? 'ok' : 'fail');
    window.setTimeout(() => setCopied(''), 2500);
  };

  const download = () => {
    const lines = [
      t('mfa.account.enroll.codesFileTitle'),
      ...(account ? [`${t('mfa.account.enroll.codesFileAccount')}: ${account}`] : []),
      `${t('mfa.account.enroll.codesFileDate')}: ${new Date().toISOString()}`,
      t('mfa.account.enroll.codesFileNote'),
      '',
      ...codes,
      '',
    ];
    downloadText('qubesight-recovery-codes.txt', lines.join('\n'));
  };

  const finish = async () => {
    setBusy(true);
    try {
      await onFinish();
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-3" data-testid="mfa-recovery-codes">
      <h3 className="text-sm font-medium text-foreground">{title}</h3>
      <Notice tone="warn" role="alert">{t('mfa.account.enroll.codesWarn')}</Notice>
      <ul className="grid grid-cols-2 gap-2 p-3 rounded-md bg-surface-2 font-mono text-sm tracking-wider text-foreground select-all" data-testid="mfa-codes-list">
        {codes.map((c) => (
          <li key={c} data-testid="mfa-code-item" className="text-center py-1">
            {c}
          </li>
        ))}
      </ul>
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="secondary" icon={copied === 'ok' ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />} onClick={() => void copy()}>
          {copied === 'ok' ? t('mfa.account.enroll.copied') : t('mfa.account.enroll.codesCopy')}
        </Button>
        <Button variant="secondary" icon={<Download className="h-3.5 w-3.5" />} onClick={download}>
          {t('mfa.account.enroll.codesDownload')}
        </Button>
        {copied === 'fail' && <Notice tone="danger" size="xs" role="status">{t('mfa.account.enroll.copyFailed')}</Notice>}
      </div>
      <label className="flex items-start gap-2 text-sm text-foreground cursor-pointer">
        <input type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} data-testid="mfa-codes-saved" className="mt-0.5 accent-primary" />
        <span>{t('mfa.account.enroll.codesSaved')}</span>
      </label>
      <div>
        <Button type="button" variant="primary" onClick={() => void finish()} disabled={!saved || busy} loading={busy} data-testid="mfa-codes-finish">
          {finishLabel}
        </Button>
      </div>
    </div>
  );
}
