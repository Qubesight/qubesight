// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Dashboards -> Security -> event -> Investigate: evidence gathered by code for one event (timeline, session, novelties against the user's earlier behaviour,
// sensitive objects, change-log matches, threat signals) and the language model's assessment written from that evidence.
// Evidence comes first (fast), the assessment is requested afterwards; the model cites the evidence (E1, T3, S1 ...), and clicking a citation highlights the row.
// With an active large model (Enterprise) Investigate is a chat: the first message is the model's semantic assessment (what happened, pattern, routine or attack,
// impact, what to do), then questions are asked in the same panel; the model digs deeper with tools (security events, report, signals) when needed.
// The evidence (gathered by code) sits in a collapsible section below the chat.

import React, { useEffect, useState } from 'react';
import { AlertTriangle, FileText, ShieldAlert, ShieldCheck, ShieldQuestion } from 'lucide-react';
import AiChat from '@/components/assistant/AiChat';
import { chatContextBlock, investigateLayout, useChatStatus, type ChatStatus } from '@/lib/aiChat';
import { useRouter } from 'next/navigation';
import { useI18n } from '@/i18n';
import { fmtFixed } from '@/lib/format';
import { fetchWithRetry } from '@/lib/api';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import Link from 'next/link';
import { useAIJob } from '@/lib/useAIJob';
import { apiErrorText } from '@/lib/apiError';
import { Modal } from '@/components/assurance/shared';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtDashTime, fmtNum } from '@/components/dashboards/shared';
import MetaList from '@/components/ui/MetaList';
import { SessionTimelineButton } from '@/components/sessionTimeline/SessionTimelinePanel';

export interface InvestigateSubject {
  key?: string; title?: string; time: string; user?: string; ip?: string; server?: string; db?: string; session_id?: string;
  program?: string; verb?: string; objects?: string; sql?: string;
}

type Loc = { tr: string; en: string };
interface Ev { id: string; time: string; user: string; client: string; server: string; db: string; cls: string; verb: string; objects: string; sql: string; ok: boolean; sensitive?: boolean; program?: string; session_id?: string }
interface Evidence {
  subject?: InvestigateSubject;
  from: string; to: string; focal?: Ev; timeline: Ev[]; session: Ev[];
  stats: { window_events: number; window_failed: number; by_class?: Record<string, number>; objects: string[]; databases: string[]; baseline_days: number;
    baseline_per_hour: number; window_per_hour: number; new_client?: boolean; new_program?: boolean; new_database?: boolean; new_classes?: string[]; off_hours: boolean };
  sensitive: { id: string; db: string; object: string; level: string; labels: string[] }[];
  changes: { id: string; time: string; change: string; status: string; ticket_key?: string }[];
  signals: { id: string; kind: string; rule?: string; severity: string; entity: string; template: string; last_seen: string; events: number }[];
  notes: Loc[];
  report?: { name: string; params: { key: string; value: string }[]; from: string; to: string };
  logins?: { failed: number; succeeded: number; accounts_tried?: string[]; clients_used?: string[]; first_failed?: string; last_failed?: string;
    success_after_failure: boolean; peak_per_minute: number; reasons?: string[] };
}
interface Assessment { verdict: 'benign' | 'suspicious' | 'malicious' | 'needs_more_info'; confidence: string; summary: string; findings: { text: string; evidence: string[] }[]; next_steps: string[] }
interface Resp { evidence: Evidence; assessment?: Assessment; ai_error?: Loc; llm?: { source: string; provider?: string; model?: string; fallback?: Loc } }

const VERDICT: Record<Assessment['verdict'], { tone: 'success' | 'warning' | 'danger' | 'neutral'; icon: React.ElementType }> = {
  benign: { tone: 'success', icon: ShieldCheck }, suspicious: { tone: 'warning', icon: ShieldAlert }, malicious: { tone: 'danger', icon: ShieldAlert },
  needs_more_info: { tone: 'neutral', icon: ShieldQuestion },
};

