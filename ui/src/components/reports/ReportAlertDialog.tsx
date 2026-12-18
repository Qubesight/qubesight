// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Reports -> "Alert" (and Alerts -> Report alerts -> Edit): builds a scheduled definition from a report that raises an alert when its condition is met.
// Compact window: condition, time range, schedule, severity, recipients; "Try now" runs the report once for the selected range and shows whether the alert
// would fire (it does not open an alert or write a record). The report and filters are stored as a snapshot as they were when "Alert" was pressed.

import React, { useEffect, useMemo, useState } from 'react';
import { useI18n } from '@/i18n';
import { Btn, Field, Modal, NumInput, Select, TextInput, apiCall, apiCallRaw, fmtTime } from '@/components/assurance/shared';
import { Disclosure } from '@/components/assurance/Disclosure';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import {
  AGGS, CHANGE_WINDOWS, COND_KINDS, GROUP_KINDS, SEVERITIES, emptyAlertDraft, useReportAlertText,
  type AlertPrefill, type BacktestWindow, type RACondition, type RASchedule, type RAWindow, type ReportAlert,
} from '@/components/reports/reportAlert';

const EMAIL_RE = /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/;
const BASE = '/api/v1/assurance/report-alerts';
const WINDOW_KINDS: RAWindow['kind'][] = ['last', 'since_previous_run', 'today', 'previous_day', 'previous_week', 'previous_month'];

type Channel = { id: string; name: string; type: string; enabled: boolean };
type TestResult = {
  window_from: string; window_to: string; count: number; count_exact: boolean; would_fire: boolean;
  value?: number; groups_met?: number; note?: string; columns?: string[];
};
type BacktestResult = { windows: BacktestWindow[]; alerts: number; evaluated: number };

function parseRecipients(raw: string): { list: string[]; bad: string } {
  const list = raw.split(/[\s,;]+/).map((x) => x.trim()).filter(Boolean);
  return { list: Array.from(new Set(list)), bad: list.find((x) => !EMAIL_RE.test(x)) || '' };
}

