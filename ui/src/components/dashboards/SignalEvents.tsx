// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Security -> detection category "New behaviour" / "Threat rule hit": the signals of the dashboard window, in the same paged layout as
// the other categories' event lists. A signal is one SQL pattern (literals replaced by ?) of one user or application: the row shows how
// often it ran, first and last seen and its servers; opening the row shows a sample SQL and, for new behaviour, the nearest known pattern.
// The window rule lives on the server: new behaviour counts when first seen inside the window, a rule hit when its activity overlaps it.

import React, { useEffect, useState } from 'react';
import { ChevronDown, ChevronLeft, ChevronRight, ShieldOff } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { DashEmpty, fmtNum, fmtDashTime } from '@/components/dashboards/shared';
import { useI18n } from '@/i18n';
import { fmtFixed } from '@/lib/format';
import { apiMessageText } from '@/lib/apiError';
import { FalsePositiveForm } from '@/components/dashboards/FalsePositiveForm';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';

export type SignalKind = 'new_template' | 'rule';

interface SignalRow {
  kind: SignalKind;
  rule_id?: string;
  rule_name?: string;
  entity_kind: 'user' | 'program';
  entity: string;
  template_hash: string;
  template: string;
  sample_sql: string;
  verb: string;
  assets: string[];
  severity: 'high' | 'medium' | 'low' | 'info';
  distance?: number;
  nearest_template?: string;
  first_seen: string;
  last_seen: string;
  events: number;
}