async function post(body: unknown): Promise<{ data: Resp | null; err: string }> {
  const r = await fetchWithRetry<Resp>('/api/v1/analysis/investigate', {
    method: 'POST', maxRetries: 0, useCache: false, bypassCache: true, timeoutMs: 100000, // evidence gathering only (at most 90 s on the server); the model step is a job plus polling
    headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
  });
  return { data: r.ok ? (r.data as Resp) : null, err: r.ok ? '' : apiErrorText(r.error) || `HTTP ${r.status}` };
}

/** State tones are status badges; the neutral tone is plain metadata text (counts are not badges). */
function Tag({ tone, children }: { tone: 'success' | 'warning' | 'danger' | 'info' | 'neutral'; children: React.ReactNode }) {
  if (tone === 'neutral') return <span className="text-xs text-muted whitespace-nowrap">{children}</span>;
  return <StatusBadge tone={tone} label={children} />;
}

export default function InvestigatePanel({ subject, onClose }: { subject: InvestigateSubject; onClose: () => void }) {
  const { status } = useChatStatus();
  const { t } = useI18n();
  if (!status) {
    return <Modal open wide onClose={onClose} title={t('inv.button')}><p className="text-xs text-muted">{t('inv.collecting')}</p></Modal>;
  }
  // External provider: the chat replaces the assessment, as before. Built-in local model: the assessment stays as local-only installs have it and the chat is
  // added below it where the local model's context can hold a question (investigateLayout).
  const layout = investigateLayout(status);
  if (layout === 'chat') return <InvestigateChat subject={subject} onClose={onClose} status={status} />;
  return <LegacyInvestigate subject={subject} onClose={onClose} localChat={layout === 'summary_chat' || layout === 'summary_blocked' ? status : undefined} />;
}

/** Investigate as a chat with the large model. */
function InvestigateChat({ subject, onClose, status }: { subject: InvestigateSubject; onClose: () => void; status: NonNullable<ReturnType<typeof useChatStatus>['status']> }) {
  const { t } = useI18n();
  const [ev, setEv] = useState<Evidence | null>(null);
  const [hl, setHl] = useState<string | null>(null);
  const [showEv, setShowEv] = useState(false);
  return (
    <Modal open wide onClose={onClose} title={<span className="inline-flex items-center gap-2">{t('inv.title', { who: [subject.user, subject.ip].filter(Boolean).join(' @ ') || '—' })}</span>}>
      <div className="flex flex-col gap-2 text-xs" data-testid="investigate-panel">
        <MetaList testId="investigate-subject" items={[
          { label: t('dashSec.ev.time'), value: <span className="font-mono tabular-nums">{fmtDashTime(subject.time)}</span> },
          { label: t('inv.subjectTitle'), value: subject.title, hidden: !subject.title },
          { label: t('dashSec.ev.db'), value: subject.db, hidden: !subject.db },
        ]} />
        <div className="flex h-[52vh] min-h-[320px] flex-col" data-testid="investigate-chat">
          <AiChat status={status} investigate={{ ...subject }} autoPrompt={t('aichat.investigatePrompt')} onEvidence={(e) => setEv(e as Evidence)}
            onRef={(id) => { setHl(hl === id ? null : id); setShowEv(true); }} activeRef={hl} className="min-h-0 flex-1" />
        </div>
        {ev && (
          <div className="rounded-lg border border-border">
            <button type="button" onClick={() => setShowEv(!showEv)} className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-muted hover:text-foreground cursor-pointer" data-testid="investigate-evidence-toggle">
              <span>{showEv ? '▾' : '▸'}</span> {t('aichat.evidenceTitle')}<span className="ml-auto tabular-nums">{t('inv.windowEvents', { n: fmtNum(ev.stats.window_events), f: fmtNum(ev.stats.window_failed) })}</span>
            </button>
            {showEv && <div className="max-h-[30vh] overflow-y-auto border-t border-border p-2"><EvidenceView ev={ev} hl={hl} setHl={setHl} /></div>}
          </div>
        )}
      </div>
    </Modal>
  );
}

