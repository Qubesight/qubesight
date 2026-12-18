// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { ArrowUpRight, Download, FileCheck2, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import { regulationLabel } from '@/lib/regulations';
import { SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { ErrorBox, Loc, PageShell, RefreshButton, Select, Status, apiGet, fmtRelative, fmtTime, useApi, useLoc } from '@/components/assurance/shared';

interface ScoreFact {
  label: Loc;
  value: string;
  /** English value when the value depends on the language; otherwise `value` is shown in both languages. */
  value_en?: string;
  /** Set when the fact is a point in time (RFC 3339): shown with the shared date formatter in the display time zone, never `value` raw. */
  at?: string;
}
interface ScoreLink {
  label: Loc;
  path: string;
}
interface ScoreItem {
  id: string;
  group: string;
  question: Loc;
  status: Status;
  answer: Loc;
  facts: ScoreFact[];
  gaps: Loc[];
  links: ScoreLink[];
  regulations: string[];
}
interface GroupScore {
  id: string;
  title: Loc;
  pass: number;
  warn: number;
  fail: number;
  info: number;
}
interface Scorecard {
  generated_at: string;
  items: ScoreItem[];
  groups: GroupScore[];
  pass: number;
  warn: number;
  fail: number;
  info: number;
  score: number;
  errors?: Record<string, string>;
}

/** What the question list shows: the attention set (warn + fail), everything, or one status picked from a KPI tile. */
type Show = 'attention' | 'all' | Status;

const scoreTone = (score: number) => (score >= 80 ? 'success' : score >= 50 ? 'warning' : 'danger');

function RegulationChips({ regs, max }: { regs: string[]; max?: number }) {
  const { t, locale } = useI18n();
  const shown = max ? regs.slice(0, max) : regs;
  const rest = regs.length - shown.length;
  return (
    <span className="inline-flex max-w-full flex-wrap gap-1">
      {shown.map((r) => (
        <StatusBadge key={r} tone="neutral" dot={false} label={regulationLabel(r, locale)} />
      ))}
      {rest > 0 && <StatusBadge tone="neutral" dot={false} label={t('assurance.overview.moreRegs', { n: rest })} title={regs.slice(shown.length).map((r) => regulationLabel(r, locale)).join(', ')} />}
    </span>
  );
}

function QuestionDetail({ item }: { item: ScoreItem }) {
  const { t } = useI18n();
  const loc = useLoc();
  return (
    <div className="grid gap-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]" data-testid={`score-detail-${item.id}`}>
      <div className="min-w-0 space-y-3">
        <section>
          <h4 className="text-xs text-muted">{t('assurance.overview.detail.answer')}</h4>
          <p className="mt-1 text-sm leading-relaxed text-foreground">{loc(item.answer)}</p>
        </section>
        {item.gaps.length > 0 && (
          <section>
            <h4 className="text-xs text-muted">{t('assurance.overview.detail.gaps')}</h4>
            <div className="mt-1 space-y-1">
              {item.gaps.map((g, i) => (
                <Notice key={i} tone="warn" size="xs">{loc(g)}</Notice>
              ))}
            </div>
          </section>
        )}
        {item.links.length > 0 && (
          <section>
            <h4 className="text-xs text-muted">{t('assurance.overview.detail.links')}</h4>
            <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1">
              {item.links.map((l, i) => (
                <Link key={`${l.path}#${i}`} href={l.path} className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline">
                  {loc(l.label)} <ArrowUpRight className="h-3.5 w-3.5" aria-hidden="true" />
                </Link>
              ))}
            </div>
          </section>
        )}
      </div>
      <div className="min-w-0 space-y-3">
        {item.facts.length > 0 && (
          <section>
            <h4 className="text-xs text-muted">{t('assurance.overview.detail.facts')}</h4>
            <MetaList
              layout="grid"
              className="mt-1"
              items={item.facts.map((f) => ({ label: loc(f.label), value: f.at ? fmtTime(f.at) : loc({ tr: f.value, en: f.value_en || f.value }) }))}
            />
          </section>
        )}
        {item.regulations.length > 0 && (
          <section>
            <h4 className="text-xs text-muted">{t('assurance.overview.detail.regulations')}</h4>
            <div className="mt-1">
              <RegulationChips regs={item.regulations} />
            </div>
          </section>
        )}
      </div>
    </div>
  );
}

export default function AssuranceOverviewPage() {
  const { t, locale } = useI18n();
  // Evidence pack: the HTML pack in the UI language is the primary action; the other language and the signed JSON sit in the menu.
  const packLang = locale === 'en' ? 'en' : 'tr';
  const otherLang = packLang === 'en' ? 'tr' : 'en';
  // The signed evidence pack is an Enterprise capability (audit_export).
  const evidenceOn = useCapabilities().hasCapability('audit_export');
  const loc = useLoc();
  const { data, loading, error, reload } = useApi<Scorecard>('/api/v1/assurance/overview', 60000);
  const [show, setShow] = useState<Show | null>(null);
  const [area, setArea] = useState('');
  const [q, setQ] = useState('');
  const [open, setOpen] = useState<Set<string>>(new Set());
  const seen = useRef<Set<string>>(new Set());

  // A failing question opens expanded the first time it shows up (later reloads keep whatever the user closed or opened).
  useEffect(() => {
    if (!data?.items) return;
    const add = data.items.filter((i) => !seen.current.has(i.id) && i.status === 'fail').map((i) => i.id);
    data.items.forEach((i) => seen.current.add(i.id));
    if (add.length) setOpen((s) => new Set([...s, ...add]));
  }, [data]);

  const items = useMemo(() => data?.items ?? [], [data]);
  const attention = useMemo(() => items.filter((i) => i.status === 'warn' || i.status === 'fail').length, [items]);
  // The list starts with what needs attention; with nothing to attend to it shows every question.
  const effective: Show = show ?? (attention > 0 ? 'attention' : 'all');
  const groupTitle = useMemo(() => new Map((data?.groups ?? []).map((g) => [g.id, loc(g.title)])), [data, loc]);
  const groupOrder = useMemo(() => new Map((data?.groups ?? []).map((g, i) => [g.id, i])), [data]);

  const rows = useMemo(() => {
    const needle = q.trim().toLocaleLowerCase(locale);
    return items
      .filter((i) => (effective === 'all' ? true : effective === 'attention' ? i.status === 'warn' || i.status === 'fail' : i.status === effective))
      .filter((i) => !area || i.group === area)
      .filter((i) => !needle || loc(i.question).toLocaleLowerCase(locale).includes(needle))
      .map((i, n) => ({ i, n }))
      // Server order inside an area, areas in the server's order.
      .sort((a, b) => (groupOrder.get(a.i.group) ?? 0) - (groupOrder.get(b.i.group) ?? 0) || a.n - b.n)
      .map((x) => x.i);
  }, [items, effective, area, q, loc, locale, groupOrder]);

  // "Refresh" asks the server to recompute the scorecard (refresh=1), then reloads it.
  const reloadFresh = () => {
    void apiGet('/api/v1/assurance/overview?refresh=1').finally(() => void reload());
  };
  const toggle = (id: string) =>
    setOpen((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const cols: Column<ScoreItem>[] = [
    { key: 'question', header: t('assurance.overview.col.question'), render: (r) => <span className="font-medium text-foreground">{loc(r.question)}</span> },
    { key: 'area', header: t('assurance.overview.col.area'), className: 'w-[17%] text-muted', render: (r) => groupTitle.get(r.group) ?? r.group },
    {
      key: 'status',
      header: t('assurance.overview.col.status'),
      className: 'w-px whitespace-nowrap',
      render: (r) => <StatusBadge tone={statusTone(r.status)} label={t(`assurance.status.${r.status}`)} />,
    },
    { key: 'regs', header: t('assurance.overview.col.regulations'), className: 'w-[24%]', render: (r) => <RegulationChips regs={r.regulations} max={2} /> },
    {
      key: 'link',
      header: t('assurance.overview.col.link'),
      className: 'w-[15%]',
      render: (r) =>
        r.links[0] ? (
          <Link href={r.links[0].path} onClick={(e) => e.stopPropagation()} className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline">
            <span className="truncate">{loc(r.links[0].label)}</span>
            <ArrowUpRight className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          </Link>
        ) : (
          '—'
        ),
    },
  ];

  const kpiCount = (s: Status, n: number) => ({
    value: n,
    onClick: () => setShow(effective === s ? null : s),
    active: effective === s,
    testId: `assurance-kpi-${s}`,
  });

  return (
    <PageShell
      icon={ShieldCheck}
      title={t('assurance.overview.title')}
      subtitle={t('assurance.overview.subtitle')}
      actions={
        <>
          {evidenceOn && (
            <a
              href={`/api/v1/assurance/evidence?format=html&lang=${packLang}`}
              target="_blank"
              rel="noreferrer"
              data-testid="assurance-evidence"
              className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground hover:bg-primary-hover"
            >
              <FileCheck2 className="h-3.5 w-3.5" aria-hidden="true" /> {t('assurance.overview.evidence')}
            </a>
          )}
          <RefreshButton onClick={reloadFresh} loading={loading} />
          {evidenceOn && (
            <RowActions
              testId="assurance-evidence-more"
              menuLabel={t('assurance.overview.evidenceMore')}
              items={[
                { id: 'compliance', label: t('compliance.title'), icon: FileCheck2, href: '/assurance/audit?tab=compliance' },
                {
                  id: 'pack-other',
                  label: otherLang === 'en' ? t('assurance.overview.evidenceEn') : t('assurance.overview.evidenceTr'),
                  icon: FileCheck2,
                  onSelect: () => window.open(`/api/v1/assurance/evidence?format=html&lang=${otherLang}`, '_blank', 'noreferrer'),
                },
                { id: 'json', label: t('assurance.overview.evidenceJson'), icon: Download, href: '/api/v1/assurance/evidence?format=json&download=1', download: true },
              ]}
            />
          )}
        </>
      }
    >
      {loading && !data ? (
        <div className="space-y-3" data-testid="assurance-overview-skeleton">
          <SkeletonPanelFrame titleWidth="w-40"><SkeletonRows rows={2} cols={5} /></SkeletonPanelFrame>
          <SkeletonPanelFrame titleWidth="w-48"><SkeletonRows rows={6} cols={4} /></SkeletonPanelFrame>
        </div>
      ) : error && !data ? (
        <ErrorBox error={error} onRetry={reload} />
      ) : data ? (
        <div className="space-y-3">
          <KpiRow className="grid-cols-2 md:grid-cols-5" testId="assurance-kpis">
            <Kpi
              label={t('assurance.overview.score')}
              value={<span data-testid="assurance-score">{data.score}</span>}
              delta={{ text: t('assurance.overview.outOf') }}
              tone={scoreTone(data.score)}
              sub={t('assurance.overview.generated', { t: fmtRelative(data.generated_at) })}
              title={t('assurance.overview.generated', { t: fmtTime(data.generated_at) })}
            />
            <Kpi label={t('assurance.status.pass')} {...kpiCount('pass', data.pass)} />
            <Kpi label={t('assurance.status.warn')} tone={data.warn > 0 ? 'warning' : 'default'} {...kpiCount('warn', data.warn)} />
            <Kpi label={t('assurance.status.fail')} tone={data.fail > 0 ? 'danger' : 'default'} {...kpiCount('fail', data.fail)} />
            <Kpi label={t('assurance.status.info')} {...kpiCount('info', data.info)} />
          </KpiRow>

          <section aria-label={t('assurance.overview.groups')} className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-5" data-testid="assurance-areas">
            {data.groups.map((g) => {
              const total = g.pass + g.warn + g.fail + g.info;
              const pct = (n: number) => `${(n / (total || 1)) * 100}%`;
              const on = area === g.id;
              return (
                <Card
                  key={g.id}
                  onClick={() => setArea(on ? '' : g.id)}
                  testId={`assurance-area-${g.id}`}
                  className={`px-3 py-2.5 pr-8 ${on ? '!border-primary bg-primary/5' : ''}`}
                >
                  <span className="block text-sm font-medium leading-snug text-foreground">{loc(g.title)}</span>
                  <span className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1">
                    <span className="text-xs tabular-nums text-muted">{t('assurance.overview.areaMet', { p: g.pass, n: total })}</span>
                    {g.fail > 0 && <StatusBadge tone="danger" label={t('assurance.overview.areaCount', { s: t('assurance.status.fail'), n: g.fail })} />}
                    {g.warn > 0 && <StatusBadge tone="warn" label={t('assurance.overview.areaCount', { s: t('assurance.status.warn'), n: g.warn })} />}
                  </span>
                  <span className="mt-1.5 flex h-1.5 overflow-hidden rounded-sm bg-surface-2" aria-hidden="true">
                    <span className="bg-success" style={{ width: pct(g.pass) }} />
                    <span className="bg-warning" style={{ width: pct(g.warn) }} />
                    <span className="bg-danger" style={{ width: pct(g.fail) }} />
                  </span>
                </Card>
              );
            })}
          </section>

          {data.errors && Object.keys(data.errors).length > 0 && (
            <Notice tone="warn" role="status" testId="assurance-partial">
              {t('assurance.overview.partial', { n: Object.keys(data.errors).length })}
            </Notice>
          )}

          <Toolbar
            search={{ value: q, onChange: setQ, placeholder: t('assurance.overview.search'), label: t('assurance.overview.search'), testId: 'assurance-search' }}
            segmented={
              <SegmentedFilter
                label={t('assurance.overview.filterShow')}
                value={effective}
                onChange={(id) => setShow(id as Show)}
                testId="assurance-filter"
                options={[
                  { id: 'attention', label: t('assurance.overview.filterAttention'), count: attention },
                  { id: 'all', label: t('assurance.overview.filterAll'), count: items.length },
                ]}
              />
            }
            filters={
              <Select
                value={area}
                onChange={setArea}
                ariaLabel={t('assurance.overview.area')}
                testId="assurance-area-filter"
                className="!w-56"
                options={[{ value: '', label: t('assurance.overview.areaAll') }, ...data.groups.map((g) => ({ value: g.id, label: loc(g.title) }))]}
              />
            }
          />

          <div className="rounded-lg border border-border bg-surface" data-testid="assurance-categories">
            <DataTable
              columns={cols}
              rows={rows}
              rowKey={(r) => r.id}
              rowTestId={(r) => `score-${r.id}`}
              rowId={(r) => `score-${r.id}`}
              onRowClick={(r) => toggle(r.id)}
              rowLabel={(r) => loc(r.question)}
              rowDetail={{ open: (r) => open.has(r.id), render: (r) => <QuestionDetail item={r} /> }}
              emptyTitle={effective === 'attention' && !q && !area ? t('assurance.overview.allGood') : t('assurance.overview.noMatch')}
              ariaLabel={t('assurance.overview.title')}
            />
          </div>
        </div>
      ) : null}
    </PageShell>
  );
}
