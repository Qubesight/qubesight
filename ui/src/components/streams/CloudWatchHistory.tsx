// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { History, Play, Square, RotateCcw, AlertCircle } from 'lucide-react';
import Button from '@/components/ui/Button';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { formatZonedDate } from '@/lib/timezone';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { Field, Modal } from '@/components/assurance/shared';
import { localizeApiBody } from '@/lib/apiError';

// CloudWatch Logs history import (docs/CLOUDWATCH_HISTORY_IMPORT.md D9): one row in the add/edit dialog ("Import history": off | from a
// date | everything the group keeps) and a short status line on the integration card (state, how far back it got, events, progress; a
// group table on demand; Start / Stop / Resume). Explanations sit behind (i); the only visible sentence is the one-line AWS cost note.

interface HistoryGroup {
  log_group: string;
  state: string;
  from: string;
  to: string;
  effective_from: string;
  clamp_reason: string;
  cursor: string;
  events_stored: number;
  unparsed: number;
  progress: number;
  remaining_days: number;
  pause_reason: string;
  pause_percent: number;
  stage: string;
  last_error: string;
  owner: string;
}

export interface HistoryView {
  state: string;
  all_groups: boolean;
  groups: HistoryGroup[];
  events_stored: number;
  unparsed: number;
  progress: number;
  cursor: string;
  target: string;
  remaining_days: number;
  pause_percent: number;
  pause_reason: string;
  disk_percent: number;
  retention_days: number;
  retention_boundary: string;
}

export type HistoryMode = 'off' | 'from' | 'all';

const API = '/api/v1/cloudwatch-logs/integrations';

const yesterday = () => new Date(Date.now() - 86400000).toISOString().slice(0, 10);

const fmtDay = (s: string) => (s ? formatZonedDate(s) : '');

// history_from of the save body: undefined = field absent (not started), null = everything.
export function historyFromValue(mode: HistoryMode, date: string): string | null | undefined {
  if (mode === 'off') return undefined;
  if (mode === 'all') return null;
  return date || null;
}

/** Row of the add/edit dialog: off (default) | from a date | everything the group keeps; a one-line cost note next to it. */
export function HistoryFormRow({ mode, date, onMode, onDate, allowOff = true, className = '' }: {
  mode: HistoryMode; date: string; onMode: (m: HistoryMode) => void; onDate: (d: string) => void; allowOff?: boolean; className?: string;
}) {
  const { t } = useI18n();
  const inputCls = 'bg-surface-2 border border-border rounded-md px-2.5 py-1.5 text-xs text-foreground focus:outline-none focus:border-primary';
  return (
    <div className={className} data-testid="cwl-history-row">
      <Field label={t('cwl.history.formLabel')} info={t('cwl.history.formHint')}>
        <div className="flex items-center gap-2 flex-wrap">
          <select value={mode} onChange={(e) => onMode(e.target.value as HistoryMode)} className={inputCls} aria-label={t('cwl.history.formLabel')}>
            {allowOff && <option value="off">{t('cwl.history.modeOff')}</option>}
            <option value="from">{t('cwl.history.modeFrom')}</option>
            <option value="all">{t('cwl.history.modeAll')}</option>
          </select>
          {mode === 'from' && (
            <input type="date" value={date} max={yesterday()} onChange={(e) => onDate(e.target.value)} className={inputCls + ' font-mono'} aria-label={t('cwl.history.fromDate')} />
          )}
          {mode !== 'off' && <span className="text-xs text-muted" data-testid="cwl-history-cost">{t('cwl.history.costNote')}</span>}
        </div>
      </Field>
    </div>
  );
}

const STATE_TONE: Record<string, BadgeTone> = {
  running: 'running', pending: 'running', done: 'ok', paused_disk: 'warn', paused_license: 'warn', stopped: 'neutral', error: 'danger',
};

function StateBadge({ state }: { state: string }) {
  const { t } = useI18n();
  return <StatusBadge tone={STATE_TONE[state] || 'neutral'} label={t(`cwl.history.state.${state}`)} />;
}

