// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import Link from 'next/link';
import { FlaskConical, History, ListChecks, Mail, Pencil, Plus, Radio, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, CodeBlock, ErrorBox, Field, Modal, NumInput, Select, Spinner, TextInput, Textarea, Toggle, apiCallRaw, fmtRelative, fmtTime, useApi, useLoc } from '../shared';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { fmtNum } from '@/lib/format';
import { FIT_COL, FitPanel } from '../fit';
import { valueLabel } from '@/lib/values';
import { regulationsText } from '@/lib/regulations';
import type { Channel } from './ChannelsTab';
import { alertCategoryLabel, channelTypeLabel, ruleKindLabel } from './labels';
import { useConfirm } from '../ConfirmModal';
import { Disclosure } from '../Disclosure';
import InfoHint from '@/components/ui/InfoHint';
import RuleKindGuide, { type KindInfo } from './RuleKindGuide';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { NOTIFY_CHANNELS_READ_ROLES, roleMayRead } from '@/lib/roleReads';

interface Rule {
  id: string;
  name: string;
  description: string;
  /** English name/description of a built-in rule (read-only; absent for custom rules). */
  name_en?: string;
  description_en?: string;
  category: string;
  kind: string;
  params: Record<string, unknown>;
  severity: string;
  enabled: boolean;
  built_in: boolean;
  channel_ids: string[];
  /** Addresses mailed through the outgoing mail server when the rule fires (only administrators and auditors see them). */
  mail_recipients: string[];
  mail_recipient_count?: number;
  dedupe_minutes: number;
  renotify_minutes: number;
  max_alerts_per_cycle: number;
  regulations: string[];
  state?: { last_run_at: string | null; last_ok: boolean | null; last_error: string; last_matches: number };
}

// Alert categories known to the server.
const CATEGORIES = ['data_activity', 'authentication', 'policy', 'source_health', 'platform', 'integrity', 'backup'];

// Sample events that prefill the simulation dialog per rule kind (documentation addresses from 192.0.2.0/24 and 198.51.100.0/24).
const SIM_DEFAULTS: Record<string, Record<string, string>> = {
  object_op: { verb: 'DELETE', sql_query: 'DELETE FROM customers WHERE id = 1', objects: 'customers', db_name: 'crm', server_type: 'MSSQL', server_ip: '192.0.2.10', db_user: 'app_user' },
  audit_disable: { verb: 'setParameter', sql_query: 'db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })', objects: '', db_name: 'admin', server_type: 'MONGODB', server_ip: '192.0.2.19', db_user: 'root' },
  priv_change: { verb: 'GRANT', sql_query: 'GRANT ALL PRIVILEGES ON *.* TO sample_user', objects: '', db_name: 'mysql', server_type: 'MYSQL', server_ip: '192.0.2.15', db_user: 'dba_user' },
  login_burst: { request_type: 'SESSION_CONNECT', verb: '', sql_query: '', objects: '', db_name: '', server_type: 'MSSQL', server_ip: '192.0.2.10', db_user: 'unknown_user', client_ip: '198.51.100.66', succeeded: 'FALSE' },
  mass_read: { verb: 'SELECT', sql_query: 'SELECT * FROM payments', objects: 'payments', db_name: 'crm', server_type: 'MSSQL', server_ip: '192.0.2.10', db_user: 'report_user' },
  sensitive_read: { verb: 'SELECT', sql_query: 'SELECT name, national_id FROM customers WHERE id = 7', objects: 'customers', db_name: 'crm', server_type: 'MSSQL', server_ip: '192.0.2.10', db_user: 'app_user' },
  off_hours: { verb: 'SELECT', sql_query: 'SELECT * FROM salary', objects: 'salary', db_name: 'hr', server_type: 'ORACLE', server_ip: '192.0.2.12', db_user: 'hr_user' },
  guardium_alert: { request_type: 'POLICY_VIOLATION', rule_description: 'Unauthorized access to a sensitive table', policy_name: 'PCI DSS', severity: '3', verb: 'SELECT', sql_query: 'SELECT * FROM cardholder', objects: 'cardholder', db_name: 'pay', server_type: 'ORACLE', server_ip: '192.0.2.13', db_user: 'unknown_user' },
};

/** Second-level filter of the rules list. */
const SHOWS = ['all', 'enabled', 'failing', 'custom'];

interface RuleMatch {
  severity?: string;
  title: string;
  title_en?: string;
  summary: string;
  summary_en?: string;
  count: number;
}
/** POST /alert-rules/{id}/backtest */
interface BacktestResult {
  total: number;
  duration_ms: number;
  note?: string;
  note_en?: string;
  matches: RuleMatch[] | null;
}
/** POST /alert-rules/{id}/simulate */
interface SimulateResult {
  matched: boolean;
  diagnosis?: string;
  diagnosis_en?: string;
  alert_id?: number;
  queued_notifications?: number;
  matches?: unknown[];
}

