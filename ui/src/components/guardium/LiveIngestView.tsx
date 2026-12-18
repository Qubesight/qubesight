// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback } from 'react';
import { Play, Send, Copy, Check } from 'lucide-react';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import InfoHint from '@/components/ui/InfoHint';
import Stepper from '@/components/ui/Stepper';
import StatusBadge from '@/components/ui/StatusBadge';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { Skeleton, SkeletonText } from '@/components/ui/Skeleton';
import { useSubTab } from '@/components/shell/SubTabs';
import SnmpPacketsSection from './SnmpPacketsSection';

interface SmtpSettings {
  listen_host: string;
  listen_port: number;
  public_host: string;
  alert_user: string;
  alert_user_email: string;
  return_path: string;
  message_template: string;
  starttls: string;
  vector_addr: string;
  applied_at?: string;
  // SNMP live stream
  snmp_version?: string;
  snmp_community?: string;
  snmp_port?: number;
  snmp_v3_user?: string;
  snmp_v3_auth_proto?: string;
  snmp_v3_auth_password?: string;
  snmp_v3_priv_proto?: string;
  snmp_v3_priv_password?: string;
  // Outgoing alert mail (sender)
  mail_host?: string;
  mail_port?: number;
  mail_username?: string;
  mail_password?: string;
  mail_from?: string;
  mail_starttls?: string;
}

// Text to paste into Guardium's LEEF message template (the server generates it from internal/guardiumtpl; same as the docs).
interface LeefTemplates {
  standard: string;
  with_delayed: string;
  delayed_vars: string[];
}

interface ApplyResult {
  step: string;
  status: string;
  detail: string;
  /** English of the detail (the server translates known texts; Guardium's own message has none). */
  detail_en?: string;
}

