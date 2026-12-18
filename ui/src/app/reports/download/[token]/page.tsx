// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// E-mail download link of a scheduled report delivery. Requires a session (without one, sign-in returns to this address) and access to reports;
// the page only shows the file's info, and the download starts when the button is pressed (the download is written to the audit log).

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { useParams } from 'next/navigation';
import { Download, FileSpreadsheet, FileText, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { fmtFixed, fmtNum } from '@/lib/format';
import { formatShape } from '@/lib/timezone';
import { Skeleton } from '@/components/ui/Skeleton';
import { PageHeader } from '@/components/shell/PageShell';

type FileInfo = {
  file_name: string;
  content_type: string;
  size_bytes: number;
  created_at: string;
  expires_at: string;
  delivery_name: string;
  report_name: string;
  /** English name of the built-in report (report_name is a Turkish identifier; user reports do not have it). */
  report_name_en?: string;
  window_from?: string;
  window_to?: string;
  row_count: number;
};

function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${fmtFixed(n / 1024, 1)} KB`;
  return `${fmtFixed(n / 1024 / 1024, 1)} MB`;
}

export default function DeliveryDownloadPage() {
  const { t, locale } = useI18n();
  const params = useParams<{ token: string }>();
  const token = String(params?.token || '');
  const [info, setInfo] = useState<FileInfo | null>(null);
  const [state, setState] = useState<'loading' | 'ready' | 'missing'>('loading');
  const loc = locale === 'en' ? 'en-US' : 'tr-TR';
  const fmt = (v?: string) => (v ? formatShape(v, {}, loc) : '');

  useEffect(() => {
    if (!/^[0-9a-f]{64}$/.test(token)) {
      setState('missing');
      return;
    }
    let alive = true;
    void fetchWithRetry<FileInfo>(`/api/v1/reports/delivery-files/${token}/info`, { useCache: false, maxRetries: 0 }).then((res) => {
      if (!alive) return;
      if (res.ok && res.data) {
        setInfo(res.data);
        setState('ready');
      } else setState('missing');
    });
    return () => {
      alive = false;
    };
  }, [token]);

  const isPdf = info?.content_type.includes('pdf');
  const Icon = isPdf ? FileText : FileSpreadsheet;

  return (
    <div className="flex-1 flex flex-col h-screen max-h-screen overflow-hidden bg-background">
      <PageHeader icon={Download} title={t('reportDelivery.download.title')} />
      <div className="flex-1 overflow-y-auto p-5">
        <div className="max-w-xl mx-auto rounded-lg border border-border bg-surface p-5 space-y-4" data-testid="delivery-download">
          {state === 'loading' && (
            <div className="space-y-3" role="status" aria-label={t('reportDelivery.download.loading')}>
              <Skeleton className="h-4 w-2/3" />
              {Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="h-3 w-full" />)}
            </div>
          )}
          {state === 'missing' && (
            <div className="space-y-2" data-testid="delivery-download-missing">
              <div className="flex items-center gap-2 text-sm font-medium text-danger">
                <XCircle className="w-4 h-4" />
                {t('reportDelivery.download.notFound')}
              </div>
              <p className="text-sm text-muted">{t('reportDelivery.download.notFoundHint')}</p>
              <Link href="/reports" className="text-sm text-primary underline">
                {t('reportDelivery.download.toReports')}
              </Link>
            </div>
          )}
          {state === 'ready' && info && (
            <>
              <div className="flex items-center gap-3">
                <div className="min-w-0">
                  <div className="text-sm font-medium text-foreground break-all inline-flex items-center gap-2"><Icon className="w-4 h-4 text-muted shrink-0" />{info.file_name}</div>
                  <div className="text-xs text-muted">{fmtBytes(info.size_bytes)}</div>
                </div>
              </div>
              <dl className="text-sm border-t border-border">
                {[
                  [t('reportDelivery.download.delivery'), info.delivery_name],
                  [t('reportDelivery.download.report'), (locale === 'en' && info.report_name_en) || info.report_name],
                  [t('reportDelivery.download.period'), info.window_from && info.window_to ? `${fmt(info.window_from)} – ${fmt(info.window_to)}` : ''],
                  [t('reportDelivery.download.rows'), fmtNum(info.row_count)],
                  [t('reportDelivery.download.expires'), fmt(info.expires_at)],
                ]
                  .filter(([, v]) => v)
                  .map(([k, v]) => (
                    <div key={k} className="flex gap-3 py-2 border-b border-border">
                      <dt className="w-36 shrink-0 text-muted">{k}</dt>
                      <dd className="min-w-0 break-words text-foreground">{v}</dd>
                    </div>
                  ))}
              </dl>
              <a
                href={`/api/v1/reports/delivery-files/${token}`}
                className="inline-flex items-center gap-2 h-8 px-3 rounded-md bg-primary text-primary-foreground text-sm font-medium hover:bg-primary-hover"
                data-testid="delivery-download-button"
              >
                <Download className="w-4 h-4" />
                {t('reportDelivery.download.button')}
              </a>
              <p className="text-sm text-muted">{t('reportDelivery.download.audit')}</p>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