/** Outgoing mail server state (GET /api/v1/assurance/notifications/mail-server). */
interface MailServerStatus {
  configured: boolean;
  ready: boolean;
  problem?: string;
}

/** Splits the recipients text (lines, commas, semicolons or spaces) into addresses; the server validates them. */
function parseRecipients(text: string): string[] {
  return text.split(/[\s,;]+/).map((x) => x.trim()).filter(Boolean);
}

const STATEFUL = ['source_silence', 'health_component', 'health_disk', 'health_rollup_lag', 'health_restore_failed', 'health_notification', 'health_audit_write', 'health_no_channel', 'health_forwarding', 'cold_tier', 'guardium_archive_gap', 'health_backup_overdue', 'health_backup_failed', 'health_dr_drill', 'health_scan_failed', 'health_logmine_failed', 'guardium_health', 'guardium_excessive', 'health_storage_lifecycle', 'health_update', 'health_license_end', 'health_history_import', 'health_install_dir', 'health_login_heartbeat', 'report', 'health_host_disk', 'health_host_memory', 'health_host_cpu', 'health_disk_forecast'];

/** Start parameters when the kind of a new rule changes: the kind's catalog defaults (the rule's mail-SQL choice is kept). */
function defaultParamsFor(info: KindInfo | undefined, prev: string): Record<string, unknown> {
  const base: Record<string, unknown> = info ? JSON.parse(JSON.stringify(info.defaults || {})) : {};
  try {
    const p = JSON.parse(prev || '{}');
    if (p && p.mail_include_sql === true) base.mail_include_sql = true;
  } catch {
    /* invalid JSON: defaults only */
  }
  return base;
}