export default function LiveIngestView() {
  const { t, locale } = useI18n();
  const copyText = useCopyText();
  // Saving the recipient address, applying it to Guardium and sending a test trap are admin-only (the server returns 403 to analyst/DBA).
  const { canConfigure } = useConfigAccess();

  const [settings, setSettings] = useState<SmtpSettings | null>(null);
  // Sub-menu (one-click principle): trap receiver, LEEF message template and incoming raw packets are separate sub-tabs (so the page does not scroll).
  const [sub, setSub] = useSubTab(['receiver', 'leef', 'packets'], 'receiver');
  const [hostInput, setHostInput] = useState('');
  const [hostWarning, setHostWarning] = useState('');
  const [savingHost, setSavingHost] = useState(false);
  const [needsForce, setNeedsForce] = useState(false);
  const [snmpListener, setSnmpListener] = useState<Record<string, unknown> | null>(null);
  const [snmpTesting, setSnmpTesting] = useState(false);
  const [applying, setApplying] = useState(false);
  const [applyResults, setApplyResults] = useState<ApplyResult[] | null>(null);
  const [notice, setNotice] = useState<{ type: 'success' | 'error'; text: string } | null>(null);
  const [loading, setLoading] = useState(true);
  const [leef, setLeef] = useState<LeefTemplates | null>(null);
  const [copiedTpl, setCopiedTpl] = useState<'standard' | 'with_delayed' | null>(null);

  const load = useCallback(async () => {
    try {
      const smtpRes = await fetch('/api/v1/guardium/smtp');
      if (smtpRes.ok) {
        const d = await smtpRes.json();
        setSettings(d.settings || null);
        setHostInput(d.settings?.public_host || '');
        setHostWarning(typeof d.public_host_warning === 'string' ? d.public_host_warning : '');
        setSnmpListener(d.snmp_listener || null);
        setLeef(d.leef_templates || null);
      }
    } catch {
      // Keep the last view; the 10 s poll retries.
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { load(); }, [load]);
  useEffect(() => {
    const id = setInterval(() => {
      fetch('/api/v1/guardium/smtp').then(r => r.ok ? r.json() : null).then(d => {
        if (d?.snmp_listener) setSnmpListener(d.snmp_listener);
      }).catch(() => {});
    }, 10000);
    return () => clearInterval(id);
  }, []);

  const sendSnmpTest = async () => {
    setSnmpTesting(true);
    setNotice(null);
    try {
      const { data: d, error, ok } = await fetchWithRetry<{ error?: string; detail?: string }>(
        '/api/v1/guardium/snmp/test', { method: 'POST', maxRetries: 0 },
      );
      if (!ok || !d) throw new Error(apiErrorText(error) || t('guardIngest.testSendFail'));
      setNotice({ type: 'success', text: d.detail || t('guardIngest.testSent') });
    } catch (e: unknown) {
      setNotice({ type: 'error', text: e instanceof Error ? e.message : t('guardIngest.testError') });
    } finally {
      setSnmpTesting(false);
    }
  };

  // Address Guardium sends traps to (the host's IP reachable from Guardium), not the container-internal address.
  const saveHost = async () => {
    if (!settings) return;
    setSavingHost(true);
    setNotice(null);
    setNeedsForce(false);
    try {
      const { error, ok } = await fetchWithRetry<{ status?: string }>('/api/v1/guardium/smtp', {
        method: 'POST',
        maxRetries: 0,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...settings, public_host: hostInput.trim() }),
      });
      if (!ok) {
        // Server description in the selected language (error / error_en); generic text if there is no body.
        throw new Error(apiErrorText(error) || t('guardIngest.addressSaveFail'));
      }
      setNotice({ type: 'success', text: t('guardIngest.addressSaved') });
      await load();
    } catch (e: unknown) {
      setNotice({ type: 'error', text: e instanceof Error ? e.message : t('guardIngest.addressSaveFail') });
    } finally {
      setSavingHost(false);
    }
  };

  const applySnmp = async (force = false) => {
    setApplying(true);
    setApplyResults(null);
    setNotice(null);
    setNeedsForce(false);
    try {
      if (!settings) throw new Error(t('guardIngest.settingsNotLoaded'));
      const { data: d, error, ok } = await fetchWithRetry<{
        status?: string;
        error?: string;
        error_en?: string;
        code?: string;
        results?: ApplyResult[];
      }>(`/api/v1/guardium/snmp/apply${force ? '?force=1' : ''}`, { method: 'POST', maxRetries: 0 });
      if (!ok || !d) throw new Error(apiErrorText(error) || t('guardIngest.applyRequestFail'));
      setApplyResults(Array.isArray(d.results) ? d.results : []);
      if (d.status !== 'ok') {
        setNotice({ type: 'error', text: (locale === 'en' && d.error_en) || d.error || t('guardIngest.applyIncomplete') });
        if (d.code === 'receiver_unreachable' && hostWarning === 'container_address') setNeedsForce(true);
      } else setNotice({ type: 'success', text: t('guardIngest.applySuccess') });
      load();
    } catch (e: unknown) {
      setNotice({ type: 'error', text: e instanceof Error ? e.message : t('guardIngest.applyError') });
    } finally {
      setApplying(false);
    }
  };

  const copyTemplate = async (kind: 'standard' | 'with_delayed') => {
    if (!leef) return;
    if (!(await copyText(leef[kind]))) return;
    setCopiedTpl(kind);
    setTimeout(() => setCopiedTpl(null), 2000);
  };

  const templateBlock = (kind: 'standard' | 'with_delayed') => (
    <div className="overflow-hidden rounded-lg border border-border bg-background" data-testid={`leef-template-${kind}`}>
      <div className="flex items-center justify-between gap-2 border-b border-border bg-surface-2/50 px-3 py-2">
        <span className="flex min-w-0 flex-wrap items-center gap-1.5 text-xs font-semibold text-foreground">
          {kind === 'standard'
            ? <>{t('guardIngest.tplStandard')}<InfoHint text={t('guardIngest.tplStandardNote')} side="top" /></>
            : <>
                {t('guardIngest.tplDelayed')}
                <InfoHint text={`${t('guardIngest.tplDelayWarning')} ${leef?.delayed_vars.join(', ') || ''}`} side="top" testId="leef-delay-warning" />
                {leef?.delayed_vars.map((v) => <code key={v} className="rounded bg-surface-2 px-1 font-mono text-xs font-normal text-muted">{v}</code>)}
              </>}
        </span>
        <Button variant="ghost" size="sm" onClick={() => void copyTemplate(kind)} data-testid={`leef-copy-${kind}`}>
          {copiedTpl === kind ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
          {copiedTpl === kind ? t('guardIngest.tplCopied') : t('guardIngest.tplCopy')}
        </Button>
      </div>
      <pre className="max-h-48 overflow-y-auto whitespace-pre-wrap break-all p-3 font-mono text-xs leading-relaxed text-foreground/90 custom-scrollbar">
        {leef?.[kind]}
      </pre>
    </div>
  );

  const addressDirty = !!settings && hostInput.trim() !== (settings.public_host || '');
  // Suggestion: the address the UI was opened with (usually the host's IP); not suggested if it is not an IP/name or is a local address.
  const browserHost = typeof window !== 'undefined' ? window.location.hostname : '';
  const suggestedHost = /^(\d{1,3}\.){3}\d{1,3}$/.test(browserHost) && !browserHost.startsWith('127.') && browserHost !== '0.0.0.0' ? browserHost : '';
  const num = (v: unknown) => (typeof v === 'number' ? v : Number(v) || 0);
  const externalPackets = num(snmpListener?.external_packets_total);
  const lastExternalSource = typeof snmpListener?.last_external_source === 'string' ? (snmpListener.last_external_source as string) : '';
  const lastExternalAt = typeof snmpListener?.last_external_at === 'string' ? (snmpListener.last_external_at as string) : '';
  // Listener start time: counters (packets, traps, LEEF) are in memory and count from then on.
  const listenerStartedAt = typeof snmpListener?.started_at === 'string' ? (snmpListener.started_at as string) : '';

  const listenerKpis = snmpListener && (
    <KpiRow className="grid-cols-2 md:grid-cols-5" testId="snmp-listener-kpis">
      <Kpi compact label={t('ingest.listenerState')} value={<span className="text-sm font-normal"><StatusBadge status={snmpListener.running ? 'online' : 'offline'} /></span>} />
      <Kpi compact label={t('ingest.snmpVersion')} value={<span className="text-sm font-medium">{snmpListener.v3_enabled ? 'v3 (USM)' : 'v1 / v2c'}</span>} />
      <Kpi compact label={t('ingest.snmpTraps')} value={num(snmpListener.traps_total)} />
      <Kpi compact label={t('ingest.leefForwarded')} value={num(snmpListener.leef_forwarded)} />
      <Kpi compact label={t('ingest.listenAddr')} value={
        <span className="text-sm font-medium" data-testid="snmp-listen-addr"><span className="whitespace-nowrap">{String(snmpListener.listen_addr || '')}</span> → <span className="whitespace-nowrap">{String(snmpListener.forward_addr || '')}</span></span>
      } />
    </KpiRow>
  );

  return (
    <div className="flex flex-col gap-3 p-4 sm:p-6 w-full min-w-0">
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('guardWs.subLabel')}
            value={sub}
            onChange={(v) => setSub(v as typeof sub)}
            testId="live-ingest-subtabs"
            options={[
              { id: 'receiver', label: t('ingest.snmpTitle'), testId: 'live-ingest-sub-receiver' },
              { id: 'leef', label: t('guardIngest.tplTitle'), hidden: !leef, testId: 'live-ingest-sub-leef' },
              { id: 'packets', label: t('guardIngest.packetsTitle'), testId: 'live-ingest-sub-packets' },
            ]}
          />
        }
        meta={<InfoHint text={t('ingest.liveSubtitle')} testId="live-ingest-hint" />}
      />

      {notice && <Notice tone={notice.type === 'success' ? 'ok' : 'danger'} role={notice.type === 'error' ? 'alert' : 'status'} testId="live-ingest-notice">{notice.text}</Notice>}

      {/* SNMP live stream: where Guardium sends traps, whether any arrived, and the one action that writes it into Guardium. */}
      {sub === 'receiver' && (
        <Card
          variant="setting"
          heading={t('ingest.snmpTitle')}
          description={settings ? t('guardIngest.trapReceiver', { v: settings.snmp_version === 'v3' ? 'SNMPv3' : 'SNMPv2c' }) : undefined}
          info={t('guardIngest.snmpGetNote')}
          guide="integrations/guardium/snmp-live/"
          testId="live-receiver"
          actions={canConfigure ? (
            <>
              <Button variant="primary" size="sm" onClick={() => void applySnmp()} loading={applying}
                disabled={applying || !settings || !settings.public_host || addressDirty || settings.snmp_version === 'v3'} data-testid="snmp-apply">
                {!applying && <Play className="w-3.5 h-3.5" />}
                {t('ingest.snmpApply')}
              </Button>
              {/* Shown only after the server refused an address it cannot verify; a deliberate second step, not a menu item. */}
              {needsForce && (
                <Button variant="danger" size="sm" onClick={() => void applySnmp(true)} disabled={applying} data-testid="snmp-apply-force">
                  {t('guardIngest.forceApply')}
                </Button>
              )}
              <InfoHint text={t('guardIngest.testNote')} testId="snmp-test-note" side="bottom" />
              <RowActions
                menuLabel={t('healthC.snmp.moreActions')}
                testId="snmp-apply-actions"
                items={[
                  { id: 'test', label: t('ingest.snmpTest'), icon: Send, onSelect: () => void sendSnmpTest(), disabled: snmpTesting, testId: 'snmp-test' },
                ]}
              />
            </>
          ) : <AdminOnlyNote />}
        >
          {loading ? (
            <div className="space-y-3" data-testid="live-ingest-loading">
              <Skeleton className="h-24 w-full" />
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <Skeleton className="h-14" />
                <Skeleton className="h-14" />
              </div>
              <SkeletonText lines={2} />
            </div>
          ) : !settings ? (
            <Notice tone="danger" role="alert">{t('guardIngest.settingsNotLoaded')}</Notice>
          ) : (
            <div className="space-y-3">
              <div data-testid="receiver-card">
                <div className="flex items-center gap-1 text-xs">
                  <label htmlFor="snmp-receiver-ip" className="text-muted">{t('ingest.receiverIp')}</label>
                  <InfoHint text={t('guardIngest.receiverHint')} guide="integrations/guardium/snmp-live/" side="top" testId="receiver-hint" />
                </div>
                <div className="mt-1.5 flex flex-wrap items-center gap-2">
                  <input
                    id="snmp-receiver-ip"
                    data-testid="receiver-input"
                    value={hostInput}
                    onChange={(e) => setHostInput(e.target.value)}
                    readOnly={!canConfigure}
                    onKeyDown={(e) => { if (canConfigure && e.key === 'Enter' && addressDirty && !savingHost) void saveHost(); }}
                    placeholder="192.0.2.10"
                    spellCheck={false}
                    autoComplete="off"
                    className="w-64 max-w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 font-mono text-sm text-foreground focus:outline-none focus:border-primary"
                  />
                  {canConfigure && (
                    <Button variant="secondary" size="sm" onClick={() => void saveHost()} loading={savingHost}
                      disabled={savingHost || !addressDirty || !hostInput.trim()} data-testid="receiver-save">
                      {t('guardIngest.saveAddress')}
                    </Button>
                  )}
                  {canConfigure && suggestedHost && suggestedHost !== hostInput.trim() && (
                    <Button variant="ghost" size="sm" onClick={() => setHostInput(suggestedHost)} data-testid="receiver-suggest">
                      {t('guardIngest.useAddress', { v: suggestedHost })}
                    </Button>
                  )}
                </div>
                {addressDirty && settings.public_host && <p className="mt-1.5 text-xs text-warning" data-testid="receiver-unsaved">{t('guardIngest.addressUnsaved')}</p>}
                {!addressDirty && hostWarning && (
                  <div className="mt-2" data-testid="receiver-warning" data-code={hostWarning}>
                    <Notice tone="danger" role="alert">
                      {t(`guardIngest.warn.${hostWarning}`, { v: settings.public_host, host: suggestedHost || '192.0.2.10' })}
                    </Notice>
                  </div>
                )}
              </div>
              <MetaList
                layout="grid"
                testId="reachability"
                items={[
                  { label: t('ingest.snmpPort'), value: <span className="font-mono">{settings.snmp_port || 162}/UDP</span> },
                  {
                    label: t('guardIngest.fromGuardium'),
                    value: externalPackets > 0
                      ? <span className="inline-flex flex-wrap items-center gap-1.5" data-testid="reachability-ok"><StatusBadge tone="ok" label={t('guardIngest.reachOk', { n: externalPackets })} /><span className="font-mono text-xs">{lastExternalSource || '?'}</span><span className="text-xs text-muted">{lastExternalAt ? fmtDateTime(lastExternalAt) : '?'}</span></span>
                      : <span className="inline-flex flex-wrap items-center gap-1.5" data-testid="reachability-none"><StatusBadge tone="warn" label={t('guardIngest.reachNone')} /><span className="text-xs text-muted">{listenerStartedAt ? t('guardIngest.sinceShort', { at: fmtDateTime(listenerStartedAt) }) : ''}</span></span>,
                  },
                  { label: t('guardIngest.countersLabel'), value: <span data-testid="snmp-counters-since">{listenerStartedAt ? fmtDateTime(listenerStartedAt) : t('guardIngest.countersUnknownShort')}</span> },
                ]}
              />
              {externalPackets === 0 && (
                <div data-testid="reachability-help">
                  <p className="text-xs font-medium text-foreground">{t('guardIngest.checklistTitle')}</p>
                  <Stepper
                    className="mt-2"
                    testId="reachability-steps"
                    steps={[1, 2, 3, 4].map((n) => ({ id: `check${n}`, title: t(`guardIngest.check.step${n}`), info: t(`guardIngest.check.info${n}`) }))}
                  />
                </div>
              )}
              {listenerKpis}
              {applyResults && (
                <div className="max-h-64 overflow-auto border-t border-border pt-2" data-testid="snmp-apply-results">
                  {applyResults.map((r, i) => (
                    <div key={i} className="flex items-start gap-2 border-b border-border/60 px-1 py-1.5 text-xs text-foreground">
                      <StatusBadge status={r.status === 'success' ? 'success' : r.status === 'error' ? 'failed' : 'idle'} />
                      <span className="min-w-0 break-words"><span className="font-medium">{r.step}</span>: {(locale === 'en' && r.detail_en) || r.detail}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}
        </Card>
      )}

      {/* Guardium LEEF message template: the user copies it from here and pastes it into Guardium. */}
      {sub === 'leef' && leef && (
        <Card variant="setting" heading={t('guardIngest.tplTitle')} guide="integrations/guardium/snmp-live/" testId="leef-templates">
          <Stepper
            className="mb-3"
            testId="leef-steps"
            steps={[
              { id: 'open', title: t('guardIngest.tpl.step1'), info: t('guardIngest.tpl.info1'), guide: 'integrations/guardium/snmp-live/' },
              { id: 'paste', title: t('guardIngest.tpl.step2'), info: `${t('guardIngest.tplRuleOneLine')} ${t('guardIngest.tplRuleSqlLast')}` },
              { id: 'apply', title: t('guardIngest.tpl.step3'), info: t('guardIngest.tpl.info3') },
            ]}
          />
          <div className="grid gap-3 xl:grid-cols-2">
            {templateBlock('standard')}
            {templateBlock('with_delayed')}
          </div>
        </Card>
      )}

      {/* Incoming raw packets and hex dump (diagnostics); refreshes every 2 s while shown. */}
      {sub === 'packets' && <SnmpPacketsSection />}
    </div>
  );
}