export function SignalEvents({ kind, rangeQuery, pageSize = 50, canFeedback = false, onChanged }: { kind: SignalKind; rangeQuery: string; pageSize?: number; canFeedback?: boolean; onChanged?: () => void }) {
  const { t } = useI18n();
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState(0);
  const [severity, setSeverity] = useState('');
  const [open, setOpen] = useState<number | null>(null);
  const [data, setData] = useState<{ total: number; signals: SignalRow[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);

  useEffect(() => { setPage(0); setOpen(null); }, [kind, rangeQuery, severity]);
  useEffect(() => {
    let cancelled = false;
    const qs = new URLSearchParams(rangeQuery.replace(/^&/, ''));
    qs.set('kind', kind);
    qs.set('limit', String(pageSize));
    qs.set('offset', String(page * pageSize));
    if (severity) qs.set('severity', severity);
    setLoading(true);
    setError(null);
    fetch(`/api/v1/analysis/signals?${qs.toString()}`, { credentials: 'same-origin' })
      .then(async (r) => {
        const body = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(apiMessageText(body) || `HTTP ${r.status}`);
        return body;
      })
      .then((body) => { if (!cancelled) setData({ total: Number(body.total) || 0, signals: Array.isArray(body.signals) ? body.signals : [] }); })
      .catch((e: unknown) => { if (!cancelled) setError(e instanceof Error ? e.message : String(e)); })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
  }, [kind, rangeQuery, severity, page, pageSize, reload]);

  const total = data?.total || 0;
  const pages = Math.max(1, Math.ceil(total / pageSize));
  return (
    <div className="space-y-2" data-testid={`signal-events-${kind}`}>
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted">
        <SegmentedFilter
          label={t('dashSec.sig.severity')}
          value={severity || 'all'}
          onChange={(v) => setSeverity(v === 'all' ? '' : v)}
          testId="signal-severity"
          options={[{ id: 'all', label: t('dashSec.sig.severityAll') }, ...(['high', 'medium', 'low', 'info'] as const).map((s) => ({ id: s, label: t(`dashSec.sig.sev.${s}`) }))]}
        />
        <div className="flex items-center gap-2">
          <span className="tabular-nums">{t('dashSec.sig.total', { n: fmtNum(total) })}</span>
          {loading && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
          <button type="button" disabled={page === 0 || loading} onClick={() => setPage((p) => Math.max(0, p - 1))} aria-label={t('miscUi.dataTable.prevPage')}
            className="p-1 rounded border border-border hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronLeft className="w-3.5 h-3.5" /></button>
          <span className="tabular-nums">{page + 1} / {pages}</span>
          <button type="button" disabled={page + 1 >= pages || loading} onClick={() => setPage((p) => p + 1)} aria-label={t('miscUi.dataTable.nextPage')}
            className="p-1 rounded border border-border hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronRight className="w-3.5 h-3.5" /></button>
        </div>
      </div>
      {error && <p className="text-xs text-danger">{error}</p>}
      <ul className="divide-y divide-border rounded-lg border border-border">
        {(data?.signals || []).map((s, i) => {
          const isOpen = open === i;
          return (
            <li key={`${s.entity_kind}|${s.entity}|${s.template_hash}|${s.rule_id || ''}`} className={`group text-xs ${isOpen ? 'bg-surface-2/40' : 'hover:bg-surface-2'}`} data-testid="signal-row">
              <div className="flex items-start gap-2 px-3 py-2">
                <button type="button" onClick={() => setOpen(isOpen ? null : i)} aria-expanded={isOpen} aria-label={t('dashSec.evDetails')}
                  className="mt-0.5 inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded text-muted group-hover:text-primary">
                  {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                </button>
                <div className="min-w-0 flex-1 cursor-pointer" onClick={() => setOpen(isOpen ? null : i)}>
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono font-medium tabular-nums text-foreground" title={t('dashSec.sig.lastSeen')}>{fmtDashTime(s.last_seen)}</span>
                    {s.events > 1 && <span className="rounded-full border border-border-strong px-1.5 font-medium tabular-nums text-foreground" title={t('dashSec.sig.eventsHint')}>×{fmtNum(s.events)}</span>}
                    <StatusBadge tone={statusTone(s.severity)} label={t(`dashSec.sig.sev.${s.severity}`)} />
                    {s.kind === 'rule' && s.rule_name && <StatusBadge tone="info" dot={false} label={s.rule_name} />}
                  </div>
                  <MetaList
                    className="mt-1 !gap-x-4 !gap-y-1"
                    items={([
                      [s.entity_kind === 'program' ? 'program' : 'user', s.entity],
                      ['servers', (s.assets || []).join(', ')],
                      ['verb', s.verb],
                      ['firstSeen', fmtDashTime(s.first_seen)],
                    ] as [string, string][]).filter(([, v]) => v).map(([k, v]) => ({ label: t(`dashSec.sig.${k}`), value: <span className="font-mono">{v}</span> }))}
                  />
                  <p className={`mt-1 font-mono text-foreground/90 break-all leading-relaxed ${isOpen ? '' : 'max-h-10 overflow-hidden'}`}>
                    {s.template || s.sample_sql || '—'}
                  </p>
                </div>
                <RowActions
                  menuLabel={t('dashAudit.inv.actions')}
                  testId="signal"
                  items={[{ id: 'signal-false-positive', label: t('dashSec.sig.fpAction'), icon: ShieldOff, hidden: !canFeedback, onSelect: () => setOpen(i) }]}
                />
              </div>
              {isOpen && (
                <div className="px-3 pb-2 pl-10">
                  <MetaList
                    layout="grid"
                    className="!text-xs"
                    items={([
                      ['sample', s.sample_sql],
                      ['nearest', s.kind === 'new_template' ? s.nearest_template || '' : ''],
                      ['distance', s.kind === 'new_template' && s.distance ? fmtFixed(s.distance, 2) : ''],
                      ['firstSeen', fmtDashTime(s.first_seen)],
                      ['lastSeen', fmtDashTime(s.last_seen)],
                      ['events', fmtNum(s.events)],
                    ] as [string, string][]).filter(([, v]) => v).map(([k, v]) => ({ label: t(`dashSec.sig.${k}`), value: <span className="font-mono break-all whitespace-pre-wrap">{v}</span> }))}
                  />
                  {canFeedback && <FalsePositiveForm target={{ kind: s.kind, rule_id: s.rule_id, entity_kind: s.entity_kind, entity: s.entity, template_hash: s.template_hash, template: s.template }} onDone={() => { setOpen(null); setReload((n) => n + 1); onChanged?.(); }} />}
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {!loading && !error && (data?.signals || []).length === 0 && <DashEmpty text={t('dashSec.catNoSamples')} />}
    </div>
  );
}
