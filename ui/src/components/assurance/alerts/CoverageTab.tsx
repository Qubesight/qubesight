// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Alerts -> Coverage: which operation raises an alert at which sensitivity level (matrix), whether it reaches a notification channel,
// and the special (non-object) conditions with the rules that cover them.

import React from 'react';
import { AlertTriangle, CheckCircle2, Mail, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { fmtNum } from '@/lib/format';
import { ErrorBox, Panel, useApi } from '../shared';
import { FIT_COL, FitPanel } from '../fit';

interface Cell {
  covered: boolean;
  conditional: boolean;
  rules: string[];
  rule_names: string[];
  /** English names in the same order as rule_names. */
  rule_names_en?: string[];
  conditional_rules: string[];
  conditional_rule_names?: string[];
  conditional_rule_names_en?: string[];
  delivering: boolean;
  alerts_30d: number;
}
interface Special {
  key: string;
  covered: boolean;
  rules: string[];
  rule_names: string[];
  rule_names_en?: string[];
  delivering: boolean;
  alerts_30d: number;
}
interface Coverage {
  levels: string[];
  ops: string[];
  matrix: Record<string, Record<string, Cell>>;
  specials: Special[];
  enabled_channels: number;
  sensitive_by_level: Record<string, number>;
}

// Rule names in the UI language: the English list when present (same order), else the stored name; without names, the rule ids.
function namesIn(locale: string, tr: string[] | null | undefined, en: string[] | null | undefined, ids?: string[] | null): string[] {
  const base = tr && tr.length ? tr : ids || [];
  return base.map((n, i) => (locale === 'en' && en?.[i] ? en[i] : n));
}

export default function CoverageTab() {
  const { t, locale } = useI18n();
  const { data, loading, error, reload } = useApi<Coverage>('/api/v1/assurance/alert-coverage');
  if (loading && !data) return <SkeletonPanel cards={4} rows={5} cols={7} testId="alert-coverage-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;

  const cell = (c: Cell, tip: string) => {
    if (c.covered && c.delivering) return <StatusBadge tone="ok" icon={Mail} label={t('assurance.alerts.cellAlways')} title={tip} testId="coverage-delivering" />;
    if (c.covered) return <StatusBadge tone="warn" icon={CheckCircle2} label={t('assurance.alerts.noChannel')} title={tip} />;
    if (c.conditional) return <StatusBadge tone="warn" icon={AlertTriangle} label={t('assurance.alerts.conditional')} title={tip} />;
    return <StatusBadge tone="danger" icon={XCircle} label={t('assurance.alerts.cellNone')} title={tip} />;
  };

  const specialColumns: Column<Special>[] = [
    { key: 'name', header: t('assurance.alerts.colCondition'), className: 'whitespace-nowrap font-medium', render: (x) => t(`assurance.alerts.special.${x.key}`) },
    { key: 'rules', header: t('assurance.alerts.colRules'), className: 'w-full text-muted', render: (x) => namesIn(locale, x.rule_names, x.rule_names_en).join(', ') || t('assurance.alerts.noRule') },
    {
      key: 'delivery',
      header: t('assurance.alerts.colDelivery'),
      render: (x) =>
        !x.covered ? (
          <StatusBadge tone="danger" label={t('assurance.alerts.noRule')} />
        ) : x.delivering ? (
          <StatusBadge tone="ok" icon={Mail} label={t('assurance.alerts.reachesChannel')} />
        ) : (
          <StatusBadge tone="warn" label={t('assurance.alerts.noChannel')} />
        ),
    },
    { key: 'alerts', header: t('assurance.alerts.colAlerts30'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (x) => fmtNum(x.alerts_30d) },
  ];

  return (
    <div className={FIT_COL}>
      <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-4" testId="coverage-kpis">
        <Kpi compact label={t('assurance.alerts.enabledChannels')} value={fmtNum(data.enabled_channels)} tone={data.enabled_channels > 0 ? 'success' : 'danger'} href="/settings?tab=notify" testId="coverage-kpi-channels" />
        {data.levels.map((lv) => (
          <Kpi compact key={lv} label={t('assurance.alerts.sensitiveObjects', { l: t(`assurance.severity.${lv}`) })} value={fmtNum(data.sensitive_by_level?.[lv] || 0)} />
        ))}
      </KpiRow>
      <Panel
        rule
        className="shrink-0"
        title={t('assurance.alerts.matrixTitle')}
        info={`${t('assurance.alerts.coverageIntro')} ${t('assurance.alerts.matrixHint')}`}
        guide="using/assurance/alerts/"
        bodyClassName="p-2"
      >
        <div className="overflow-x-auto">
          <table className="w-full border-collapse text-xs" data-testid="coverage-matrix">
            <thead>
              <tr className="border-b border-border-strong text-muted">
                <th className="px-2 py-2 text-left font-medium">{t('assurance.alerts.level')}</th>
                {data.ops.map((o) => (
                  <th key={o} className="px-2 py-2 font-medium">{o}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {data.levels.map((lv) => (
                <tr key={lv} className="border-b border-border last:border-0">
                  <td className="px-2 py-2 font-medium text-foreground">{t(`assurance.severity.${lv}`)}</td>
                  {data.ops.map((op) => {
                    const c = data.matrix[lv]?.[op];
                    if (!c) return <td key={op} />;
                    const tip = [
                      ...namesIn(locale, c.rule_names, c.rule_names_en),
                      ...namesIn(locale, c.conditional_rule_names, c.conditional_rule_names_en, c.conditional_rules).map((r) => `${r} (${t('assurance.alerts.conditional')})`),
                    ].join(', ');
                    return (
                      <td key={op} className="px-2 py-2 text-center">
                        {cell(c, tip)}
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Panel>
      <FitPanel title={t('assurance.alerts.specialsTitle')} bodyClassName="p-0" testId="coverage-specials">
        <DataTable stickyHeader columns={specialColumns} rows={data.specials} rowKey={(x) => x.key} rowTestId="coverage-special-row" />
      </FitPanel>
    </div>
  );
}
