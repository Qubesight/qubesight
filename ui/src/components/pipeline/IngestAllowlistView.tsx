// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useState } from 'react';
import { AlertTriangle, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { pickLang } from '@/lib/briefing';
import { SkeletonPanel, SkeletonTable } from '@/components/ui/Skeleton';
import { fmtDateTime, fmtNum } from '@/lib/format';
import { Btn, ErrorBox, Field, TextInput, apiCall, useApi } from '@/components/assurance/shared';
import Button from '@/components/ui/Button';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';

// Stream Sources -> Access allowlist (Syslog/SNMP): source IP allowlist of the log intake endpoints (Vector syslog TCP 5140, SNMP trap
// UDP 162). The endpoints do not authenticate; while the list is enforced only events from listed addresses are accepted (server:
// internal/api/ingest_allowlist.go). Admin only.

interface Entry {
  cidr: string;
  note: string;
  added_by?: string;
  added_at?: string;
}
interface Device {
  ip: string;
  name: string;
  kind: 'cm' | 'device';
  covered_by: string;
  hint?: string;
  hint_en?: string;
}
interface View {
  setting: { mode: 'off' | 'enforce'; entries: Entry[]; updated_by?: string; updated_at?: string };
  devices: Device[];
  vector: { expected_marker: string; current_marker: string; in_sync: boolean; config_present: boolean; error?: string };
  warnings: string[];
  warnings_en?: string[];
}
interface Suggestion {
  ip: string;
  label: string;
  sources: string[];
  events: number;
  rejected: number;
  last_seen?: string | null;
  covered_by: string;
  hint?: string;
  hint_en?: string;
}
interface SuggestResp {
  days: number;
  suggestions: Suggestion[];
  partial_errors: string[];
}
interface RejectedRow {
  transport: 'syslog' | 'snmp';
  source_ip: string;
  rejected: number;
  last_rejected_at?: string | null;
  hint?: string;
  hint_en?: string;
}
interface RejectedResp {
  days: number;
  total_rejected: number;
  rows: RejectedRow[];
  snmp?: { source_rejected?: number; last_rejected_source?: string; last_rejected_at?: string };
}

const API = '/api/v1/system/ingest-allowlist';

// Rough client-side format check (the server validates for real): IPv4/IPv6 address with an optional /prefix.
const CIDR_RE = /^(?:(?:\d{1,3}\.){3}\d{1,3}(?:\/\d{1,2})?|[0-9a-fA-F:.]*:[0-9a-fA-F:.]*(?:\/\d{1,3})?)$/;

/** Whether an address falls into a listed entry (IPv4 ranges; IPv6 exact match). Live hint for suggestions and devices; the server computes it too. */
function ipv4ToInt(ip: string): number | null {
  const p = ip.split('.');
  if (p.length !== 4) return null;
  let n = 0;
  for (const x of p) {
    const v = Number(x);
    if (!/^\d{1,3}$/.test(x) || v > 255) return null;
    n = n * 256 + v;
  }
  return n;
}
function coveredBy(entries: Entry[], ip: string): string {
  const n = ipv4ToInt(ip);
  for (const e of entries) {
    const [base, pfx] = e.cidr.split('/');
    if (n === null || base.includes(':')) {
      if (e.cidr === ip) return e.cidr;
      continue;
    }
    const b = ipv4ToInt(base);
    if (b === null) continue;
    const bits = pfx === undefined ? 32 : Number(pfx);
    const mask = bits === 0 ? 0 : (0xffffffff << (32 - bits)) >>> 0;
    if (((n & mask) >>> 0) === ((b & mask) >>> 0)) return e.cidr;
  }
  return '';
}

// The note of the row the installer adds is a stored text (ingestallow.seedNote) that older installations wrote in Turkish. The two known
// texts are shown in the UI language (and saved in it on the next save); a note the user wrote stays as it is.
const SEED_NOTES = { tr: 'kurulum: sunucunun ağı', en: 'install: server network' } as const;
function localizeSeedNote(e: Entry, locale: string): Entry {
  if (e.added_by !== 'install' || (e.note !== SEED_NOTES.tr && e.note !== SEED_NOTES.en)) return e;
  const note = locale === 'en' ? SEED_NOTES.en : SEED_NOTES.tr;
  return note === e.note ? e : { ...e, note };
}

export default function IngestAllowlistView() {
  const { t, locale } = useI18n();
  const { data, loading, error, reload, setData } = useApi<View>(API);
  const [mode, setMode] = useState<'off' | 'enforce'>('off');
  const [entries, setEntries] = useState<Entry[]>([]);
  const [dirty, setDirty] = useState(false);
  const [cidr, setCidr] = useState('');
  const [note, setNote] = useState('');
  const [inputErr, setInputErr] = useState('');
  const [saving, setSaving] = useState(false);
  const [saveErr, setSaveErr] = useState('');
  const [savedAt, setSavedAt] = useState(0);
  const [sugg, setSugg] = useState<SuggestResp | null>(null);
  const [suggLoading, setSuggLoading] = useState(false);
  const [suggErr, setSuggErr] = useState('');
  const rejected = useApi<RejectedResp>(`${API}/rejected?days=7`, 60000);

  // The server setting replaces the draft only while nothing is unsaved, so a refresh never overwrites the user's edits.
  useEffect(() => {
    if (data && !dirty) {
      setMode(data.setting.mode);
      setEntries((data.setting.entries || []).map((e) => localizeSeedNote(e, locale)));
    }
  }, [data, dirty, locale]);

  const addEntry = (raw: string, n: string): boolean => {
    const c = raw.trim();
    if (!CIDR_RE.test(c)) {
      setInputErr(t('ingestAllow.invalidCidr'));
      return false;
    }
    if (entries.some((e) => e.cidr === c)) {
      setInputErr(t('ingestAllow.duplicate'));
      return false;
    }
    setEntries((cur) => [...cur, { cidr: c, note: n.trim() }]);
    setDirty(true);
    setInputErr('');
    return true;
  };

  const save = async () => {
    setSaving(true);
    setSaveErr('');
    const r = await apiCall<View>('PUT', API, { mode, entries: entries.map((e) => ({ cidr: e.cidr, note: e.note })) });
    setSaving(false);
    if (!r.ok || !r.data) {
      setSaveErr(r.error);
      return;
    }
    setDirty(false);
    setData(r.data);
    setMode(r.data.setting.mode);
    setEntries(r.data.setting.entries || []);
    setSavedAt(Date.now());
    void rejected.reload();
  };

  const discard = () => {
    setDirty(false);
    setSaveErr('');
    if (data) {
      setMode(data.setting.mode);
      setEntries(data.setting.entries || []);
    }
  };

  const fetchSuggestions = async () => {
    setSuggLoading(true);
    setSuggErr('');
    const r = await apiCall<SuggestResp>('GET', `${API}/suggest`);
    setSuggLoading(false);
    if (r.ok && r.data) setSugg(r.data);
    else setSuggErr(r.error);
  };

  const srcLabel = (s: string) => {
    const k = `ingestAllow.src.${s}`;
    const v = t(k);
    return v === k ? s : v;
  };
  const transportLabel = (s: string) => (s === 'snmp' ? 'SNMP' : 'Syslog');

  const suggestions = useMemo(
    () => (sugg?.suggestions || []).map((s) => ({ ...s, covered_by: coveredBy(entries, s.ip) })),
    [sugg, entries],
  );
  const uncoveredSuggestions = suggestions.filter((s) => !s.covered_by);

  if (!data && loading) {
    return (
      <div className="space-y-4">
        <SkeletonPanel />
        <SkeletonTable rows={4} cols={4} />
      </div>
    );
  }
  if (!data && error) return <ErrorBox error={`${t('ingestAllow.loadError')}: ${error}`} onRetry={reload} />;
  if (!data) return null;

  const enforcing = data.setting.mode === 'enforce';
  const devices = (data.devices || []).map((d) => ({ ...d, covered_by: coveredBy(entries, d.ip) }));
  const vectorTone = data.vector.error ? 'danger' : data.vector.in_sync ? 'ok' : 'warn';
  const vectorLabel = data.vector.error
    ? t('ingestAllow.vectorErrorShort')
    : !data.vector.config_present
      ? t('ingestAllow.vectorMissingShort')
      : data.vector.in_sync
        ? t('ingestAllow.vectorInSyncShort')
        : t('ingestAllow.vectorOutOfSyncShort');
  const vectorTitle = data.vector.error
    ? t('ingestAllow.vectorError', { e: data.vector.error })
    : !data.vector.config_present
      ? t('ingestAllow.vectorMissing')
      : data.vector.in_sync
        ? t('ingestAllow.vectorInSync')
        : t('ingestAllow.vectorOutOfSync');
  const addAction = (id: string, onSelect: () => void, hidden: boolean) => ({ id, label: t('ingestAllow.add'), icon: Plus, onSelect, hidden });

  const entryColumns: Column<Entry>[] = [
    { key: 'cidr', header: t('ingestAllow.colCidr'), render: (r) => <span className="font-mono text-xs">{r.cidr}</span> },
    {
      key: 'note',
      header: t('ingestAllow.colNote'),
      render: (r) => (
        <TextInput
          value={r.note}
          maxLength={200}
          aria-label={`${t('ingestAllow.colNote')} ${r.cidr}`}
          onChange={(e) => {
            const v = e.target.value;
            setEntries((cur) => cur.map((x) => (x.cidr === r.cidr ? { ...x, note: v } : x)));
            setDirty(true);
          }}
        />
      ),
    },
    { key: 'added_by', header: t('ingestAllow.colAddedBy'), className: 'text-xs', render: (r) => r.added_by || '—' },
    { key: 'added_at', header: t('ingestAllow.colAddedAt'), className: 'whitespace-nowrap text-xs', render: (r) => (r.added_at ? fmtDateTime(r.added_at) : '—') },
  ];

  const deviceColumns: Column<Device>[] = [
    { key: 'ip', header: t('ingestAllow.colIp'), render: (r) => (
      <span className="font-mono text-xs">
        {r.ip}
        {r.hint && <span className="mt-0.5 block whitespace-normal font-sans text-muted" data-testid="ingest-local-hint">{pickLang(locale, r.hint, r.hint_en)}</span>}
      </span>
    ) },
    { key: 'name', header: t('ingestAllow.colLabel'), className: 'text-xs', render: (r) => r.name || '—' },
    { key: 'kind', header: t('ingestAllow.colKind'), className: 'text-xs', render: (r) => (r.kind === 'cm' ? t('ingestAllow.deviceCm') : t('ingestAllow.deviceUnit')) },
    {
      key: 'covered_by',
      header: t('ingestAllow.colCoverage'),
      render: (r) => (r.covered_by ? <StatusBadge tone="ok" label={t('ingestAllow.coveredBy', { c: r.covered_by })} /> : <StatusBadge status="not_in_list" label={t('ingestAllow.notCovered')} />),
    },
  ];

  const suggestionColumns: Column<Suggestion>[] = [
    { key: 'ip', header: t('ingestAllow.colIp'), render: (r) => <span className="font-mono text-xs">{r.ip}</span> },
    { key: 'label', header: t('ingestAllow.colLabel'), className: 'text-xs', render: (r) => r.label || '—' },
    { key: 'sources', header: t('ingestAllow.colSources'), className: 'text-xs', render: (r) => r.sources.map(srcLabel).join(', ') },
    { key: 'events', header: t('ingestAllow.colEvents'), render: (r) => fmtNum(r.events), className: 'text-right tabular-nums text-xs', headerClassName: 'text-right' },
    { key: 'rejected', header: t('ingestAllow.colRejected'), render: (r) => (r.rejected ? fmtNum(r.rejected) : '—'), className: 'text-right tabular-nums text-xs', headerClassName: 'text-right' },
    { key: 'last_seen', header: t('ingestAllow.colLastSeen'), render: (r) => (r.last_seen ? fmtDateTime(r.last_seen) : '—'), className: 'whitespace-nowrap text-xs' },
    { key: 'covered_by', header: t('ingestAllow.colCoverage'), render: (r) => (r.covered_by ? <StatusBadge tone="ok" label={t('ingestAllow.inList', { c: r.covered_by })} /> : <StatusBadge status="not_in_list" label={t('ingestAllow.notCovered')} />) },
  ];

  const rejectedColumns: Column<RejectedRow>[] = [
    { key: 'transport', header: t('ingestAllow.colTransport'), className: 'text-xs', render: (r) => transportLabel(r.transport) },
    { key: 'source_ip', header: t('ingestAllow.colIp'), render: (r) => (r.source_ip === '*' ? t('ingestAllow.anyOverflow') : <span className="font-mono text-xs">{r.source_ip || '—'}{r.hint && <span className="mt-0.5 block whitespace-normal font-sans text-muted" data-testid="ingest-local-hint">{pickLang(locale, r.hint, r.hint_en)}</span>}</span>) },
    { key: 'rejected', header: t('ingestAllow.colRejected'), render: (r) => fmtNum(r.rejected), className: 'text-right tabular-nums text-xs', headerClassName: 'text-right' },
    { key: 'last_rejected_at', header: t('ingestAllow.colLastRejected'), render: (r) => (r.last_rejected_at ? fmtDateTime(r.last_rejected_at) : '—'), className: 'whitespace-nowrap text-xs' },
  ];

  return (
    <div className="grid items-start gap-4 xl:grid-cols-2" data-testid="ingest-allowlist">
      <div className="flex min-w-0 flex-col gap-4">
        <Card variant="setting" testId="ingest-allowlist-mode" heading={
          <span className="inline-flex flex-wrap items-center gap-2">
            {t('ingestAllow.title')}
            <StatusBadge tone={enforcing ? 'ok' : 'danger'} label={enforcing ? t('ingestAllow.modeOn') : t('ingestAllow.modeOff')} />
          </span>
        } info={`${t('ingestAllow.sub')} ${t('ingestAllow.info')}`}>
          {!enforcing && (
            <div className="flex gap-2 rounded-md border border-danger/40 p-3 text-xs" role="alert" data-testid="ingest-allowlist-open">
              <AlertTriangle className="w-4 h-4 text-danger shrink-0 mt-0.5" aria-hidden="true" />
              <div>
                <p className="font-medium text-danger">{t('ingestAllow.offWarnTitle')}</p>
                <p className="text-foreground mt-0.5">{t('ingestAllow.offWarnBody')}</p>
              </div>
            </div>
          )}
          <div className="flex flex-wrap items-center gap-4">
            <Switch
              checked={mode === 'enforce'}
              showLabel
              label={t('ingestAllow.modeLabel')}
              testId="ingest-allowlist-enforce"
              onChange={(b) => {
                setMode(b ? 'enforce' : 'off');
                setDirty(true);
              }}
            />
            <StatusBadge tone={vectorTone} label={vectorLabel} title={vectorTitle} testId="ingest-allowlist-vector" />
          </div>
          {mode === 'enforce' && !enforcing && <p className="text-xs text-warning">{t('ingestAllow.enforceHint')}</p>}
          {data.setting.updated_by && data.setting.updated_at && (
            <MetaList items={[
              { label: t('ingestAllow.lastChangeBy'), value: data.setting.updated_by },
              { label: t('ingestAllow.lastChangeAt'), value: fmtDateTime(data.setting.updated_at) },
            ]} />
          )}
          {(data.warnings || []).length > 0 && (
            <div role="status" className="rounded-md border border-warning/40 p-3 text-xs space-y-1">
              <p className="font-medium text-warning">{t('ingestAllow.warningsTitle')}</p>
              {data.warnings.map((w, i) => (
                <p key={w} className="text-foreground">{locale === 'en' && data.warnings_en?.length === data.warnings.length ? data.warnings_en[i] : w}</p>
              ))}
            </div>
          )}
        </Card>

        <Card
          variant="setting"
          testId="ingest-allowlist-entries"
          heading={t('ingestAllow.entriesTitle')}
          footer={
            <>
              {dirty && <span className="mr-auto"><StatusBadge tone="warn" label={t('ingestAllow.unsaved')} /></span>}
              {!dirty && savedAt > 0 && <span className="mr-auto"><StatusBadge tone="ok" label={t('ingestAllow.saved')} /></span>}
              <Button variant="secondary" size="sm" onClick={discard} disabled={!dirty || saving}>
                {t('ingestAllow.discard')}
              </Button>
              <Button variant="primary" size="sm" onClick={save} disabled={!dirty} loading={saving} data-testid="ingest-allowlist-save">
                {t('ingestAllow.save')}
              </Button>
            </>
          }
        >
          {saveErr && (
            <div className="rounded-md border border-danger/40 p-3 text-xs text-danger" role="alert">
              {saveErr}
            </div>
          )}
          <form
            className="flex flex-wrap items-start gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (addEntry(cidr, note)) {
                setCidr('');
                setNote('');
              }
            }}
          >
            <Field label={t('ingestAllow.colCidr')} required hint={t('ingestAllow.entriesSubtitle')} guide="administration/ingest-allowlist/" className="w-64 max-w-full">
              <TextInput value={cidr} onChange={(e) => setCidr(e.target.value)} placeholder={t('ingestAllow.addCidrPh')} className="font-mono" />
              {inputErr && <p className="mt-1 text-xs text-danger" role="alert">{inputErr}</p>}
            </Field>
            <Field label={t('ingestAllow.colNote')} className="w-56 max-w-full">
              <TextInput value={note} onChange={(e) => setNote(e.target.value)} placeholder={t('ingestAllow.addNotePh')} maxLength={200} />
            </Field>
            <div className="mt-[22px]">
              <Btn type="submit" size="md">
                <Plus className="w-3.5 h-3.5" aria-hidden="true" />
                {t('ingestAllow.add')}
              </Btn>
            </div>
          </form>
          <DataTable
            testId="ingest-allowlist-table"
            rowTestId="ingest-allowlist-row"
            ariaLabel={t('ingestAllow.entriesTitle')}
            columns={entryColumns}
            rows={entries}
            rowKey={(r) => r.cidr}
            emptyTitle={t('ingestAllow.emptyEntries')}
            dense
            rowActions={(r) => (
              <RowActions
                testId={`ingest-allowlist-actions-${r.cidr}`}
                menuLabel={r.cidr}
                items={[{
                  id: 'remove', label: t('ingestAllow.remove'), icon: Trash2, danger: true,
                  onSelect: () => {
                    setEntries((cur) => cur.filter((x) => x.cidr !== r.cidr));
                    setDirty(true);
                  },
                }]}
              />
            )}
          />
        </Card>
      </div>

      <div className="flex min-w-0 flex-col gap-4">
        <Card testId="ingest-allowlist-devices">
          <CardHeader title={t('ingestAllow.devicesTitle')} info={t('ingestAllow.devicesSubtitle')} />
          <DataTable
            columns={deviceColumns}
            rows={devices}
            rowKey={(r) => r.ip}
            emptyTitle={t('ingestAllow.noDevices')}
            dense
            rowActions={(r) => (
              <RowActions menuLabel={r.ip} items={[addAction('add', () => addEntry(r.ip, r.name || (r.kind === 'cm' ? 'Guardium CM' : 'Guardium')), !!r.covered_by)]} />
            )}
          />
        </Card>

        <Card testId="ingest-allowlist-suggestions">
          <CardHeader
            title={t('ingestAllow.suggestTitle')}
            info={t('ingestAllow.suggestSubtitle', { n: sugg?.days || 30 })}
            actions={
              <>
                {uncoveredSuggestions.length > 1 && (
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => {
                      setEntries((cur) => [...cur, ...uncoveredSuggestions.filter((s) => !cur.some((e) => e.cidr === s.ip)).map((s) => ({ cidr: s.ip, note: s.label || '' }))]);
                      setDirty(true);
                    }}
                  >
                    {t('ingestAllow.addAll')}
                  </Button>
                )}
                <Button variant="secondary" size="sm" onClick={fetchSuggestions} loading={suggLoading} data-testid="ingest-allowlist-suggest">
                  <RefreshCw className="w-3.5 h-3.5" aria-hidden="true" />
                  {t('ingestAllow.fetchSuggest')}
                </Button>
              </>
            }
          />
          <div className="p-3">
            {suggErr && <ErrorBox error={suggErr} onRetry={fetchSuggestions} />}
            {!sugg && suggLoading && <SkeletonTable rows={4} cols={6} />}
            {!sugg && !suggLoading && !suggErr && <p className="text-xs text-muted" data-empty-state="">{t('ingestAllow.suggestIdle')}</p>}
            {sugg && (
              <div className="space-y-2">
                {(sugg.partial_errors || []).length > 0 && <p role="status" className="text-xs text-warning">{t('ingestAllow.partial', { e: sugg.partial_errors.join('; ') })}</p>}
                <DataTable
                  columns={suggestionColumns}
                  rows={suggestions}
                  rowKey={(r) => r.ip}
                  emptyTitle={t('ingestAllow.noSuggestions')}
                  dense
                  rowActions={(r) => <RowActions menuLabel={r.ip} items={[addAction('add', () => addEntry(r.ip, r.label || ''), !!r.covered_by)]} />}
                />
              </div>
            )}
          </div>
        </Card>

        <Card testId="ingest-allowlist-rejected">
          <CardHeader title={t('ingestAllow.rejectedTitle')} info={t('ingestAllow.rejectedSubtitle', { n: rejected.data?.days || 7 })} />
          <div className="p-3">
            {!rejected.data && rejected.loading ? (
              <SkeletonTable rows={3} cols={4} />
            ) : !rejected.data && rejected.error ? (
              <ErrorBox error={rejected.error} onRetry={rejected.reload} />
            ) : (
              <div className="space-y-3">
                <KpiRow className="grid-cols-2">
                  <Kpi compact label={t('ingestAllow.totalRejected')} value={fmtNum(rejected.data?.total_rejected || 0)} tone={(rejected.data?.total_rejected || 0) > 0 ? 'warning' : 'default'} />
                  {rejected.data?.snmp && (
                    <Kpi
                      compact
                      label={t('ingestAllow.snmpLive')}
                      value={fmtNum(rejected.data.snmp.source_rejected || 0)}
                      sub={rejected.data.snmp.last_rejected_source ? t('ingestAllow.lastRejected', { ip: rejected.data.snmp.last_rejected_source }) : undefined}
                    />
                  )}
                </KpiRow>
                <DataTable
                  columns={rejectedColumns}
                  rows={rejected.data?.rows || []}
                  rowKey={(r) => `${r.transport}-${r.source_ip}`}
                  emptyTitle={t('ingestAllow.noRejected')}
                  dense
                  rowActions={(r) => (
                    <RowActions menuLabel={r.source_ip} items={[addAction('add', () => addEntry(r.source_ip, ''), !(r.source_ip && r.source_ip !== '*' && !coveredBy(entries, r.source_ip)))]} />
                  )}
                />
              </div>
            )}
          </div>
        </Card>
      </div>
    </div>
  );
}