function LegacyInvestigate({ subject, onClose, localChat }: { subject: InvestigateSubject; onClose: () => void; localChat?: ChatStatus }) {
  const { t, locale } = useI18n();
  const [ev, setEv] = useState<Evidence | null>(null);
  const [ai, setAi] = useState<Resp | null>(null);
  const [err, setErr] = useState('');
  const [aiBusy, setAiBusy] = useState(false);
  const [hl, setHl] = useState<string | null>(null);
  const [secs, setSecs] = useState(0);
  // On a local model the assessment can take minutes (2.0.124): job plus polling, no overall time limit.
  const aj = useAIJob<Resp>('investigate', [subject.user, subject.ip, subject.key].filter(Boolean).join('@'));
  useEffect(() => {
    if (!aiBusy) return undefined;
    setSecs(0);
    const id = window.setInterval(() => setSecs((n) => n + 1), 1000);
    return () => window.clearInterval(id);
  }, [aiBusy]);
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');

  useEffect(() => {
    let live = true;
    void (async () => {
      const r = await post({ ...subject, ai: false });
      if (!live) return;
      if (!r.data) {
        setErr(r.err);
        return;
      }
      setEv(r.data.evidence);
      setAiBusy(true);
      const a = await aj.run('/api/v1/analysis/investigate', { ...subject, ai: true, lang: locale === 'en' ? 'en' : 'tr' });
      if (!live || !a) return;
      setAiBusy(false);
      if (a.cancelled) setAi({ evidence: r.data.evidence, ai_error: { tr: t('aiJob.cancelled'), en: t('aiJob.cancelled') } });
      else if (a.ok && a.data) setAi(a.data);
      else setAi({ evidence: r.data.evidence, ai_error: { tr: apiErrorText(a.error), en: apiErrorText(a.error) } });
    })();
    return () => { live = false; };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const chip = (id: string) => (
    <button key={id} type="button" onClick={() => setHl(hl === id ? null : id)}
      className={`rounded-md border px-1 font-mono text-xs cursor-pointer ${hl === id ? 'border-primary bg-surface-2 text-foreground' : 'border-border-strong text-muted hover:text-foreground hover:bg-surface-2'}`}>{id}</button>
  );


  return (
    <Modal open wide onClose={onClose} title={<span className="inline-flex items-center gap-2">{t('inv.title', { who: [subject.user, subject.ip].filter(Boolean).join(' @ ') || '—' })}</span>}>
      <div className="space-y-3 text-xs" data-testid="investigate-panel">
        <MetaList testId="investigate-subject" items={[
          { label: t('dashSec.ev.time'), value: <span className="font-mono tabular-nums">{fmtDashTime(subject.time)}</span> },
          { label: t('inv.subjectTitle'), value: subject.title, hidden: !subject.title },
          { label: t('dashSec.ev.db'), value: subject.db, hidden: !subject.db },
        ]} />
        {err && <p className="text-danger break-words">{err}</p>}
        {!ev && !err && <p className="text-muted">{t('inv.collecting')}</p>}
        {ev && (
          <>
            <div className="rounded-lg border border-border bg-surface-2/40 p-3 space-y-2" data-testid="investigate-ai">
              {aiBusy && <p className="text-muted">{t('inv.assessing')} {secs > 0 && <span className="tabular-nums">({secs}s)</span>}</p>}
              {aiBusy && <LocalModelNotice job={aj.job} slow={aj.slow || secs >= 5} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} />}
              {ai?.assessment && (() => {
                const v = VERDICT[ai.assessment.verdict] || VERDICT.needs_more_info;
                const Icon = v.icon;
                return (
                  <>
                    <div className="flex flex-wrap items-center gap-2">
                      <Icon className="w-4 h-4" />
                      <StatusBadge tone={v.tone} label={t(`inv.verdict.${ai.assessment.verdict}`)} />
                      <span className="text-muted">{t('inv.confidence', { c: t(`inv.conf.${ai.assessment.confidence}`) })}</span>
                      {ai.llm && <span className="ml-auto text-xs text-muted">{ai.llm.source === 'external' ? `${ai.llm.provider}: ${ai.llm.model}` : ai.llm.source === 'rule' ? t('inv.ruleBased') : t('inv.localModel')}</span>}
                    </div>
                    <p className="text-foreground">{ai.assessment.summary}</p>
                    <ul className="space-y-1">
                      {(ai.assessment.findings ?? []).map((f, i) => (
                        <li key={i} className="flex flex-wrap items-center gap-1"><span>•</span> <span>{f.text}</span> {(f.evidence ?? []).map(chip)}</li>
                      ))}
                    </ul>
                    {(ai.assessment.next_steps ?? []).length > 0 && (
                      <div><span className="font-medium text-foreground">{t('inv.nextSteps')}</span><ul className="ml-4 list-disc">{(ai.assessment.next_steps ?? []).map((n, i) => <li key={i}>{n}</li>)}</ul></div>
                    )}
                    <p className="text-xs text-muted">{t('inv.aiNote')}</p>
                  </>
                );
              })()}
              {ai?.llm?.fallback && <p className="text-warning">{L(ai.llm.fallback)}</p>}
              {ai?.ai_error && <p className="text-warning break-words"><AlertTriangle className="inline w-3.5 h-3.5" /> {L(ai.ai_error)}</p>}
            </div>
            {localChat && <LocalInvestigateChat status={localChat} subject={subject} hl={hl} setHl={setHl} />}
            <EvidenceView ev={ev} hl={hl} setHl={setHl} />
          </>
        )}
      </div>
    </Modal>
  );
}

/** Local engine: the chat below the summary (one question box, the evidence stays in the section under it), or - when the local model's context is too small - one line with the server's exact message and a link to Settings > Assistant. */
function LocalInvestigateChat({ status, subject, hl, setHl }: { status: ChatStatus; subject: InvestigateSubject; hl: string | null; setHl: (v: string | null) => void }) {
  const { t, locale } = useI18n();
  const block = chatContextBlock(status, true);
  if (block) {
    return (
      <p className="flex flex-wrap items-center gap-2 text-xs text-warning" role="status" data-testid="investigate-chat-blocked">
        <AlertTriangle className="h-3.5 w-3.5 shrink-0" /> <span className="min-w-0 break-words">{locale === 'en' ? block.en : block.tr}</span>
        <Link href="/settings?tab=assistant" className="font-medium text-primary hover:underline" data-testid="investigate-chat-blocked-link">{t('aichat.openSettings')}</Link>
      </p>
    );
  }
  return (
    <div className="flex h-[40vh] min-h-[260px] flex-col" data-testid="investigate-chat">
      <AiChat status={status} investigate={{ ...subject }} onRef={(id) => setHl(hl === id ? null : id)} activeRef={hl} className="min-h-0 flex-1" />
    </div>
  );
}

/** Evidence gathered by code: statistics, login pattern, timeline, session, sensitive objects, change records, signals, Open in report. */
function EvidenceView({ ev, hl, setHl }: { ev: Evidence; hl: string | null; setHl: (v: string | null) => void }) {
  const { t, locale } = useI18n();
  const router = useRouter();
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  const openReport = () => {
    const rep = ev.report;
    if (!rep) return;
    const p = new URLSearchParams({ tab: 'catalog', open: rep.name, from: rep.from, to: rep.to });
    for (const x of rep.params) { p.append('rp', x.key); p.append('rv', x.value); }
    router.push(`/reports?${p.toString()}`);
  };
  const chip = (id: string) => (
    <button key={id} type="button" onClick={() => setHl(hl === id ? null : id)}
      className={`rounded-md border px-1 font-mono text-xs cursor-pointer ${hl === id ? 'border-primary bg-surface-2 text-foreground' : 'border-border-strong text-muted hover:text-foreground hover:bg-surface-2'}`}>{id}</button>
  );
  const row = (e: Ev, focal = false) => (
    <tr key={e.id} className={`border-t border-border ${hl === e.id || (focal && hl === 'E1') ? 'bg-surface-2' : focal ? 'bg-surface-2/60' : ''}`}>
      <td className="px-2 py-1 font-mono text-xs text-muted">{e.id}</td>
      <td className="px-2 py-1 whitespace-nowrap font-mono text-xs">{fmtDashTime(e.time)}</td>
      <td className="px-2 py-1">{e.user}</td>
      <td className="px-2 py-1 font-mono text-xs">{e.client}</td>
      <td className="px-2 py-1">{e.db}</td>
      <td className="px-2 py-1 whitespace-nowrap"><span className="font-mono">{e.cls} {e.verb}</span> {!e.ok && <Tag tone="danger">{t('inv.failed')}</Tag>} {e.sensitive && <Tag tone="warning">{t('inv.sensitive')}</Tag>}</td>
      <td className="px-2 py-1 font-mono text-xs break-all max-w-[420px]">{e.sql}</td>
      <td className="px-1 py-1"><SessionTimelineButton compact testId="investigate-row-timeline"
        subject={{ at: e.time, session: e.session_id, server: e.server || ev.subject?.server, user: e.user, client: e.client, program: e.program }} /></td>
    </tr>
  );
  const st = ev.stats;
  const novelty: string[] = [];
  if (st?.new_client) novelty.push(t('inv.newClient'));
  if (st?.new_program) novelty.push(t('inv.newProgram'));
  if (st?.new_database) novelty.push(t('inv.newDatabase'));
  if (st?.new_classes?.length) novelty.push(t('inv.newClasses', { c: st.new_classes.join(', ') }));
  if (st?.off_hours) novelty.push(t('inv.offHours'));
  const lg = ev.logins;
  return (
    <div className="space-y-3">
      {st && (
              <div className="flex flex-wrap items-center gap-2" data-testid="investigate-stats">
                <Tag tone="neutral">{t('inv.windowEvents', { n: fmtNum(st.window_events), f: fmtNum(st.window_failed) })}</Tag>
                {Object.entries(st.by_class || {}).map(([k, n]) => <Tag key={k} tone="neutral">{k} {fmtNum(n)}</Tag>)}
                {st.baseline_days > 0 && <span className="text-muted">{t('inv.rate', { w: fmtFixed(st.window_per_hour, 1), b: fmtFixed(st.baseline_per_hour, 1), d: String(st.baseline_days) })}</span>}
                {novelty.map((x) => <Tag key={x} tone="warning">{x}</Tag>)}
                {chip('B')}
              </div>
            )}
            <div className="overflow-x-auto rounded-lg border border-border">
              <table className="w-full text-left">
                <thead className="bg-surface-2 text-muted"><tr>
                  {['id', 'time', 'user', 'client', 'db', 'op', 'sql'].map((c) => <th key={c} className="px-2 py-1 font-medium">{t(`inv.col.${c}`)}</th>)}<th className="px-1 py-1" />
                </tr></thead>
                <tbody>
                  {(ev.timeline ?? []).map((e) => row(e, !!ev.focal && e.time === ev.focal.time && e.sql === ev.focal.sql))}
                  {(ev.timeline ?? []).length === 0 && ev.focal && row(ev.focal, true)}
                </tbody>
              </table>
            </div>
            {(ev.session ?? []).length > 0 && (
              <details>
                <summary className="cursor-pointer text-muted">{t('inv.session', { n: String((ev.session ?? []).length) })}</summary>
                <div className="mt-1 overflow-x-auto rounded-lg border border-border"><table className="w-full text-left"><tbody>{(ev.session ?? []).map((e) => row(e))}</tbody></table></div>
              </details>
            )}
            {(ev.sensitive ?? []).length > 0 && (
              <div className="flex flex-wrap items-center gap-2"><span className="text-muted">{t('inv.sensitiveObjects')}</span>
                {(ev.sensitive ?? []).map((x) => <span key={x.id} className={`inline-flex items-center gap-1 ${hl === x.id ? 'rounded-md bg-surface-2 px-1' : ''}`}>{chip(x.id)} <Tag tone={x.level === 'critical' || x.level === 'high' ? 'danger' : 'warning'}>{x.db ? `${x.db}.` : ''}{x.object}: {x.level}</Tag> <span className="text-muted">{(x.labels || []).join(', ')}</span></span>)}
              </div>
            )}
            {(ev.changes ?? []).length > 0 && (
              <div className="flex flex-wrap items-center gap-2"><span className="text-muted">{t('inv.changes')}</span>
                {(ev.changes ?? []).map((x) => <span key={x.id} className="inline-flex items-center gap-1">{chip(x.id)} <span className="font-mono">{x.change}</span> <Tag tone={['matched', 'confirmed'].includes(x.status) ? 'success' : x.status === 'candidate' ? 'warning' : 'danger'}>{t(`changes.status.${x.status}`)}{x.ticket_key ? ` (${x.ticket_key})` : ''}</Tag></span>)}
              </div>
            )}
            {(ev.signals ?? []).length > 0 && (
              <div className="space-y-1"><span className="text-muted">{t('inv.signals')}</span>
                {(ev.signals ?? []).map((x) => <p key={x.id} className="flex flex-wrap items-center gap-1">{chip(x.id)} <Tag tone={x.severity === 'high' ? 'danger' : x.severity === 'medium' ? 'warning' : 'neutral'}>{x.severity}</Tag> <span className="font-medium">{x.rule || x.kind}</span> <span className="text-muted">{x.entity}</span> <span className="font-mono text-xs break-all">{x.template}</span></p>)}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-2 border-t border-border pt-2">
              {(ev.notes ?? []).map((n, i) => <span key={i} className="text-xs text-muted">{L(n)}</span>)}
              {(() => {
                const f = ev.focal;
                const s = ev.subject;
                const sess = s?.session_id || f?.session_id;
                return sess ? <span className="ml-auto"><SessionTimelineButton testId="investigate-timeline"
                  subject={{ at: f?.time || s?.time || '', session: sess, server: s?.server || f?.server, user: s?.user || f?.user, client: s?.ip || f?.client, program: s?.program || f?.program }} /></span> : null;
              })()}
              {ev.report && (
                <button type="button" onClick={openReport} className="ml-auto inline-flex h-8 items-center gap-1 rounded-md bg-primary hover:bg-primary-hover px-3 text-sm font-medium text-primary-foreground cursor-pointer" data-testid="investigate-report">
                  <FileText className="w-3.5 h-3.5" /> {t('inv.openReport')}
                </button>
              )}
            </div>
      {lg && (lg.failed > 0 || lg.succeeded > 0) && (
        <div className="flex flex-wrap items-center gap-2" data-testid="investigate-logins">
          {chip('L')}
          <Tag tone={lg.failed > 0 ? 'warning' : 'neutral'}>{t('inv.logins', { f: fmtNum(lg.failed), s: fmtNum(lg.succeeded), p: fmtNum(lg.peak_per_minute) })}</Tag>
          {lg.success_after_failure && <Tag tone="danger">{t('inv.successAfterFailure')}</Tag>}
          {(lg.accounts_tried || []).length > 0 && <span className="text-muted">{t('inv.accountsTried')} {(lg.accounts_tried || []).join(', ')}</span>}
        </div>
      )}
    </div>
  );
}