export default function RulesTab({ canEdit, canTest, canBacktest }: { canEdit: boolean; canTest: boolean; canBacktest: boolean }) {
  const { t, locale } = useI18n();
  const loc = useLoc();
  // Displayed name/description: the UI language for built-in rules; the saved value is always name/description.
  const ruleName = (r: Rule) => loc({ tr: r.name, en: r.name_en || '' });
  const ruleDesc = (r: Rule) => loc({ tr: r.description, en: r.description_en || '' });
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload, setData } = useApi<{ rules: Rule[]; kinds: string[]; catalog?: KindInfo[] }>('/api/v1/assurance/alert-rules');
  const catalog = data?.catalog || [];
  // ?rule=<id> (assistant / MCP "applied" link): that rule is highlighted and scrolled into view.
  const sp = useSearchParams();
  const focusRule = sp?.get('rule') || '';
  useEffect(() => {
    if (!focusRule || !data?.rules) return;
    const el = document.getElementById(`rule-${focusRule}`);
    if (el) el.scrollIntoView({ block: 'center', behavior: 'smooth' });
  }, [focusRule, data?.rules]);
  const kindInfo = (k: string) => catalog.find((c) => c.kind === k);
  // Displayed kind name: the catalog's bilingual label (else the dictionary).
  const kindLabel = (k: string) => {
    const i = kindInfo(k);
    return i ? loc(i.label) : ruleKindLabel(k);
  };
  // Only admin and auditor read the channel list on the server (notifyReaderRoles); other roles never make the call.
  const { user } = useAuth();
  const channels = useApi<{ channels: Channel[] }>(roleMayRead(canonicalRole(user?.role), NOTIFY_CHANNELS_READ_ROLES) ? '/api/v1/assurance/notifications/channels' : null);
  const mailServer = useApi<MailServerStatus>('/api/v1/assurance/notifications/mail-server');
  const [edit, setEdit] = useState<Rule | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [paramsText, setParamsText] = useState('{}');
  const [rcptText, setRcptText] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [bt, setBt] = useState<{ rule: Rule; hours: number; res: BacktestResult | null; loading: boolean; err: string } | null>(null);
  const [sim, setSim] = useState<{ rule: Rule; ev: Record<string, string>; repeat: number; deliver: boolean; res: SimulateResult | null; loading: boolean; err: string } | null>(null);
  // ?show=failing (from the Alerts tab "Failing rules" tile) opens the list on that filter.
  const [show, setShow] = useState(() => (SHOWS.includes(sp?.get('show') || '') ? (sp?.get('show') as string) : 'all'));
  const [q, setQ] = useState('');

  const openEdit = (r: Rule | null) => {
    setErr('');
    if (r) {
      setIsNew(false);
      setEdit({ ...r });
      setParamsText(JSON.stringify(r.params || {}, null, 2));
      setRcptText((r.mail_recipients || []).join('\n'));
    } else {
      setIsNew(true);
      const info = kindInfo('object_op');
      const params = info ? defaultParamsFor(info, '{}') : { ops: ['DELETE'], min_level: 'high' };
      setEdit({ id: '', name: '', description: '', category: info?.category || 'data_activity', kind: 'object_op', params, severity: info?.severity || 'high', enabled: true, built_in: false, channel_ids: [], mail_recipients: [], dedupe_minutes: 60, renotify_minutes: 240, max_alerts_per_cycle: 20, regulations: [] });
      setParamsText(JSON.stringify(params, null, 2));
      setRcptText('');
    }
  };

  const save = async () => {
    if (!edit) return;
    let params: Record<string, unknown>;
    try {
      params = JSON.parse(paramsText || '{}');
    } catch {
      setErr(t('assurance.alerts.badJson'));
      return;
    }
    setBusy(true);
    setErr('');
    const body = { name: edit.name, description: edit.description, category: edit.category, kind: edit.kind, params, severity: edit.severity, enabled: edit.enabled, channel_ids: edit.channel_ids,
      mail_recipients: parseRecipients(rcptText), dedupe_minutes: edit.dedupe_minutes, renotify_minutes: edit.renotify_minutes, max_alerts_per_cycle: edit.max_alerts_per_cycle, regulations: edit.regulations };
    const r = await apiCallRaw(isNew ? 'POST' : 'PUT', isNew ? '/api/v1/assurance/alert-rules' : `/api/v1/assurance/alert-rules/${edit.id}`, body);
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    toast(t('assurance.alerts.ruleSaved'), 'success');
    setEdit(null);
    void reload();
  };

  const toggle = async (r: Rule) => {
    // Turning off a built-in rule silently removes an assurance coverage: ask first.
    if (r.enabled && r.built_in && !(await confirm({ title: t('assurance.alerts.disableBuiltinTitle'), body: t('assurance.alerts.disableBuiltinBody', { n: ruleName(r) }), confirmLabel: t('assurance.alerts.disableBuiltinOk') }))) return;
    const res = await apiCallRaw('PUT', `/api/v1/assurance/alert-rules/${r.id}`, { enabled: !r.enabled });
    if (!res.ok) toast(res.json?.detail || res.json?.error || `HTTP ${res.status}`, 'error');
    else void reload();
  };
  const del = async (r: Rule) => {
    await confirm({
      title: t('assurance.alerts.deleteRuleTitle'), body: t('assurance.alerts.confirmDeleteRule', { n: ruleName(r) }), confirmLabel: t('assurance.common.delete'),
      run: async () => {
        const res = await apiCallRaw('DELETE', `/api/v1/assurance/alert-rules/${r.id}`);
        if (!res.ok) return toast(res.json?.detail || res.json?.error || `HTTP ${res.status}`, 'error');
        setData((d) => (d ? { ...d, rules: d.rules.filter((x) => x.id !== r.id) } : d));
        toast(t('assurance.alerts.ruleDeleted', { n: ruleName(r) }), 'success');
        void reload();
      },
    });
  };

  // A late response must not reopen a closed dialog or overwrite a newer range.
  const btSeq = useRef(0);
  const runBacktest = async (rule: Rule, hours: number) => {
    const my = ++btSeq.current;
    setBt({ rule, hours, res: null, loading: true, err: '' });
    const r = await apiCallRaw('POST', `/api/v1/assurance/alert-rules/${rule.id}/backtest`, { hours });
    if (btSeq.current !== my) return;
    setBt({ rule, hours, res: r.ok ? (r.json as BacktestResult) : null, loading: false, err: r.ok ? '' : r.json?.detail || r.json?.error || `HTTP ${r.status}` });
  };
  const closeBacktest = () => {
    btSeq.current++;
    setBt(null);
  };
  // Picking a kind for a new rule loads its default parameters, category and severity (editable afterwards).
  const changeKind = (k: string) => {
    if (!edit) return;
    const info = kindInfo(k);
    setEdit({ ...edit, kind: k, category: info?.category || edit.category, severity: info?.severity || edit.severity });
    setParamsText(JSON.stringify(defaultParamsFor(info, paramsText), null, 2));
  };
  const simulatable = (k: string) => {
    const i = kindInfo(k);
    if (i) return i.mode === 'state' || !!i.simulate;
    return !STATEFUL.includes(k) && k !== 'guardium_alert';
  };
  const isStateKind = (k: string) => (kindInfo(k)?.mode ?? (STATEFUL.includes(k) ? 'state' : 'event')) === 'state';
  const runSim = async (deliver: boolean) => {
    if (!sim) return;
    // A real delivery sends real notifications to channels and recipients: ask first.
    if (deliver && !(await confirm({ title: t('assurance.alerts.simulateDeliverTitle'), body: t('assurance.alerts.simulateDeliverBody'), confirmLabel: t('assurance.alerts.simulateDeliver') }))) return;
    setSim({ ...sim, loading: true, err: '', res: null });
    const ev: Record<string, unknown> = { ...sim.ev };
    const r = await apiCallRaw('POST', `/api/v1/assurance/alert-rules/${sim.rule.id}/simulate`, { event: ev, repeat: sim.repeat, deliver });
    setSim((s) => (s ? { ...s, loading: false, res: r.ok ? (r.json as SimulateResult) : null, err: r.ok ? '' : r.json?.detail || r.json?.error || `HTTP ${r.status}` } : s));
  };

  const chans = channels.data?.channels || [];
  // Recipients without a ready mail server are called out; when the state cannot be read (e.g. role) nothing is said.
  const mailNotReady = !!mailServer.data && !mailServer.data.ready;
  const mailProblem = mailServer.data?.problem || '';
  const openSim = (r: Rule) => setSim({ rule: r, ev: { request_type: '', ...(SIM_DEFAULTS[r.kind] || SIM_DEFAULTS.object_op) }, repeat: 1, deliver: false, res: null, loading: false, err: '' });
  const failing = (r: Rule) => r.state?.last_ok === false;
  const allRules = data?.rules ?? [];
  const counts = { all: allRules.length, enabled: allRules.filter((r) => r.enabled).length, failing: allRules.filter(failing).length, custom: allRules.filter((r) => !r.built_in).length };
  // Failing rules first (they need attention), then the server order.
  const rules = useMemo(() => {
    const needle = q.trim().toLocaleLowerCase(locale);
    const list = (data?.rules ?? []).filter((r) => {
      if (show === 'enabled' && !r.enabled) return false;
      if (show === 'failing' && !failing(r)) return false;
      if (show === 'custom' && r.built_in) return false;
      if (!needle) return true;
      return [ruleName(r), ruleDesc(r), kindLabel(r.kind)].some((x) => x.toLocaleLowerCase(locale).includes(needle));
    });
    return list.map((r, i) => ({ r, i })).sort((a, b) => Number(failing(b.r)) - Number(failing(a.r)) || a.i - b.i).map((x) => x.r);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, show, q, locale]);

  const columns: Column<Rule>[] = [
    {
      key: 'name',
      header: t('assurance.alerts.colRule'),
      className: 'w-full min-w-[280px]',
      render: (r) => (
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2 font-medium">
            <span>{ruleName(r)}</span>
            {r.built_in && <StatusBadge tone="neutral" dot={false} label={t('assurance.alerts.builtIn')} />}
          </div>
          <div className="line-clamp-1 text-xs text-muted" title={ruleDesc(r)}>{ruleDesc(r)}</div>
          {r.regulations?.length > 0 && <div className="text-xs text-muted">{regulationsText(r.regulations, locale, ', ')}</div>}
        </div>
      ),
    },
    { key: 'kind', header: t('assurance.alerts.colKind'), className: 'whitespace-nowrap', render: (r) => <span title={r.kind}>{kindLabel(r.kind)}</span> },
    { key: 'severity', header: t('assurance.alerts.colSeverity'), render: (r) => <StatusBadge status={r.severity} label={t(`assurance.severity.${r.severity}`)} /> },
    {
      key: 'channels',
      header: t('assurance.alerts.colChannels'),
      render: (r) => {
        const n = r.mail_recipient_count ?? r.mail_recipients?.length ?? 0;
        return (
          <div className="flex flex-col items-start gap-1 text-xs">
            <StatusBadge tone="neutral" dot={false} icon={Radio} label={r.channel_ids?.length ? fmtNum(r.channel_ids.length) : t('assurance.alerts.allChannels')} />
            {n > 0 && (
              <StatusBadge
                tone={mailNotReady ? 'warn' : 'neutral'}
                icon={Mail}
                label={mailNotReady ? t('assurance.alerts.mailNotReadyShort') : t('assurance.alerts.recipientCount', { n })}
                title={[t('assurance.alerts.recipientCount', { n }), r.mail_recipients?.join(', ')].filter(Boolean).join(': ')}
              />
            )}
          </div>
        );
      },
    },
    {
      key: 'state',
      header: t('assurance.alerts.colState'),
      render: (r) =>
        r.state?.last_run_at ? (
          <div className="flex flex-col items-start gap-0.5 text-xs">
            <StatusBadge status={r.state.last_ok === false ? 'failed' : 'ok'} label={r.state.last_ok === false ? t('assurance.common.failed') : t('assurance.common.ok')} title={r.state.last_error || undefined} />
            <span className="whitespace-nowrap text-muted" title={fmtTime(r.state.last_run_at)}>{fmtRelative(r.state.last_run_at)}</span>
            {r.state.last_error && <span className="line-clamp-2 max-w-[260px] text-muted" title={r.state.last_error}>{r.state.last_error}</span>}
          </div>
        ) : (
          <span className="text-muted">—</span>
        ),
    },
  ];

  return (
    <div className={FIT_COL}>
      <Toolbar
        testId="rules-toolbar"
        search={{ value: q, onChange: setQ, placeholder: t('assurance.alerts.rulesSearch'), testId: 'rules-q' }}
        segmented={
          <SegmentedFilter
            label={t('assurance.alerts.rulesShow')}
            testId="rules-show"
            value={show}
            onChange={setShow}
            options={SHOWS.map((id) => ({ id, label: t(`assurance.alerts.rulesShowOpt.${id}`), count: counts[id as keyof typeof counts], testId: `rules-show-${id}` }))}
          />
        }
        actions={canEdit ? <Btn variant="primary" onClick={() => openEdit(null)}><Plus className="w-3.5 h-3.5" /> {t('assurance.alerts.newRule')}</Btn> : undefined}
      />
      <FitPanel title={t('assurance.alerts.rulesTitle')} info={t('assurance.alerts.rulesHint')} bodyClassName="p-0" testId="rules-table">
        {loading && !data ? (
          <SkeletonTable rows={8} cols={6} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error} onRetry={reload} />
        ) : (
          <DataTable
            stickyHeader
            columns={columns}
            rows={rules}
            rowKey={(r) => r.id}
            rowId={(r) => `rule-${r.id}`}
            rowTestId="rules-row"
            emptyIcon={ListChecks}
            emptyTitle={t('assurance.common.noData')}
            onRowClick={canEdit ? (r) => openEdit(r) : undefined}
            rowLabel={ruleName}
            rowClassName={(r) => (r.id === focusRule ? 'bg-primary/10 ring-1 ring-inset ring-primary/50' : '')}
            rowActions={(r) => (
              <RowActions
                testId={`rule-${r.id}-actions`}
                menuLabel={t('assurance.alerts.ruleActions', { n: ruleName(r) })}
                toggle={{ checked: r.enabled, onChange: () => void toggle(r), label: `${t('assurance.common.enabled')}: ${ruleName(r)}`, disabled: !canEdit, testId: `rule-${r.id}-enabled` }}
                items={[
                  { id: 'backtest', label: t('assurance.alerts.backtest'), icon: History, onSelect: () => void runBacktest(r, 168), hidden: !canBacktest },
                  { id: 'simulate', label: t('assurance.alerts.simulate'), icon: FlaskConical, onSelect: () => openSim(r), hidden: !canTest || !simulatable(r.kind) },
                  { id: 'edit', label: t('assurance.common.edit'), icon: Pencil, onSelect: () => openEdit(r), hidden: !canEdit },
                  { id: 'delete', label: t('assurance.common.delete'), icon: Trash2, onSelect: () => void del(r), danger: true, hidden: !canEdit || r.built_in },
                ]}
              />
            )}
          />
        )}
      </FitPanel>

      <Modal
        open={!!edit}
        onClose={() => setEdit(null)}
        wide
        title={isNew ? t('assurance.alerts.newRule') : t('assurance.alerts.editRule', { n: edit ? ruleName(edit) : '' })}
        footer={
          <>
            <Btn onClick={() => setEdit(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={save} loading={busy}>{t('assurance.common.save')}</Btn>
          </>
        }
      >
        {err && <ErrorBox error={err} />}
        {edit && (
          <div className="grid grid-cols-2 gap-3">
            <Field label={t('assurance.alerts.fName')} required><TextInput value={edit.built_in ? ruleName(edit) : edit.name} disabled={edit.built_in} onChange={(e) => setEdit({ ...edit, name: e.target.value })} /></Field>
            <Field label={t('assurance.alerts.colKind')}>
              <Select value={edit.kind} disabled={!isNew} onChange={changeKind} options={(data?.kinds || [edit.kind]).map((k) => ({ value: k, label: kindLabel(k) })).sort((a, b) => a.label.localeCompare(b.label))} />
            </Field>
            <Field label={t('assurance.alerts.fDescription')} className="col-span-2"><TextInput value={edit.built_in ? ruleDesc(edit) : edit.description} disabled={edit.built_in} onChange={(e) => setEdit({ ...edit, description: e.target.value })} /></Field>
            {/* What the kind watches, its conditions, parameters and preview sentence: on top so they show as soon as a kind is picked. */}
            {kindInfo(edit.kind) && (
              <RuleKindGuide info={kindInfo(edit.kind)!} paramsText={paramsText} onChange={setParamsText} canPreview={canEdit} rule={{ name: edit.name, kind: edit.kind, severity: edit.severity, category: edit.category }} />
            )}
            {SCOPED_KINDS.has(edit.kind) && <RuleScope paramsText={paramsText} onChange={setParamsText} />}
            <Field label={t('assurance.alerts.colSeverity')}><Select value={edit.severity} onChange={(v) => setEdit({ ...edit, severity: v })} options={['critical', 'high', 'medium', 'low', 'info'].map((x) => ({ value: x, label: t(`assurance.severity.${x}`) }))} /></Field>
            <Field label={t('assurance.alerts.fCategory')}><Select value={edit.category} disabled={edit.built_in} onChange={(v) => setEdit({ ...edit, category: v })} options={(CATEGORIES.includes(edit.category) ? CATEGORIES : [edit.category, ...CATEGORIES]).map((x) => ({ value: x, label: alertCategoryLabel(x) }))} /></Field>
            <Field label={t('assurance.alerts.fDedupe')} hint={t('assurance.alerts.fDedupeHint')}><NumInput value={edit.dedupe_minutes} min={1} onChange={(n) => setEdit({ ...edit, dedupe_minutes: n })} /></Field>
            <Field label={t('assurance.alerts.fRenotify')} hint={t('assurance.alerts.fRenotifyHint')}><NumInput value={edit.renotify_minutes} min={0} onChange={(n) => setEdit({ ...edit, renotify_minutes: n })} /></Field>
            <Field label={t('assurance.alerts.fMaxCycle')}><NumInput value={edit.max_alerts_per_cycle} min={1} onChange={(n) => setEdit({ ...edit, max_alerts_per_cycle: n })} /></Field>
            <Field label={t('assurance.alerts.fRegulations')}><TextInput value={(edit.regulations || []).join(', ')} onChange={(e) => setEdit({ ...edit, regulations: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} /></Field>
            <Field label={t('assurance.alerts.fChannels')} hint={t('assurance.alerts.fChannelsHint')} className="col-span-2">
              <div className="flex flex-wrap gap-3 py-1">
                {chans.map((c) => (
                  <label key={c.id} className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
                    <input type="checkbox" checked={edit.channel_ids.includes(c.id)} onChange={(e) => setEdit({ ...edit, channel_ids: e.target.checked ? [...edit.channel_ids, c.id] : edit.channel_ids.filter((x) => x !== c.id) })} />
                    {c.name} <span className="text-muted">({channelTypeLabel(c.type)})</span>
                  </label>
                ))}
                {chans.length === 0 && <span className="text-xs text-muted">{t('assurance.alerts.noChannels')}</span>}
              </div>
            </Field>
            <Field label={t('assurance.alerts.fMailRecipients')} hint={t('assurance.alerts.fMailRecipientsHint')} className="col-span-2">
              <Textarea value={rcptText} onChange={setRcptText} rows={3} mono placeholder={t('assurance.alerts.fMailRecipientsPlaceholder')} />
            </Field>
            <MailIncludeSQL paramsText={paramsText} onChange={setParamsText} />
            {mailNotReady && parseRecipients(rcptText).length > 0 && (
              <div role="alert" className="col-span-2 border-b border-border pb-2 text-sm text-danger space-y-1">
                <p className="font-medium text-danger">{t('assurance.alerts.mailNotReady')}</p>
                {mailProblem && <p>{mailProblem}</p>}
                <Link href="/settings?tab=notify" className="font-medium text-primary hover:underline">{t('assurance.alerts.mailSettingsLink')}</Link>
              </div>
            )}
            <div className="col-span-2"><Toggle checked={edit.enabled} onChange={(b) => setEdit({ ...edit, enabled: b })} label={t('assurance.alerts.fEnabled')} /></div>
            {/* Raw kind-specific JSON settings under "Advanced"; open by default for kinds without a catalog entry. */}
            <Disclosure kind="advanced" className="col-span-2" defaultOpen={!kindInfo(edit.kind)}>
              <Field label={t('assurance.alerts.fParams')} hint={t('assurance.alerts.fParamsHint')}><Textarea value={paramsText} onChange={setParamsText} rows={7} mono /></Field>
            </Disclosure>
          </div>
        )}
      </Modal>

      <Modal open={!!bt} onClose={closeBacktest} wide title={t('assurance.alerts.backtestTitle', { n: bt ? ruleName(bt.rule) : '' })} footer={<Btn onClick={closeBacktest}>{t('assurance.common.close')}</Btn>}>
        {bt && (
          <>
            <div className="flex items-center gap-2">
              <InfoHint text={t('assurance.alerts.backtestHint')} guide="using/assurance/alerts/" />
              <Select value={String(bt.hours)} onChange={(v) => runBacktest(bt.rule, Number(v))} options={[{ value: '24', label: t('assurance.alerts.last24h') }, { value: '72', label: t('assurance.alerts.last3d') }, { value: '168', label: t('assurance.alerts.last7d') }, { value: '720', label: t('assurance.alerts.last30d') }]} />
            </div>
            {bt.loading && <Spinner label={t('assurance.common.loading')} />}
            {bt.err && <ErrorBox error={bt.err} />}
            {bt.res && (
              <>
                <KpiRow className="grid-cols-2" testId="backtest-total">
                  <Kpi compact label={t('assurance.alerts.backtestMatches')} value={fmtNum(bt.res.total)} />
                  <Kpi compact label={t('assurance.alerts.backtestDuration')} value={`${fmtNum(bt.res.duration_ms)} ms`} />
                </KpiRow>
                {bt.res.note && <p className="text-xs text-muted">{loc({ tr: bt.res.note, en: bt.res.note_en || '' })}</p>}
                <DataTable
                  dense
                  rows={bt.res.matches ?? []}
                  rowKey={(_m, i) => i}
                  emptyTitle={t('assurance.alerts.backtestNone')}
                  columns={[
                    { key: 'severity', header: t('assurance.alerts.colSeverity'), render: (m: RuleMatch) => { const sev = m.severity || bt.rule.severity; return <StatusBadge status={sev} label={valueLabel('severity', sev)} />; } },
                    { key: 'title', header: t('assurance.alerts.colTitle'), render: (m: RuleMatch) => loc({ tr: m.title, en: m.title_en || '' }) },
                    { key: 'summary', header: t('assurance.alerts.fDescription'), render: (m: RuleMatch) => <span className="text-muted">{loc({ tr: m.summary, en: m.summary_en || '' })}</span> },
                    { key: 'count', header: t('assurance.alerts.colCount'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (m: RuleMatch) => fmtNum(m.count) },
                  ]}
                />
              </>
            )}
          </>
        )}
      </Modal>

      <Modal
        open={!!sim}
        onClose={() => setSim(null)}
        wide
        title={t('assurance.alerts.simulateTitle', { n: sim ? ruleName(sim.rule) : '' })}
        footer={
          <>
            <Btn onClick={() => runSim(true)} loading={sim?.loading}>{t('assurance.alerts.simulateDeliver')}</Btn>
            <Btn variant="primary" onClick={() => runSim(false)} loading={sim?.loading}>{t('assurance.alerts.simulateRun')}</Btn>
          </>
        }
      >
        {sim && (
          <>
            <p className="text-xs font-medium text-muted">
              {t('assurance.alerts.simulateHow')}
              <InfoHint text={isStateKind(sim.rule.kind) ? t('assurance.alerts.kindGuide.simulateStateHint') : t('assurance.alerts.simulateHint')} className="ml-1" />
            </p>
            {!isStateKind(sim.rule.kind) && (
            <div className="grid grid-cols-3 gap-3">
              {(['db_user', 'client_ip', 'verb', 'objects', 'db_name', 'server_type', 'server_ip'] as const).map((k) => (
                <Field key={k} label={t(`assurance.alerts.sim.${k}`)}>
                  <TextInput value={sim.ev[k] || ''} onChange={(e) => setSim({ ...sim, ev: { ...sim.ev, [k]: e.target.value } })} />
                </Field>
              ))}
              <Field label={t('assurance.alerts.sim.repeat')} hint={t('assurance.alerts.sim.repeatHint')}>
                <NumInput value={sim.repeat} min={1} max={500} onChange={(n) => setSim({ ...sim, repeat: n })} />
              </Field>
              <Field label={t('assurance.alerts.sim.sql_query')} className="col-span-3"><Textarea value={sim.ev.sql_query || ''} rows={2} mono onChange={(v) => setSim({ ...sim, ev: { ...sim.ev, sql_query: v } })} /></Field>
            </div>
            )}
            {sim.err && <ErrorBox error={sim.err} />}
            {sim.res && (
              <div className="space-y-1.5 border-t border-border pt-2 text-sm" role="status" data-testid="simulate-result">
                <StatusBadge size="md" tone={sim.res.matched ? 'ok' : 'warn'} label={sim.res.matched ? t('assurance.alerts.simMatched') : t('assurance.alerts.simNotMatched')} />
                {sim.res.diagnosis && <p className="text-foreground">{loc({ tr: sim.res.diagnosis, en: sim.res.diagnosis_en || '' })}</p>}
                {sim.res.alert_id ? <p className="text-foreground">{t('assurance.alerts.simAlert', { id: sim.res.alert_id, n: sim.res.queued_notifications ?? 0 })}</p> : null}
                {(sim.res.matches?.length ?? 0) > 0 && (
                  <Disclosure kind="advanced">
                    <CodeBlock>{JSON.stringify(sim.res.matches, null, 2)}</CodeBlock>
                  </Disclosure>
                )}
              </div>
            )}
          </>
        )}
      </Modal>
      {/* The confirm dialog renders last so it sits above the simulation dialog (same z layer). */}
      {dialog}
    </div>
  );
}

/** Sensitive-object rule kinds whose scope can be chosen. */
const SCOPED_KINDS = new Set(['object_op', 'mass_read', 'off_hours', 'sensitive_read']);

/**
 * "Include the SQL in the email": the rule's mail_include_sql parameter. It only affects mail to this rule's recipients; a syslog/SIEM
 * channel has its own SQL setting. Off by default (the SQL may contain sensitive values).
 */
function MailIncludeSQL({ paramsText, onChange }: { paramsText: string; onChange: (v: string) => void }) {
  const { t } = useI18n();
  let params: Record<string, unknown> | null = null;
  try {
    params = JSON.parse(paramsText || '{}');
  } catch {
    params = null;
  }
  if (!params || typeof params !== 'object' || Array.isArray(params)) return null;
  const on = params.mail_include_sql === true;
  const set = (b: boolean) => {
    const p = { ...params };
    if (b) p.mail_include_sql = true;
    else delete p.mail_include_sql;
    onChange(JSON.stringify(p, null, 2));
  };
  return (
    <div className="col-span-2 space-y-1" data-testid="rule-mail-sql">
      <div className="flex items-center gap-1">
        <Toggle checked={on} onChange={set} label={t('assurance.alerts.fMailIncludeSQL')} />
        <InfoHint text={t('assurance.alerts.fMailIncludeSQLHint')} />
      </div>
      {on && <p className="text-xs text-warning" role="status" data-keep-visible>{t('assurance.alerts.fMailIncludeSQLWarn')}</p>}
    </div>
  );
}

/**
 * Scope of a sensitive-object rule: the catalog level threshold (min_level) or sensitive-data groups (groups). The choice is written to
 * the rule's JSON parameters (editable by hand under Advanced). When groups are picked, the level threshold does not apply.
 */
function RuleScope({ paramsText, onChange }: { paramsText: string; onChange: (v: string) => void }) {
  const { t, locale } = useI18n();
  const groups = useApi<{ groups: { id: number; name: string; name_en?: string; builtin: boolean; members: number }[] }>('/api/v1/assurance/groups');
  let params: Record<string, unknown> | null = null;
  try {
    params = JSON.parse(paramsText || '{}');
  } catch {
    params = null;
  }
  if (!params) return null;
  const ids = Array.isArray(params.groups) ? (params.groups as unknown[]).map((v) => Number(v)).filter((n) => Number.isFinite(n)) : [];
  const mode = ids.length > 0 || Array.isArray(params.groups) ? 'groups' : 'level';
  const write = (p: Record<string, unknown>) => onChange(JSON.stringify(p, null, 2));
  const setMode = (m: string) => {
    const p = { ...params };
    if (m === 'groups') {
      p.groups = ids;
      delete p.min_level;
    } else {
      delete p.groups;
      p.min_level = (p.min_level as string) || 'high';
    }
    write(p);
  };
  const toggleGroup = (id: number) => {
    const set = new Set(ids);
    if (set.has(id)) set.delete(id);
    else set.add(id);
    write({ ...params, groups: Array.from(set) });
  };
  const list = groups.data?.groups || [];
  return (
    <div className="col-span-2 space-y-2 rounded-lg border border-border p-3" data-testid="rule-scope">
      <Field label={t('assurance.alerts.scopeTitle')} hint={t('assurance.alerts.scopeHint')}>
        <Select value={mode} onChange={setMode} options={[{ value: 'level', label: t('assurance.alerts.scopeLevel') }, { value: 'groups', label: t('assurance.alerts.scopeGroups') }]} />
      </Field>
      {mode === 'level' && (
        <Field label={t('assurance.alerts.scopeMinLevel')}>
          <Select value={String(params.min_level || 'high')} onChange={(v) => write({ ...params, min_level: v })} options={['critical', 'high', 'medium', 'low'].map((l) => ({ value: l, label: t(`assurance.severity.${l}`) }))} />
        </Field>
      )}
      {mode === 'groups' && (
        <div className="space-y-1.5">
          {list.length === 0 && <p className="text-xs text-muted">{t('assurance.alerts.scopeNoGroups')}</p>}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-x-4 gap-y-1.5 max-h-56 overflow-y-auto">
            {list.map((g) => (
              <Toggle key={g.id} checked={ids.includes(g.id)} onChange={() => toggleGroup(g.id)} label={`${locale === 'en' && g.name_en ? g.name_en : g.name} (${g.members})`} />
            ))}
          </div>
          {ids.length === 0 && <p className="text-xs text-warning" role="status">{t('assurance.alerts.scopePickOne')}</p>}
          <Link href="/assurance/groups" className="text-xs font-medium text-primary hover:underline">{t('assurance.alerts.scopeManage')}</Link>
        </div>
      )}
    </div>
  );
}
