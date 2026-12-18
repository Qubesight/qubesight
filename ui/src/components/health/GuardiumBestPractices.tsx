// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { formatZonedDateTime } from '@/lib/timezone';
import { BookOpen, ExternalLink, RefreshCw, Wrench } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Modal, Panel } from '@/components/assurance/shared';

type TFunc = (key: string, params?: Record<string, string | number>) => string;

type CheckState = 'pass' | 'fail' | 'unknown';
type Toggle = { state: 'enabled' | 'disabled' | 'unknown' };
type Collector = { cm_ip: string; collector_host: string; collector_ip?: string; status: string; log_records: Toggle; inspect_data: Toggle; sample_status?: string; last_sample_at?: string; error?: string };
type Alerter = { cm_ip: string; host?: string; ip?: string; unit_type?: string; settings_status?: number; settings?: unknown; runtime_status?: number; runtime?: unknown; error?: string };
type Sample = { collected_at: string; cm_ip: string; collector_host: string; status: string; fields: Record<string, string> };
type Health = { collectors: Collector[]; alerters: Alerter[]; buffer_usage_history: Sample[]; collected_at: string };
type Check = { key: string; label: string; state: CheckState; detail: string; fix?: 'alerter' | 'engine' | 'collector' | 'buffer' };
type Device = { key: string; name: string; ip: string; type: string; cmIP: string; checks: Check[]; collector?: Collector };

function unwrap(value: unknown): unknown {
  for (let depth = 0; depth < 4; depth++) {
    if (typeof value === 'string') {
      const text = value.trim();
      if (!text.startsWith('{') && !text.startsWith('[')) return text;
      try { value = JSON.parse(text); continue; } catch { return text; }
    }
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      const object = value as Record<string, unknown>;
      const nested = object.Message ?? object.message;
      if (nested !== undefined) { value = nested; continue; }
    }
    break;
  }
  return value;
}

// Alerter setting (GuardAPI show_alerter_settings = GET /restAPI/alerter_settings). Guardium 12.2 returns JSON {"activeOnStart":true,"pollInterval":60},
// older versions return text ("Activate on startup: true / Polling interval: 60"). Fine if defined and started on startup; if start-on-startup is off,
// it needs fixing (the alerter does not run by itself after a restart). Both the JSON field names (activeOnStart, pollInterval) and the text form must be recognized,
type AlerterSettings = { state: CheckState; onStart?: boolean; poll?: string };
function alerterSettings(item: Alerter): AlerterSettings {
  if (!item.settings_status) return { state: 'unknown' };
  if (item.settings_status >= 400) return { state: 'fail' };
  const payload = unwrap(item.settings);
  let onStart: boolean | undefined;
  let poll: string | undefined;
  if (typeof payload === 'string') {
    const s = payload.match(/activate on startup\s*[:=]\s*(true|false)/i);
    const p = payload.match(/polling interval\s*[:=]\s*(\d+)/i);
    onStart = s ? s[1].toLowerCase() === 'true' : undefined;
    poll = p ? p[1] : undefined;
  } else if (payload && typeof payload === 'object') {
    const fields = Object.fromEntries(Object.entries(payload as Record<string, unknown>).map(([k, v]) => [k.toLowerCase(), v]));
    const raw = fields.activeonstart ?? fields.activateonstartup ?? fields.activeonstartup;
    onStart = typeof raw === 'boolean' ? raw : typeof raw === 'string' ? raw.toLowerCase() === 'true' : undefined;
    const p = fields.pollinterval ?? fields.pollinginterval;
    poll = p === undefined || p === null ? undefined : String(p);
  }
  if (onStart === undefined && poll === undefined) return { state: 'unknown' };
  return { state: onStart === false ? 'fail' : 'pass', onStart, poll };
}

function alerterRunning(item: Alerter): CheckState {
  if (!item.runtime_status) return 'unknown';
  if (item.runtime_status >= 400) return 'fail';
  const payload = unwrap(item.runtime);
  let status = '';
  if (typeof payload === 'string') status = payload;
  else if (payload && typeof payload === 'object') {
    const fields = payload as Record<string, unknown>;
    status = String(fields.alerterStatus ?? fields.status ?? fields.state ?? '');
  }
  if (/\b(running|started|up)\b/i.test(status)) return 'pass';
  if (/\b(stopped|down|failed|inactive|not running)\b/i.test(status)) return 'fail';
  return 'unknown';
}