export default function ReportAlertDialog({
  open,
  onClose,
  prefill,
  existing,
  zone,
  mailOK,
  reportLabel,
  onSaved,
  tryOnly = false,
}: {
  open: boolean;
  onClose: () => void;
  /** New alert: the report and filters on the report screen. */
  prefill?: AlertPrefill | null;
  /** Editing: the saved alert. */
  existing?: ReportAlert | null;
  zone: string;
  mailOK: boolean;
  /** Displayed report name (localized); falls back to report_name. */
  reportLabel?: string;
  onSaved: (a: ReportAlert, created: boolean) => void;
  /** Test only (analyst, DBA): "Try now" and "Test backwards" work; there is no saving and no recipients. */
  tryOnly?: boolean;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const text = useReportAlertText();
  const [d, setD] = useState<ReportAlert>(() => emptyAlertDraft(zone));
  const [rcpt, setRcpt] = useState('');
  const [channels, setChannels] = useState<Channel[]>([]);
  const [preview, setPreview] = useState<{ upcoming: string[]; window_from?: string; window_to?: string } | null>(null);
  const [test, setTest] = useState<TestResult | null>(null);
  const [testErr, setTestErr] = useState('');
  const [testing, setTesting] = useState(false);
  const [testCols, setTestCols] = useState<string[]>([]);
  const [bt, setBt] = useState<BacktestResult | null>(null);
  const [btErr, setBtErr] = useState('');
  const [btRunning, setBtRunning] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const shownReport = reportLabel || (locale === 'en' && existing?.report_name_en) || existing?.report_name || prefill?.label || prefill?.report_name || '';

  // The draft is rebuilt every time the dialog opens.
  useEffect(() => {
    if (!open) return;
    if (existing) {
      setD(existing);
      setRcpt((existing.mail_recipients || []).join(', '));
    } else if (prefill) {
      const base = emptyAlertDraft(zone);
      setD({
        ...base,
        report_name: prefill.report_name,
        params: prefill.params,
        search: prefill.search,
        columns: prefill.columns,
        sort_column: prefill.sort_column || 'time',
        sort_order: prefill.sort_order || 'DESC',
        name: t('reportAlert.dialog.nameDefault', { report: prefill.label || prefill.report_name }),
      });
      setRcpt('');
    }
    setTest(null);
    setTestErr('');
    setBt(null);
    setBtErr('');
    setError('');
  }, [open, existing, prefill, zone, t]);

  // Notification channels (only admins and auditors can read them; if unreadable the list is hidden).
  useEffect(() => {
    if (!open || tryOnly) return;
    let alive = true;
    void apiCall<{ channels: Channel[] }>('GET', '/api/v1/assurance/notifications/channels').then((r) => {
      if (alive && r.ok) setChannels((r.data?.channels || []).filter((c) => c.enabled));
    });
    return () => {
      alive = false;
    };
  }, [open, tryOnly]);

  // Schedule preview: next run and first window come from the server's calculation.
  useEffect(() => {
    if (!open) return;
    if (d.schedule.kind === 'weekly' && !(d.schedule.weekdays || []).length) {
      setPreview(null);
      return;
    }
    const h = setTimeout(async () => {
      const r = await apiCall<{ upcoming: string[]; window_from?: string; window_to?: string }>('POST', `${BASE}/preview`, { schedule: d.schedule, window: d.window, time_zone: d.time_zone || zone });
      setPreview(r.ok ? r.data : null);
    }, 250);
    return () => clearTimeout(h);
  }, [open, d.schedule, d.window, d.time_zone, zone]);

  const update = (patch: Partial<ReportAlert>) => setD((p) => ({ ...p, ...patch }));
  const setSchedule = (patch: Partial<RASchedule>) => setD((p) => ({ ...p, schedule: { ...p.schedule, ...patch } }));
  const setWindow = (patch: Partial<RAWindow>) => {
    clearResults();
    setD((p) => ({ ...p, window: { ...p.window, ...patch } }));
  };
  const needThreshold = d.condition.kind === 'more_than' || d.condition.kind === 'less_than';
  const isValue = d.condition.kind === 'value_above' || d.condition.kind === 'value_below';
  const isChange = d.condition.kind === 'change_pct';
  const groupable = GROUP_KINDS.includes(d.condition.kind);
  const perGroup = groupable && d.condition.group_column !== undefined;
  // When the condition or range changes, an old test result must not look like it belongs to the new setting.
  const clearResults = () => {
    setTest(null);
    setTestErr('');
    setBt(null);
    setBtErr('');
  };
  const setCond = (patch: Partial<RACondition>) => {
    clearResults();
    setD((p) => ({ ...p, condition: { ...p.condition, ...patch } }));
  };
  // Column suggestions: the report's selected columns and the columns returned by the last test.
  const colOptions = useMemo(() => Array.from(new Set([...(d.columns || []), ...testCols])), [d.columns, testCols]);
  const changeKind = (k: RACondition['kind']) => {
    const c: RACondition = { kind: k };
    if (k === 'more_than') c.threshold = d.condition.threshold ?? 100;
    if (k === 'less_than') c.threshold = d.condition.threshold || 1;
    if (k === 'value_above' || k === 'value_below') Object.assign(c, { column: d.condition.column || '', agg: d.condition.agg || 'max', value: d.condition.value ?? 100 });
    if (k === 'change_pct') Object.assign(c, { pct: d.condition.pct || 50, direction: d.condition.direction || 'any' });
    if (GROUP_KINDS.includes(k) && d.condition.group_column !== undefined) Object.assign(c, { group_column: d.condition.group_column, group_cap: d.condition.group_cap || 10 });
    clearResults();
    update({ condition: c });
  };

  const missing = (): string => {
    if (!d.name.trim()) return t('reportAlert.dialog.missingName');
    if (d.schedule.kind === 'weekly' && !(d.schedule.weekdays || []).length) return t('reportAlert.dialog.missingDays');
    if (needThreshold && !(Number(d.condition.threshold) >= (d.condition.kind === 'less_than' ? 1 : 0))) return t('reportAlert.dialog.missingThreshold');
    if (isValue && (!(d.condition.column || '').trim() || !Number.isFinite(Number(d.condition.value)))) return t('reportAlert.dialog.missingValue');
    if (isChange && !(Number(d.condition.pct) >= 1)) return t('reportAlert.dialog.missingPct');
    if (isChange && !CHANGE_WINDOWS.includes(d.window.kind)) return t('reportAlert.dialog.changeWindow');
    if (perGroup && !(d.condition.group_column || '').trim()) return t('reportAlert.dialog.missingGroup');
    const { bad } = parseRecipients(rcpt);
    if (bad) return t('reportAlert.dialog.invalidEmail', { v: bad });
    return '';
  };

  const body = (): ReportAlert => {
    const c: RACondition = { ...d.condition };
    if (!perGroup) {
      delete c.group_column;
      delete c.group_cap;
    }
    return { ...d, condition: c, mail_recipients: parseRecipients(rcpt).list, time_zone: d.time_zone || zone };
  };

  const runBacktest = async () => {
    const m = missing();
    if (m) {
      setError(m);
      return;
    }
    setError('');
    setBtRunning(true);
    setBt(null);
    setBtErr('');
    const r = await apiCallRaw('POST', `${BASE}/backtest`, { ...body(), windows: 6 }, 120000, { maxRetries: 0 });
    setBtRunning(false);
    if (r.ok) setBt(r.json as BacktestResult);
    else setBtErr((locale === 'en' ? r.json?.error_en : r.json?.error) || r.json?.error || `HTTP ${r.status}`);
  };

  const runTest = async () => {
    const m = missing();
    if (m) {
      setError(m);
      return;
    }
    setError('');
    setTesting(true);
    setTest(null);
    setTestErr('');
    const r = await apiCallRaw('POST', `${BASE}/test`, body(), 120000, { maxRetries: 0 });
    setTesting(false);
    if (r.ok) {
      const tr = r.json as TestResult;
      setTest(tr);
      if (tr.columns?.length) setTestCols(tr.columns);
    }
    else setTestErr((locale === 'en' ? r.json?.error_en : r.json?.error) || r.json?.error || r.json?.detail || `HTTP ${r.status}`);
  };

  const save = async () => {
    const m = missing();
    if (m) {
      setError(m);
      return;
    }
    setSaving(true);
    setError('');
    const r = await apiCallRaw(d.id ? 'PUT' : 'POST', d.id ? `${BASE}/${d.id}` : BASE, body());
    setSaving(false);
    if (!r.ok || !r.json?.alert) {
      setError(r.json?.error || r.json?.detail || `HTTP ${r.status}`);
      return;
    }
    toast(t(d.id ? 'reportAlert.dialog.saved' : 'reportAlert.dialog.created'), 'success');
    onSaved(r.json.alert as ReportAlert, !d.id);
  };

  const days = [1, 2, 3, 4, 5, 6, 7];
  const every = d.schedule.every_minutes || 60;
  const everyHours = every >= 60 && every % 60 === 0;
  const nextText = preview?.upcoming?.[0] ? fmtTime(preview.upcoming[0]) : '';
  const countText = useMemo(() => (test ? text.rows(test.count, test.count_exact) : ''), [test, text]);

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={tryOnly ? t('reportAlert.dialog.titleTry') : d.id ? t('reportAlert.dialog.titleEdit') : t('reportAlert.dialog.titleNew')}
      footer={tryOnly ? (
        <Btn onClick={onClose} testId="report-alert-close">{t('common.close')}</Btn>
      ) : (
        <>
          <Btn onClick={onClose}>{t('reportAlert.dialog.cancel')}</Btn>
          <Btn variant="primary" onClick={save} loading={saving} testId="report-alert-save">
            {t(d.id ? 'reportAlert.dialog.save' : 'reportAlert.dialog.create')}
          </Btn>
        </>
      )}
    >
      <div data-testid="report-alert-dialog" className="space-y-3">
        <p className="text-xs text-muted">
          {t('reportAlert.dialog.report')}: <span className="font-medium text-foreground">{shownReport}</span>
        </p>
        <Field label={t('reportAlert.dialog.name')} required>
          <TextInput value={d.name} onChange={(e) => update({ name: e.target.value })} maxLength={200} data-testid="report-alert-name" />
        </Field>

        <div className="grid grid-cols-2 gap-3">
          <Field label={t('reportAlert.dialog.condition')} info={t('reportAlert.dialog.conditionInfo')}>
            <div className="flex gap-2">
              <Select
                value={d.condition.kind}
                onChange={(v) => changeKind(v as RACondition['kind'])}
                options={COND_KINDS.map((k) => ({ value: k, label: t(`reportAlert.condOpt.${k}`) }))}
              />
              {needThreshold && (
                <div className="w-24 shrink-0">
                  <NumInput value={d.condition.threshold ?? 0} min={d.condition.kind === 'less_than' ? 1 : 0} onChange={(n) => setCond({ threshold: n })} />
                </div>
              )}
            </div>
          </Field>
          <Field label={t('reportAlert.dialog.severity')}>
            <Select value={d.severity} onChange={(v) => update({ severity: v })} options={SEVERITIES.map((s) => ({ value: s, label: t(`assurance.severity.${s}`) }))} />
          </Field>
        </div>

        {isValue && (
          <div className="grid grid-cols-3 gap-3" data-testid="report-alert-value-row">
            <Field label={t('reportAlert.dialog.column')} info={t('reportAlert.dialog.columnInfo')} required>
              <TextInput value={d.condition.column || ''} onChange={(e) => setCond({ column: e.target.value })} list="ra-cols" maxLength={128} data-testid="report-alert-column" />
            </Field>
            <Field label={t('reportAlert.dialog.agg')}>
              <Select value={d.condition.agg || 'max'} onChange={(v) => setCond({ agg: v as RACondition['agg'] })} options={AGGS.map((a) => {
                  const l = t(`reportAlert.agg.${a}`);
                  return { value: a, label: l.charAt(0).toLocaleUpperCase(locale === 'en' ? 'en-US' : 'tr-TR') + l.slice(1) };
                })} />
            </Field>
            <Field label={t('reportAlert.dialog.value')}>
              <NumInput value={d.condition.value ?? 0} step={0.01} onChange={(n) => setCond({ value: n })} />
            </Field>
          </div>
        )}
        {isChange && (
          <div className="grid grid-cols-2 gap-3" data-testid="report-alert-change-row">
            <Field label={t('reportAlert.dialog.pct')} info={t('reportAlert.dialog.pctInfo')}>
              <NumInput value={d.condition.pct ?? 50} min={1} max={100000} onChange={(n) => setCond({ pct: n })} />
            </Field>
            <Field label={t('reportAlert.dialog.direction')}>
              <Select value={d.condition.direction || 'any'} onChange={(v) => setCond({ direction: v as RACondition['direction'] })} options={(['any', 'up', 'down'] as const).map((k) => ({ value: k, label: t(`reportAlert.dir.${k}`) }))} />
            </Field>
          </div>
        )}
        <datalist id="ra-cols">
          {colOptions.map((c) => (
            <option key={c} value={c} />
          ))}
        </datalist>

        <div className="grid grid-cols-2 gap-3">
          <Field label={t('reportAlert.dialog.window')} info={t('reportAlert.dialog.windowInfo')}>
            <div className="flex gap-2">
              <Select
                value={d.window.kind}
                onChange={(v) => setD((p) => ({ ...p, window: v === 'last' ? { kind: 'last', amount: p.window.amount || 24, unit: p.window.unit || 'hours' } : { kind: v as RAWindow['kind'] } }))}
                options={WINDOW_KINDS.map((k) => ({ value: k, label: k === 'last' ? t('reportAlert.dialog.winLast') : t(`reportAlert.win.${k}`) }))}
              />
            </div>
          </Field>
          {d.window.kind === 'last' ? (
            <Field label={t('reportAlert.dialog.amount')}>
              <div className="flex gap-2">
                <div className="w-20 shrink-0">
                  <NumInput value={d.window.amount ?? 1} min={1} onChange={(n) => setWindow({ amount: n })} />
                </div>
                <Select value={d.window.unit || 'hours'} onChange={(v) => setWindow({ unit: v as RAWindow['unit'] })} options={(['minutes', 'hours', 'days'] as const).map((u) => ({ value: u, label: t(`reportAlert.win.${u}`) }))} />
              </div>
            </Field>
          ) : (
            <div />
          )}
        </div>

        <div className="grid grid-cols-2 gap-3">
          <Field label={t('reportAlert.dialog.schedule')} info={t('reportAlert.dialog.scheduleInfo')}>
            <Select
              value={d.schedule.kind}
              onChange={(v) => setD((p) => ({ ...p, schedule: v === 'interval' ? { kind: 'interval', every_minutes: 60, hour: 0, minute: 0 } : { kind: v as RASchedule['kind'], weekdays: v === 'weekly' ? [1, 2, 3, 4, 5] : undefined, hour: p.schedule.hour || 8, minute: p.schedule.minute || 0 } }))}
              options={[
                { value: 'daily', label: t('reportAlert.dialog.schedDaily') },
                { value: 'weekly', label: t('reportAlert.dialog.schedWeekly') },
                { value: 'interval', label: t('reportAlert.dialog.schedInterval') },
              ]}
            />
          </Field>
          {d.schedule.kind === 'interval' ? (
            <Field label={t('reportAlert.dialog.every')}>
              <div className="flex gap-2">
                <div className="w-20 shrink-0">
                  <NumInput
                    value={everyHours ? every / 60 : every}
                    min={everyHours ? 1 : 5}
                    onChange={(n) => setSchedule({ every_minutes: Number.isFinite(n) ? (everyHours ? n * 60 : n) : 0 })}
                  />
                </div>
                <Select
                  value={everyHours ? 'hours' : 'minutes'}
                  onChange={(v) => setSchedule({ every_minutes: v === 'hours' ? Math.max(1, Math.round(every / 60)) * 60 : Math.max(5, everyHours ? every : every) })}
                  options={[{ value: 'minutes', label: t('reportAlert.win.minutes') }, { value: 'hours', label: t('reportAlert.win.hours') }]}
                />
              </div>
            </Field>
          ) : (
            <Field label={t('reportAlert.dialog.at')}>
              <TextInput
                type="time"
                value={`${String(d.schedule.hour).padStart(2, '0')}:${String(d.schedule.minute).padStart(2, '0')}`}
                onChange={(e) => {
                  const [h, m] = e.target.value.split(':').map(Number);
                  if (Number.isFinite(h) && Number.isFinite(m)) setSchedule({ hour: h, minute: m });
                }}
              />
            </Field>
          )}
        </div>
        {d.schedule.kind === 'weekly' && (
          <div className="flex flex-wrap gap-1.5" role="group" aria-label={t('reportDelivery.editor.weekdays')}>
            {days.map((n) => {
              const on = (d.schedule.weekdays || []).includes(n);
              return (
                <button
                  key={n}
                  type="button"
                  aria-pressed={on}
                  onClick={() => setSchedule({ weekdays: on ? (d.schedule.weekdays || []).filter((x) => x !== n) : [...(d.schedule.weekdays || []), n].sort() })}
                  className={`px-2 py-1 rounded-md border text-xs font-medium cursor-pointer ${on ? 'bg-surface-2 border-border-strong text-foreground' : 'bg-background border-border text-muted hover:text-foreground'}`}
                >
                  {t(`reportDelivery.dayShort.${n - 1}`)}
                </button>
              );
            })}
          </div>
        )}
        <p className="text-xs text-muted" data-testid="report-alert-zone">
          {t('reportAlert.zoneNote', { zone: d.time_zone || zone })}
          {nextText && ` · ${t('reportAlert.dialog.next', { time: nextText })}`}
          {preview?.window_from && preview?.window_to && ` · ${t('reportAlert.dialog.windowOf', { from: fmtTime(preview.window_from), to: fmtTime(preview.window_to) })}`}
        </p>

        {!tryOnly && (<>
        <Field label={t('reportAlert.dialog.recipients')} info={t('reportAlert.dialog.recipientsInfo')}>
          <TextInput value={rcpt} onChange={(e) => setRcpt(e.target.value)} placeholder={t('reportAlert.dialog.recipientsPh')} data-testid="report-alert-recipients" />
        </Field>
        {!mailOK && parseRecipients(rcpt).list.length > 0 && <p className="text-xs text-warning">{t('reportAlert.dialog.mailMissing')}</p>}
        {channels.length > 0 && (
          <Field label={t('reportAlert.dialog.channels')} info={t('reportAlert.dialog.channelsInfo')}>
            <div className="flex flex-wrap gap-x-4 gap-y-1">
              {channels.map((c) => (
                <label key={c.id} className="inline-flex items-center gap-1.5 text-xs text-foreground cursor-pointer">
                  <input
                    type="checkbox"
                    checked={d.channel_ids.includes(c.id)}
                    onChange={(e) => update({ channel_ids: e.target.checked ? [...d.channel_ids, c.id] : d.channel_ids.filter((x) => x !== c.id) })}
                  />
                  {c.name}
                </label>
              ))}
            </div>
          </Field>
        )}
        </>)}

        {!d.id && !tryOnly && (
          <label className="inline-flex items-center gap-1.5 text-xs text-foreground cursor-pointer" data-testid="report-alert-create-paused">
            <input type="checkbox" checked={!d.enabled} onChange={(e) => update({ enabled: !e.target.checked })} />
            {t('reportAlert.dialog.createPaused')}
            <InfoHint text={t('reportAlert.dialog.createPausedInfo')} />
          </label>
        )}

        <Disclosure kind="advanced" className="mt-1">
          <div className="grid grid-cols-3 gap-3">
            <Field label={t('reportAlert.dialog.policy')} info={t('reportAlert.dialog.policyInfo')}>
              <Select
                value={d.policy}
                onChange={(v) => update({ policy: v as ReportAlert['policy'] })}
                options={[{ value: 'state_change', label: t('reportAlert.dialog.policyState') }, { value: 'every_time', label: t('reportAlert.dialog.policyEvery') }]}
              />
            </Field>
            <Field label={t('reportAlert.dialog.sample')} info={t('reportAlert.dialog.sampleInfo')}>
              <NumInput value={d.sample_rows} min={0} max={20} onChange={(n) => update({ sample_rows: Number.isFinite(n) ? n : 0 })} />
            </Field>
            <Field label={t('reportAlert.dialog.failures')} info={t('reportAlert.dialog.failuresInfo')}>
              <NumInput value={d.fail_threshold} min={1} max={20} onChange={(n) => update({ fail_threshold: Number.isFinite(n) ? n : 3 })} />
            </Field>
          </div>
          {groupable && (
            <div className="grid grid-cols-3 gap-3 mt-2 items-end" data-testid="report-alert-group-row">
              <label className="inline-flex items-center gap-1.5 text-xs text-foreground cursor-pointer pb-2">
                <input
                  type="checkbox"
                  checked={perGroup}
                  onChange={(e) => setCond(e.target.checked ? { group_column: d.condition.group_column || '', group_cap: d.condition.group_cap || 10 } : { group_column: undefined, group_cap: undefined })}
                  data-testid="report-alert-per-group"
                />
                {t('reportAlert.dialog.perGroup')}
                <InfoHint text={t('reportAlert.dialog.perGroupInfo')} />
              </label>
              {perGroup && (
                <>
                  <Field label={t('reportAlert.dialog.groupColumn')}>
                    <TextInput value={d.condition.group_column || ''} onChange={(e) => setCond({ group_column: e.target.value })} list="ra-cols" maxLength={128} data-testid="report-alert-group-column" />
                  </Field>
                  <Field label={t('reportAlert.dialog.groupCap')} info={t('reportAlert.dialog.groupCapInfo')}>
                    <NumInput value={d.condition.group_cap ?? 10} min={1} max={50} onChange={(n) => setCond({ group_cap: Number.isFinite(n) ? n : 10 })} />
                  </Field>
                </>
              )}
            </div>
          )}
        </Disclosure>

        <div className="flex flex-wrap items-center gap-2 pt-1">
          <Btn onClick={runTest} loading={testing} testId="report-alert-test">
            {t('reportAlert.dialog.testNow')}
          </Btn>
          <InfoHint text={t('reportAlert.dialog.testInfo')} side="top" />
          {testing && <span className="text-xs text-muted">{t('reportAlert.dialog.testing')}</span>}
          <Btn onClick={runBacktest} loading={btRunning} testId="report-alert-backtest">
            {t('reportAlert.dialog.backtest')}
          </Btn>
          <InfoHint text={t('reportAlert.dialog.backtestInfo')} side="top" />
          {test && (
            <span className={`text-xs ${test.would_fire ? 'text-warning font-medium' : 'text-foreground'}`} data-testid="report-alert-test-result" role="status">
              {t(test.would_fire ? 'reportAlert.dialog.testFires' : 'reportAlert.dialog.testQuiet', { from: fmtTime(test.window_from), to: fmtTime(test.window_to), count: countText })}
              {test.value !== undefined && ` ${t('reportAlert.dialog.testValue', { v: text.num(test.value) })}`}
              {perGroup && ` ${t('reportAlert.dialog.testGroups', { n: test.groups_met ?? 0 })}`}
              {test.note === 'no_baseline' && ` ${t('reportAlert.note.no_baseline')}`}
            </span>
          )}
          {testErr && <span className="text-xs text-danger" role="alert">{testErr}</span>}
          {btErr && <span className="text-xs text-danger" role="alert">{btErr}</span>}
        </div>
        {bt && (
          <div data-testid="report-alert-backtest-result" className="max-h-40 overflow-auto rounded-md border border-border">
            <p className="px-2 py-1 text-xs text-foreground border-b border-border" role="status">
              {t('reportAlert.dialog.backtestSummary', { n: bt.windows.length, alerts: bt.alerts })}
            </p>
            <table className="w-full text-xs">
              <thead>
                <tr className="text-muted text-left">
                  <th className="px-2 py-1 font-medium">{t('reportAlert.history.window')}</th>
                  <th className="px-2 py-1 font-medium">{t('reportAlert.history.rows')}</th>
                  <th className="px-2 py-1 font-medium">{t('reportAlert.dialog.value')}</th>
                  <th className="px-2 py-1 font-medium">{t('reportAlert.history.result')}</th>
                </tr>
              </thead>
              <tbody>
                {bt.windows.map((w) => (
                  <tr key={w.run_at} className="border-t border-border">
                    <td className="px-2 py-1 whitespace-nowrap">{fmtTime(w.window_from)} – {fmtTime(w.window_to)}</td>
                    <td className="px-2 py-1">{w.error || w.note === 'skipped' ? '—' : text.rows(w.count, w.count_exact)}</td>
                    <td className="px-2 py-1">{w.value !== undefined && w.value !== null ? text.num(w.value) : w.groups_met ? t('reportAlert.dialog.testGroups', { n: w.groups_met }) : '—'}</td>
                    <td className={`px-2 py-1 ${w.error ? 'text-danger' : w.would_alert ? 'text-warning font-medium' : ''}`}>
                      {w.error
                        ? (locale === 'en' ? w.error_en : w.error) || w.error
                        : w.note === 'skipped'
                          ? t('reportAlert.note.skipped')
                          : w.would_alert
                            ? t('reportAlert.dialog.btAlert')
                            : w.condition_met
                              ? t('reportAlert.dialog.btSteady')
                              : w.note === 'no_baseline'
                                ? t('reportAlert.note.no_baseline')
                                : t('reportAlert.dialog.btQuiet')}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {error && <p className="text-xs text-danger" role="alert" data-testid="report-alert-error">{error}</p>}
      </div>
    </Modal>
  );
}
