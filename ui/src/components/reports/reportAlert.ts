// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Report alert: types and human-readable text helpers. Server contract: internal/api/report_alert*.go and apidocs 49-report-alerts.yaml.

import { useCallback } from 'react';
import { useI18n } from '@/i18n';
import { fmtDecimal } from '@/lib/format';

export type ParamItem = { key: string; value: string };

export type RAWindow = {
  kind: 'last' | 'since_previous_run' | 'today' | 'previous_day' | 'previous_week' | 'previous_month';
  amount?: number;
  unit?: 'minutes' | 'hours' | 'days';
};
export type RASchedule = { kind: 'interval' | 'daily' | 'weekly'; every_minutes?: number; weekdays?: number[]; hour: number; minute: number };
export type RACondKind = 'empty' | 'not_empty' | 'more_than' | 'less_than' | 'value_above' | 'value_below' | 'change_pct';
export type RAAgg = 'sum' | 'avg' | 'min' | 'max';
/** Condition (numeric column, percent change, per-group alert; docs/REPORT_BASED_ALERTS.md). */
export type RACondition = {
  kind: RACondKind;
  threshold?: number;
  column?: string;
  agg?: RAAgg;
  value?: number;
  pct?: number;
  direction?: 'up' | 'down' | 'any';
  group_column?: string;
  group_cap?: number;
};
export const COND_KINDS: RACondKind[] = ['not_empty', 'empty', 'more_than', 'less_than', 'value_above', 'value_below', 'change_pct'];
export const AGGS: RAAgg[] = ['max', 'sum', 'avg', 'min'];
/** Conditions for which a per-group alert is available. */
export const GROUP_KINDS: RACondKind[] = ['not_empty', 'more_than', 'value_above', 'value_below'];
/** Windows (of equal length) for which percent change is available. */
export const CHANGE_WINDOWS = ['last', 'previous_day', 'previous_week'];

export type ReportAlert = {
  id: number;
  name: string;
  report_name: string;
  /** English name of the built-in report (written by the server). */
  report_name_en?: string;
  has_definition?: boolean;
  snapshot_state?: 'same' | 'changed' | 'deleted' | 'builtin' | 'unknown';
  params: ParamItem[];
  search: string;
  columns: string[];
  sort_column: string;
  sort_order: string;
  group_by?: string;
  window: RAWindow;
  schedule: RASchedule;
  time_zone: string;
  condition: RACondition;
  severity: string;
  channel_ids: string[];
  mail_recipients: string[];
  mail_recipient_count?: number;
  sample_rows: number;
  policy: 'state_change' | 'every_time';
  fail_threshold: number;
  enabled: boolean;
  snooze_until?: string;
  created_by?: string;
  next_run_at?: string;
  last_run_at?: string;
  last_status?: string;
  last_state?: string;
  last_error?: string;
  last_count?: number;
  last_count_exact?: boolean;
  last_value?: number;
  consecutive_failures?: number;
  firing?: boolean;
  running?: boolean;
  open_alerts?: number;
  upcoming?: string[];
};

export type ReportAlertRun = {
  id: number;
  trigger: string;
  triggered_by: string;
  started_at: string;
  finished_at?: string;
  status: string;
  window_from?: string;
  window_to?: string;
  row_count: number;
  count_exact: boolean;
  condition_met: boolean;
  state: string;
  alert_ref?: number;
  duration_ms: number;
  error?: string;
  value?: number;
  groups_met?: number;
  note?: string;
};

export type BacktestWindow = {
  run_at: string;
  window_from: string;
  window_to: string;
  count: number;
  count_exact: boolean;
  value?: number;
  condition_met: boolean;
  would_alert: boolean;
  groups_met?: number;
  note?: string;
  error?: string;
  error_en?: string;
};

export type ReportAlertMeta = {
  alerts: ReportAlert[];
  time_zone: string;
  mail_configured: boolean;
  limits: Record<string, number>;
};