const CHECK_TONE: Record<CheckState, BadgeTone> = { pass: 'ok', fail: 'danger', unknown: 'neutral' };

function collectorChecks(item: Collector, t: TFunc): Check[] {
  const online = /^(online|up|connected)$/i.test(item.status);
  const offline = /^(offline|down|disconnected)$/i.test(item.status);
  const toggle = (key: string, title: string, value: Toggle): Check => ({
    key, label: title, state: value.state === 'enabled' ? 'pass' : value.state === 'disabled' ? 'fail' : 'unknown',
    detail: value.state === 'enabled' ? t('healthC.practices.engineOn') : value.state === 'disabled' ? t('healthC.practices.engineOff') : t('healthC.practices.settingUnreadable'),
    fix: value.state === 'disabled' ? 'engine' : undefined,
  });
  return [
    { key: 'collector-online', label: t('healthC.practices.collectorAccess'), state: online ? 'pass' : offline ? 'fail' : 'unknown', detail: online ? t('healthC.practices.collectorOnline') : t('healthC.practices.collectorStatus', { status: item.status || t('healthC.practices.unknownShort') }), fix: offline ? 'collector' : undefined },
    toggle('log-records', t('healthC.practices.logRecords'), item.log_records),
    toggle('inspect-data', t('healthC.practices.inspectionEngine'), item.inspect_data),
  ];
}

function deviceBufferSamples(samples: Sample[], device: Device): Sample[] {
  return samples.filter((sample) => sample.cm_ip === device.cmIP && (sample.collector_host === device.name || sample.collector_host === device.ip) && sample.status === 'success');
}

/** One table row: a check of a device, or (with `summary`) the device itself standing for its group. */
interface Row { device: Device; check?: Check; state: CheckState }

