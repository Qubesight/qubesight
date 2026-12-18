// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Enterprise ingest sources (Event Hub, Kinesis, CloudWatch Logs) without a licence: when the trial or licence ends the worker pauses reading
// without loss (position / cursor does not advance, events wait at the source). The server returns the list read-only (header
// X-QubeSight-Capability-Disabled); add / edit / test / delete answer 501. This card says the sources are neither deleted nor broken, since
// when they are paused (paused_ingest of the licence status) and that they resume by themselves once a licence is installed.

import Link from 'next/link';
import { useEffect, useState } from 'react';
import { PauseCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { formatZonedDateTime } from '@/lib/timezone';

const CAP_OFF_HEADER = 'X-QubeSight-Capability-Disabled';

type IngestKind = 'eventhub' | 'kinesis' | 'cloudwatch';

// Whether the list answer says the capability is off: a newer server sends a read-only list with the header, an older one answers 501.
export function capabilityOff(res: Response): boolean {
  return !!res.headers.get(CAP_OFF_HEADER) || res.status === 501;
}

interface PausedRow {
  source: string;
  since: string;
}

// Worker label "<kind>:<name>" or "<kind>:<name>/<shard|log group>"; readers of one source share a line (earliest start wins).
function groupPaused(rows: PausedRow[], kind: IngestKind): Map<string, { since: string; readers: number }> {
  const out = new Map<string, { since: string; readers: number }>();
  for (const r of rows || []) {
    if (!r?.source?.startsWith(kind + ':')) continue;
    const rest = r.source.slice(kind.length + 1);
    const name = rest.includes('/') ? rest.slice(0, rest.indexOf('/')) : rest;
    const cur = out.get(name);
    if (!cur) out.set(name, { since: r.since, readers: 1 });
    else out.set(name, { since: r.since && r.since < cur.since ? r.since : cur.since, readers: cur.readers + 1 });
  }
  return out;
}

export default function LicensePausedNotice({ kind, names }: { kind: IngestKind; names: string[] }) {
  const { t } = useI18n();
  const [paused, setPaused] = useState<PausedRow[]>([]);

  useEffect(() => {
    let alive = true;
    const load = async () => {
      try {
        const res = await fetch('/api/v1/license', { signal: AbortSignal.timeout(10000) });
        if (!res.ok) return;
        const data = await res.json();
        if (alive) setPaused(Array.isArray(data?.paused_ingest) ? data.paused_ingest : []);
      } catch {
        /* if the licence status cannot be read only the start time is missing */
      }
    };
    void load();
    const iv = setInterval(load, 60000);
    return () => {
      alive = false;
      clearInterval(iv);
    };
  }, []);

  const byName = groupPaused(paused, kind);
  return (
    <div role="status" data-testid="license-paused-sources" className="max-w-5xl mx-auto mb-3 rounded-md border border-warning/40 p-4 flex items-start gap-3">
      <PauseCircle className="w-5 h-5 shrink-0 mt-0.5 text-warning" aria-hidden="true" />
      <div className="min-w-0 flex-1 space-y-1.5">
        <p className="text-sm font-semibold text-foreground">{t('licenseX.pausedSrc.title')}</p>
        <p className="text-xs text-muted leading-relaxed">{t('licenseX.pausedSrc.body', { where: t(`licenseX.pausedSrc.where.${kind}`) })}</p>
        {names.length > 0 && (
          <ul className="text-xs text-muted space-y-0.5" data-testid="license-paused-list">
            {names.map((n) => {
              const p = byName.get(n);
              return (
                <li key={n} className="flex flex-wrap gap-x-2">
                  <span className="font-semibold text-foreground">{n}</span>
                  <span>
                    {p
                      ? t('licenseX.pausedSrc.since', { t: formatZonedDateTime(p.since) }) + (p.readers > 1 ? ` · ${t('licenseX.pausedSrc.readers', { n: p.readers })}` : '')
                      : t('licenseX.pausedSrc.noRecord')}
                  </span>
                </li>
              );
            })}
          </ul>
        )}
        <Link href="/settings?tab=license" className="inline-block text-xs font-semibold text-primary hover:underline">
          {t('licenseX.pausedSrc.cta')} →
        </Link>
      </div>
    </div>
  );
}