/** Short pause / wait explanation. */
function pauseText(t: (k: string, p?: Record<string, string>) => string, v: { state: string; pause_reason: string; pause_percent: number; stage?: string }, limit: number): string {
  if (v.state === 'paused_disk') {
    if (v.pause_reason === 'guard') return t('cwl.history.pauseGuard');
    if (v.pause_reason === 'restore') return t('cwl.history.pauseRestore');
    return t('cwl.history.pauseDisk', { pct: String(Math.round(v.pause_percent)), limit: String(limit), resume: String(limit - 5) });
  }
  if (v.state === 'paused_license') return t('cwl.history.pauseLicense');
  if (v.stage === 'archive') return t('cwl.history.stageArchive');
  if (v.stage === 'live') return t('cwl.history.stageLive');
  return '';
}

/** History line of an integration card. */
export function HistoryCardLine({ id, name, history, canEdit, nf, onChanged, onNotice }: {
  id: string; name: string; history: HistoryView | undefined; canEdit: boolean; nf: Intl.NumberFormat;
  onChanged: () => void; onNotice: (type: 'success' | 'error', message: string) => void;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [starting, setStarting] = useState(false);
  const h = history;
  const state = h?.state || 'none';
  const limit = h?.disk_percent || 70;

  const post = async (path: string, body?: unknown) => {
    setBusy(true);
    try {
      const res = await fetch(`${API}/${encodeURIComponent(id)}/history${path}`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body ?? {}),
      });
      const data = localizeApiBody(await res.json().catch(() => ({}))) as { error?: string; message?: string };
      if (!res.ok) throw new Error(data.error || t('cwl.history.actionFailed'));
      onNotice('success', data.message || t('cwl.history.actionOk'));
      onChanged();
      return true;
    } catch (e) {
      onNotice('error', e instanceof Error ? e.message : String(e));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const retention = h?.retention_boundary ? t('cwl.history.retentionNote', { date: fmtDay(h.retention_boundary) }) : '';
  const hint = [t('cwl.history.cardHint', { limit: String(limit), resume: String(limit - 5) }), retention].filter(Boolean).join(' ');
  const pct = Math.max(0, Math.min(100, Math.round((h?.progress || 0) * 100)));
  const extra = h ? pauseText(t, h, limit) : '';

  return (
    <div className="mt-3 pt-3 border-t border-border" data-testid="cwl-history-line">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1 flex items-center gap-x-3 gap-y-1 flex-wrap text-xs pt-1">
          <span className="text-muted flex items-center">{t('cwl.history.title')}<InfoHint text={hint} guide="integrations/aws-cloudwatch/" className="ml-1" /></span>
          {state === 'none' ? (
            <span className="text-muted">{t('cwl.history.notStarted')}</span>
          ) : (
            <>
              <StateBadge state={state} />
              <span className="text-foreground">
                {h?.cursor && h.target
                  ? t('cwl.history.backTo', { date: fmtDay(h.cursor), target: fmtDay(h.target) })
                  : t('cwl.history.preparing')}
              </span>
              <span className="text-muted tabular-nums">{t('cwl.history.events', { n: nf.format(h?.events_stored || 0) })}</span>
              {(h?.unparsed || 0) > 0 && <span className="text-muted tabular-nums">{t('cwl.history.unparsed', { n: nf.format(h!.unparsed) })}</span>}
              {extra && <span className={state === 'paused_disk' ? 'text-warning' : 'text-muted'}>{extra}</span>}
              {(h?.groups || []).length > 0 && (
                <button type="button" onClick={() => setOpen(!open)} className="text-primary font-medium cursor-pointer" aria-expanded={open}>
                  {open ? t('cwl.history.hideGroups') : t('cwl.history.showGroups', { n: String(h!.groups.length) })}
                </button>
              )}
            </>
          )}
        </div>
        {canEdit && (
          <div className="flex items-center gap-1.5 shrink-0">
            {(state === 'none' || state === 'done') && (
              <Button variant="secondary" size="xs" onClick={() => setStarting(true)} disabled={busy}>
                <Play className="w-3.5 h-3.5" aria-hidden="true" />{state === 'none' ? t('cwl.history.start') : t('cwl.history.startOlder')}
              </Button>
            )}
            {['pending', 'running', 'paused_disk', 'paused_license'].includes(state) && (
              <Button variant="secondary" size="xs" onClick={() => post('/stop')} disabled={busy}>
                {busy ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Square className="w-3.5 h-3.5" aria-hidden="true" />}{t('cwl.history.stop')}
              </Button>
            )}
            {(state === 'stopped' || state === 'error') && (
              <Button variant="secondary" size="xs" onClick={() => post('/resume')} disabled={busy}>
                {busy ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" aria-hidden="true" />}{t('cwl.history.resume')}
              </Button>
            )}
          </div>
        )}
      </div>
      {state !== 'none' && (
        <div className="mt-1.5 h-1 rounded-full bg-surface-2" role="progressbar" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100} aria-label={t('cwl.history.title')}>
          <div className="h-1 rounded-full bg-primary" style={{ width: `${pct}%` }} />
        </div>
      )}
      {open && h && h.groups.length > 0 && (
        <div className="mt-2 overflow-x-auto max-h-48 overflow-y-auto custom-scrollbar">
          <table className="w-full text-xs">
            <thead>
              <tr className="text-left text-muted border-b border-border/60">
                <th className="py-1 pr-3 font-semibold">{t('cwl.table.group')}</th>
                <th className="py-1 pr-3 font-semibold">{t('cwl.history.colState')}</th>
                <th className="py-1 pr-3 font-semibold">{t('cwl.history.colBackTo')}</th>
                <th className="py-1 pr-3 font-semibold">{t('cwl.history.colTarget')}</th>
                <th className="py-1 pr-3 font-semibold text-right">{t('cwl.table.events')}</th>
                <th className="py-1 pr-3 font-semibold text-right">{t('cwl.table.quarantined')}</th>
                <th className="py-1 font-semibold">{t('cwl.history.colNote')}</th>
              </tr>
            </thead>
            <tbody>
              {h.groups.map((g) => {
                const note = g.last_error || pauseText(t, g, limit) || (g.clamp_reason ? t(`cwl.history.clamp.${g.clamp_reason}`) : '');
                return (
                  <tr key={g.log_group} className="border-b border-border/30 last:border-0">
                    <td className="py-1 pr-3 font-mono text-foreground max-w-[20rem] truncate" title={g.log_group}>{g.log_group}</td>
                    <td className="py-1 pr-3"><StateBadge state={g.state} /></td>
                    <td className="py-1 pr-3 font-mono text-muted whitespace-nowrap">{g.cursor && g.to && g.cursor !== g.to ? fmtDay(g.cursor) : '—'}</td>
                    <td className="py-1 pr-3 font-mono text-muted whitespace-nowrap">{g.effective_from ? fmtDay(g.effective_from) : '—'}</td>
                    <td className="py-1 pr-3 font-mono text-right text-foreground tabular-nums">{nf.format(g.events_stored)}</td>
                    <td className="py-1 pr-3 font-mono text-right text-muted tabular-nums">{nf.format(g.unparsed)}</td>
                    <td className={`py-1 max-w-[18rem] ${g.last_error ? 'text-danger' : 'text-muted'}`} title={note}>
                      {note ? <span className="flex items-center gap-1 min-w-0">{g.last_error && <AlertCircle className="w-3 h-3 shrink-0" />}<span className="truncate">{note}</span></span> : '—'}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {starting && (
        <StartHistoryDialog name={name} busy={busy} onClose={() => setStarting(false)}
          onStart={async (from) => { if (await post('', { from })) setStarting(false); }} />
      )}
    </div>
  );
}

/** Start from the card: from a date or everything; with the cost note. */
function StartHistoryDialog({ name, busy, onClose, onStart }: { name: string; busy: boolean; onClose: () => void; onStart: (from: string | null) => void }) {
  const { t } = useI18n();
  const [mode, setMode] = useState<HistoryMode>('all');
  const [date, setDate] = useState('');
  const valid = mode === 'all' || (mode === 'from' && date !== '');
  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      testId="cwl-history-start-dialog"
      title={<span className="flex items-center gap-2"><History className="w-4 h-4" />{t('cwl.history.startTitle', { name })}</span>}
      footer={(
        <>
          <button onClick={onClose} disabled={busy} className="px-3.5 py-1.5 rounded-lg border border-border bg-surface-2 text-xs font-semibold text-foreground cursor-pointer disabled:opacity-50">{t('cwl.history.cancel')}</button>
          <button onClick={() => onStart(historyFromValue(mode, date) ?? null)} disabled={busy || !valid}
            className="px-4 py-1.5 rounded-lg bg-primary hover:brightness-110 text-primary-foreground text-xs font-bold flex items-center gap-1.5 cursor-pointer disabled:opacity-50 transition">
            {busy && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}{t('cwl.history.start')}
          </button>
        </>
      )}
    >
      <HistoryFormRow mode={mode} date={date} onMode={setMode} onDate={setDate} allowOff={false} />
    </Modal>
  );
}