export default function GuardiumBestPractices({ data, onFixEngine, onRefresh, refreshing = false, intervalMinutes, busyCM, lead }: {
  data: Health;
  onFixEngine: (cmIP: string) => void;
  onRefresh: () => Promise<void> | void;
  refreshing?: boolean;
  intervalMinutes: number;
  busyCM?: string;
  /** Health sub-view switch, drawn first in the toolbar row. */
  lead?: React.ReactNode;
}) {
  const { t } = useI18n();
  // Fixing the Inspection Engine setting is admin-only (the server returns 403 to analyst/DBA). The Buff Usage import lives in its own card.
  const { canConfigure } = useConfigAccess();
  const [search, setSearch] = useState('');
  const [filter, setFilter] = useState<'all' | CheckState>('all');
  const [guide, setGuide] = useState<{ device: Device; check: Check } | null>(null);
  const stateLabel = (state: CheckState) => (state === 'pass' ? t('healthC.practices.statePass') : state === 'fail' ? t('healthC.practices.stateFail') : t('healthC.practices.stateUnknown'));
  const typeLabel = (type: string) => (type === 'Collector' ? t('guardHealth.role.collector') : type);
  const devices = useMemo(() => {
    const rows: Device[] = data.alerters.map((item) => ({
      key: `${item.cm_ip}|${item.ip || item.host || item.cm_ip}|alerter`, name: item.host || item.ip || item.cm_ip,
      ip: item.ip || item.cm_ip, type: item.unit_type || 'Guardium', cmIP: item.cm_ip,
      checks: [
        (() => {
          const a = alerterSettings(item);
          const detail = a.state === 'pass' ? t('healthC.practices.alerterDefinedOk', { poll: a.poll || '—' })
            : a.onStart === false ? t('healthC.practices.alerterOnStartOff', { poll: a.poll || '—' })
              : item.error || t('healthC.practices.alerterDefinedFail');
          return { key: 'alerter-defined', label: t('healthC.practices.alerterDefined'), state: a.state, detail, fix: a.state === 'fail' ? 'alerter' as const : undefined };
        })(),
        { key: 'alerter-running', label: t('healthC.practices.alerterRunning'), state: alerterRunning(item), detail: alerterRunning(item) === 'pass' ? t('healthC.practices.alerterRunningOk') : item.error || t('healthC.practices.alerterRunningFail'), fix: alerterRunning(item) === 'fail' ? 'alerter' : undefined },
      ],
    }));
    const index = new Map<string, Device>();
    rows.forEach((row) => { index.set(`${row.cmIP}|${row.ip}`, row); index.set(`${row.cmIP}|${row.name}`, row); });
    data.collectors.forEach((item) => {
      const existing = index.get(`${item.cm_ip}|${item.collector_ip}`) || index.get(`${item.cm_ip}|${item.collector_host}`);
      if (existing) {
        existing.type = 'Collector';
        existing.collector = item;
        existing.checks.push(...collectorChecks(item, t));
        return;
      }
      rows.push({
        key: `${item.cm_ip}|${item.collector_ip || item.collector_host}|collector`, name: item.collector_host,
        ip: item.collector_ip || '', type: 'Collector', cmIP: item.cm_ip, checks: collectorChecks(item, t), collector: item,
      });
    });
    const checkedAt = Date.parse(data.collected_at);
    rows.forEach((device) => {
      const samples = deviceBufferSamples(data.buffer_usage_history, device);
      const latest = samples[samples.length - 1];
      const reportedAt = latest ? Date.parse(latest.collected_at) : NaN;
      const fresh = Number.isFinite(checkedAt) && Number.isFinite(reportedAt) && checkedAt - reportedAt <= 20 * 60 * 1000;
      device.checks.push({
        key: 'buffer-monitor', label: t('healthC.practices.bufferMonitor'),
        state: latest ? fresh ? 'pass' : 'fail' : 'unknown',
        detail: latest ? t(fresh ? 'healthC.practices.bufferFresh' : 'healthC.practices.bufferStale', { time: formatZonedDateTime(latest.collected_at) }) : t('healthC.practices.bufferNoReport'),
        fix: latest && !fresh ? 'buffer' : undefined,
      });
    });
    return rows;
  }, [data, t]);
  const checks = devices.flatMap((item) => item.checks);
  const count = (s: CheckState) => checks.filter((item) => item.state === s).length;
  const needle = search.toLocaleLowerCase();
  const rows: Row[] = devices
    .filter((item) => `${item.name} ${item.ip} ${item.cmIP} ${item.type}`.toLocaleLowerCase().includes(needle))
    .flatMap((device) => device.checks.filter((c) => filter === 'all' || c.state === filter).map((check) => ({ device, check, state: check.state })));
  const worst = (list: Row[]): CheckState => (list.some((r) => r.state === 'fail') ? 'fail' : list.every((r) => r.state === 'pass') ? 'pass' : 'unknown');

  const columns: Column<Row>[] = [
    {
      key: 'what',
      header: t('healthC.practices.colCheck'),
      render: (r, ctx) => ctx.group === 'summary' ? (
        <div className="min-w-0">
          <p className="truncate font-medium text-foreground" title={r.device.name}>{r.device.name}</p>
          <p className="text-xs text-muted">{typeLabel(r.device.type)}</p>
        </div>
      ) : <span className="text-foreground">{r.check?.label}</span>,
    },
    { key: 'state', header: t('healthC.practices.colState'), render: (r) => <StatusBadge tone={CHECK_TONE[r.state]} label={stateLabel(r.state)} /> },
    {
      key: 'detail',
      header: t('healthC.practices.colDetail'),
      render: (r, ctx) => ctx.group === 'summary'
        ? <span className="text-xs text-muted">{r.device.ip || t('healthC.practices.noIp')}</span>
        : <span className="block max-w-[520px] truncate text-xs text-muted" title={r.check?.detail}>{r.check?.detail}</span>,
    },
    { key: 'cm', header: t('healthC.practices.colCm'), className: 'whitespace-nowrap text-xs text-muted', render: (r, ctx) => (ctx.group === 'member' ? '' : r.device.cmIP) },
  ];

  return (
    <section aria-labelledby="guardium-practices-title" className="space-y-3">
      <Toolbar
        segmented={lead}
        search={{ value: search, onChange: setSearch, placeholder: t('healthC.practices.searchPlaceholder'), label: t('healthC.practices.searchAria'), widthClass: 'w-44 2xl:w-56' }}
        filters={
          <SegmentedFilter
            label={t('healthC.practices.title')}
            value={filter}
            onChange={(v) => setFilter(v as 'all' | CheckState)}
            options={[
              { id: 'all', label: t('healthC.practices.filterAllShort'), count: checks.length },
              { id: 'pass', label: t('healthC.practices.statePass'), count: count('pass') },
              { id: 'fail', label: t('healthC.practices.stateFail'), count: count('fail') },
              { id: 'unknown', label: t('healthC.practices.stateUnknown'), count: count('unknown') },
            ]}
          />
        }
        actions={
          <Button variant="secondary" size="sm" onClick={() => void onRefresh()} disabled={refreshing} title={t('guardWs.healthRefreshTitle')}>
            <RefreshCw className={`h-3.5 w-3.5 ${refreshing ? 'animate-spin' : ''}`} />
            {t('guardWs.refresh')}
          </Button>
        }
      />
      <Panel
        title={<span id="guardium-practices-title">{t('healthC.practices.title')}</span>}
        info={<>{t('healthC.practices.description')} {t('guardWs.healthCheckDesc', { n: intervalMinutes })}</>}
        guide="integrations/guardium/health/"
        actions={<span className="whitespace-nowrap text-xs tabular-nums text-muted">{t('healthC.practices.lastCheck', { time: data.collected_at ? formatZonedDateTime(data.collected_at) : '—' })}</span>}
        rule
        bodyClassName="p-0"
      >
        <DataTable
          dense
          columns={columns}
          rows={rows}
          rowKey={(r) => `${r.device.key}|${r.check?.key || ''}`}
          groupBy={{ key: (r) => r.device.key, minSize: 1, defaultOpen: true, summary: (list) => ({ device: list[0].device, state: worst(list) }) }}
          pageSize={24}
          testId="guardium-practices"
          emptyTitle={t('healthC.practices.noMatchingDevices')}
          rowActions={(r) => r.check?.fix ? (
            <RowActions
              menuLabel={t('healthC.practices.actionsFor', { name: r.check.label })}
              items={[
                {
                  id: 'fix',
                  label: t('healthC.practices.fix'),
                  icon: Wrench,
                  hidden: r.check.fix !== 'engine' || !canConfigure,
                  disabled: !!busyCM,
                  onSelect: () => onFixEngine(r.device.cmIP),
                },
                {
                  id: 'guide',
                  label: t('healthC.practices.howToFix'),
                  icon: BookOpen,
                  hidden: r.check.fix === 'engine',
                  onSelect: () => r.check && setGuide({ device: r.device, check: r.check }),
                },
              ]}
            />
          ) : null}
        />
      </Panel>
      <Modal
        open={!!guide}
        onClose={() => setGuide(null)}
        testId="practice-guide"
        title={<span id="practice-guide-title">{guide?.check.label}</span>}
        subtitle={guide?.device.name}
        footer={
          <>
            {guide?.check.fix === 'alerter' && (
              <a href="https://www.ibm.com/docs/en/gdp/11.5.0?topic=system-configuring-alerter" target="_blank" rel="noopener noreferrer" className="mr-auto inline-flex items-center gap-1 self-center text-sm text-primary hover:underline">
                {t('healthC.practices.ibmGuide')}<ExternalLink className="h-3 w-3" />
              </a>
            )}
            <Button variant="secondary" size="sm" onClick={() => setGuide(null)}>{t('healthC.practices.close')}</Button>
          </>
        }
      >
        {guide && (
          <p className="text-sm leading-relaxed text-foreground">
            {guide.check.fix === 'alerter' ? t('healthC.practices.guideAlerter') : guide.check.fix === 'collector' ? t('healthC.practices.guideCollector') : t('healthC.practices.guideBuffer', { detail: guide.check.detail })} {t('healthC.practices.guideVerify')}
          </p>
        )}
      </Modal>
    </section>
  );
}