/** Initial values coming from the report screen's "Alert" action (report and filters; the snapshot is taken on the server). */
export type AlertPrefill = {
  report_name: string;
  params: ParamItem[];
  search: string;
  columns: string[];
  sort_column?: string;
  sort_order?: string;
  /** Report name as shown in the window (localized display name); falls back to report_name. */
  label?: string;
};

const pad = (n: number) => String(n).padStart(2, '0');

/** Human-readable summaries of an alert definition (condition, window, schedule, row count). */
export function useReportAlertText() {
  const { t, locale } = useI18n();
  const num = useCallback((n: number) => fmtDecimal(n, 2), [locale]);
  const cond = useCallback(
    (c: RACondition) => {
      let s: string;
      if (c.kind === 'value_above' || c.kind === 'value_below') {
        s = t(`reportAlert.cond.${c.kind}Text`, { col: c.column || '?', agg: t(`reportAlert.agg.${c.agg || 'max'}`), n: num(c.value ?? 0) });
      } else if (c.kind === 'change_pct') {
        s = t(`reportAlert.cond.change_${c.direction || 'any'}`, { n: num(c.pct ?? 0) });
      } else {
        s = t(`reportAlert.cond.${c.kind}`, { n: c.threshold ?? 0 });
      }
      return c.group_column ? `${s} · ${t('reportAlert.cond.perGroup', { col: c.group_column })}` : s;
    },
    [t, num],
  );
  const window = useCallback(
    (w: RAWindow) => (w.kind === 'last' ? t('reportAlert.win.last', { n: w.amount ?? 1, unit: t(`reportAlert.win.${w.unit || 'hours'}${(w.amount ?? 1) === 1 ? 'One' : ''}`) }) : t(`reportAlert.win.${w.kind}`)),
    [t],
  );
  const schedule = useCallback(
    (s: RASchedule) => {
      if (s.kind === 'interval') {
        const m = s.every_minutes || 0;
        const hours = m >= 60 && m % 60 === 0;
        const n = hours ? m / 60 : m;
        return t('reportAlert.sched.interval', { n, unit: t(`${hours ? 'reportAlert.sched.hours' : 'reportAlert.sched.minutes'}${n === 1 ? 'One' : ''}`) });
      }
      const time = `${pad(s.hour)}:${pad(s.minute)}`;
      if (s.kind === 'daily') return t('reportDelivery.describe.daily', { time });
      const days = [...(s.weekdays || [])].sort((a, b) => a - b);
      if (days.length === 7) return t('reportDelivery.describe.weekdaysAll', { time });
      if (days.join(',') === '1,2,3,4,5') return t('reportDelivery.describe.weekdaysWork', { time });
      return t('reportDelivery.describe.weekly', { days: days.map((d) => t(`reportDelivery.dayNames.${d - 1}`)).join(', '), time });
    },
    [t],
  );
  const rows = useCallback(
    (n: number, exact = true) => (exact ? (n === 1 ? t('reportAlert.rows.one') : t('reportAlert.rows.count', { n })) : t('reportAlert.rows.atLeast', { n })),
    [t],
  );
  return { cond, window, schedule, rows, num };
}

export const SEVERITIES = ['critical', 'high', 'medium', 'low', 'info'] as const;

export function emptyAlertDraft(zone: string): ReportAlert {
  return {
    id: 0,
    name: '',
    report_name: '',
    params: [],
    search: '',
    columns: [],
    sort_column: 'time',
    sort_order: 'DESC',
    window: { kind: 'last', amount: 24, unit: 'hours' },
    schedule: { kind: 'daily', hour: 8, minute: 0 },
    time_zone: zone,
    condition: { kind: 'not_empty' },
    severity: 'high',
    channel_ids: [],
    mail_recipients: [],
    sample_rows: 5,
    policy: 'state_change',
    fail_threshold: 3,
    enabled: true,
  };
}
