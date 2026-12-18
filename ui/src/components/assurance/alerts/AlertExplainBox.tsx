// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "AI summary" section of the alert detail: one button explains the alert; a cached answer loads by itself when the detail opens.
// The server maps the alert to an Investigate subject; without a model it returns a rule-based template and marks it as such.
// The person-ticket action (Enterprise ai_tickets) opens the person-ticket plan dialog scoped to this alert.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { Sparkles } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import { useCapabilities } from '@/lib/capabilities';
import InvestigatePanel, { type InvestigateSubject } from '@/components/dashboards/InvestigatePanel';
import { SessionTimelineButton } from '@/components/sessionTimeline/SessionTimelinePanel';
import PersonTicketPlanDialog from '@/components/tickets/PersonTicketPlanDialog';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import { useAIJob } from '@/lib/useAIJob';
import { Btn, apiCallRaw, fmtTime } from '../shared';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { DATA_ACTION_ROLES, roleMayRead } from '@/lib/roleReads';

interface AlertExplanation {
  alert_id: number;
  kind: string;
  class: 'activity' | 'report' | 'platform';
  mode: 'ai' | 'rule_based';
  lang: string;
  summary: string;
  why_it_matters: string;
  next_steps: string[];
  model?: { source: string; provider?: string; model?: string; fallback?: { tr: string; en: string } };
  note?: { tr: string; en: string };
  subject?: InvestigateSubject;
  /** Database account behind the alert. */
  account?: string;
  /** Person resolved from the account directory (added by the server at answer time). */
  person?: { name?: string; department?: string; kind?: string; found: boolean; reason?: string };
  report_href?: string;
  generated_at?: string;
  cached: boolean;
  /** Prepared in the background (Settings -> Assistant -> prepare in background). */
  auto?: boolean;
}

/** Person-ticket plan dialog scoped to this alert (the person is resolved on the server from the account directory). */
function AlertTicketDialog({ alertId, onClose }: { alertId: number; onClose: () => void }) {
  const scope = useMemo(() => ({ alert_ids: [alertId], origin: 'alert', origin_ref: String(alertId) }), [alertId]);
  return <PersonTicketPlanDialog open scope={scope} onClose={onClose} />;
}

/** Error text of a job outcome: the body may be {error | detail} or plain text (possibly JSON-encoded). */
function errText(o: { error: string; status: number; data: unknown }): string {
  const body = o.data as { detail?: unknown; error?: unknown } | null;
  const m = body?.detail || body?.error || o.error;
  if (typeof m === 'string') {
    try {
      const j = JSON.parse(m) as { detail?: unknown; error?: unknown } | null;
      const x = j?.detail || j?.error;
      if (typeof x === 'string') return x;
    } catch {
      // plain text
    }
    return m;
  }
  return `HTTP ${o.status}`;
}

export default function AlertExplainBox({ alertId }: { alertId: number }) {
  const { t, locale } = useI18n();
  const { hasCapability } = useCapabilities();
  const lang = locale === 'en' ? 'en' : 'tr';
  const [res, setRes] = useState<AlertExplanation | null>(null);
  const [err, setErr] = useState('');
  const [cancelled, setCancelled] = useState(false);
  // A local model can take minutes: the answer is a server job that is polled; it keeps running when the dialog closes and is picked up again.
  const aj = useAIJob<{ explanation: AlertExplanation }>('alert_explain', String(alertId));
  const { busy } = aj;
  const [inv, setInv] = useState(false);
  const [ticket, setTicket] = useState(false);
  // The model that will answer (from the GET): the loading text names the real provider instead of always saying "local model".
  const [active, setActive] = useState<{ source: string; provider?: string; model?: string } | null>(null);
  const seq = useRef(0);

  // On open (or alert/language change) the cached answer is loaded; the model is not called.
  useEffect(() => {
    const my = ++seq.current;
    setRes(null); setErr(''); setCancelled(false); setInv(false); setTicket(false);
    void apiCallRaw('GET', `/api/v1/assurance/alerts/${alertId}/explain?lang=${lang}`).then((r) => {
      if (my !== seq.current || !r.ok) return;
      if (r.json?.active_model) setActive(r.json.active_model);
      if (r.json?.cached && r.json.explanation) setRes(r.json.explanation as AlertExplanation);
    });
    // A job started before the dialog was closed (running or finished) is found again.
    void aj.resume().then((o) => {
      if (!o || my !== seq.current) return;
      if (o.ok && o.data?.explanation) setRes(o.data.explanation);
      else if (!o.cancelled && !o.gone) setErr(errText(o));
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [alertId, lang]);

  const run = useCallback(async (refresh: boolean) => {
    const my = ++seq.current;
    setErr(''); setCancelled(false);
    const o = await aj.run(`/api/v1/assurance/alerts/${alertId}/explain`, { lang, refresh });
    if (!o || my !== seq.current) return;
    if (o.ok && o.data?.explanation) setRes(o.data.explanation);
    else if (o.cancelled) setCancelled(true);
    else setErr(errText(o));
  }, [alertId, lang, aj]);

  const note = res?.note ? (lang === 'en' ? res.note.en : res.note.tr) : '';
  // Planning a person ticket is a write the server refuses to the auditor: the button is not offered to that role.
  const { user } = useAuth();
  const showTicket = !!res?.account && hasCapability('ai_tickets') && roleMayRead(canonicalRole(user?.role), DATA_ACTION_ROLES);
  const modelLabel = res?.model ? (res.model.source === 'local' ? t('assurance.alerts.explain.modelLocal') : [res.model.provider, res.model.model].filter(Boolean).join(' · ')) : '';
  const loadingText = active?.source === 'external'
    ? t('assurance.alerts.explain.loadingExternal', { model: [active.provider, active.model].filter(Boolean).join(' · ') })
    : t('assurance.alerts.explain.loading');

  return (
    <section className="rounded-lg border border-border p-3 text-xs" data-testid="alert-explain">
      <div className="flex flex-wrap items-center gap-2">
        <Sparkles className="w-3.5 h-3.5 text-primary" aria-hidden />
        <span className="text-xs font-medium text-foreground">{t('assurance.alerts.explain.title')}</span>
        <InfoHint text={`${t('assurance.alerts.explain.hint')} ${t('assurance.alerts.explain.idle')}`} side="bottom" />
        {res?.mode === 'rule_based' && <StatusBadge tone="warn" label={t('assurance.alerts.explain.ruleBased')} />}
        {res?.mode === 'ai' && modelLabel && <StatusBadge tone="info" label={modelLabel} />}
        <span className="ml-auto flex gap-2">
          {res ? (
            <Btn size="sm" onClick={() => run(true)} loading={busy} testId="alert-explain-refresh">{t('assurance.alerts.explain.refresh')}</Btn>
          ) : (
            <Btn size="sm" onClick={() => run(false)} loading={busy} testId="alert-explain-run">{t('assurance.alerts.explain.button')}</Btn>
          )}
        </span>
      </div>
      {busy && <p className="mt-1.5 text-muted" data-testid="alert-explain-loading">{loadingText}</p>}
      {busy && <div className="mt-1.5"><LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} external={active?.source === 'external'} onCancel={aj.job ? () => void aj.cancel() : undefined} onRuleNow={aj.job ? () => void aj.ruleNow() : undefined} /></div>}
      {cancelled && !busy && <p className="mt-1.5 text-muted" data-testid="alert-explain-cancelled">{t('aiJob.cancelled')}</p>}
      {err && <p className="mt-1.5 text-danger break-words" role="alert" data-testid="alert-explain-error">{t('assurance.alerts.explain.error', { err })}</p>}
      {res && (
        <div className={`mt-2 space-y-1.5 ${busy ? 'opacity-60' : ''}`} data-testid="alert-explain-result">
          <p className="text-sm leading-snug text-foreground" data-testid="alert-explain-summary">{res.summary}</p>
          <p className="leading-snug"><span className="font-medium text-muted">{t('assurance.alerts.explain.why')}: </span>{res.why_it_matters}</p>
          <div>
            <span className="font-medium text-muted">{t('assurance.alerts.explain.steps')}</span>
            <ol className="mt-0.5 list-decimal pl-4 space-y-0.5" data-testid="alert-explain-steps">
              {res.next_steps.map((s, i) => <li key={i}>{s}</li>)}
            </ol>
          </div>
          {res.person?.found && res.person.name && <p className="text-muted" data-testid="alert-explain-person">{t('assurance.alerts.explain.person', { name: res.person.name + (res.person.department ? ` (${res.person.department})` : '') })}</p>}
          {!busy && (note || res.mode === 'rule_based') && <p className="text-warning break-words" role="status" data-testid="alert-explain-note">{note || t('assurance.alerts.explain.ruleBasedTitle')}</p>}
          <div className="flex flex-wrap items-center gap-2 pt-0.5">
            {res.subject && <Btn size="sm" onClick={() => setInv(true)} testId="alert-explain-investigate">{t('assurance.alerts.explain.investigate')}</Btn>}
            {res.subject && <SessionTimelineButton testId="alert-explain-timeline" subject={{ at: res.subject.time, session: res.subject.session_id, server: res.subject.server,
              user: res.subject.user, client: res.subject.ip, program: res.subject.program }} />}
            {res.report_href && <Link href={res.report_href} className="text-primary hover:underline" data-testid="alert-explain-report">{t('assurance.alerts.explain.report')}</Link>}
            {showTicket && <Btn size="sm" onClick={() => setTicket(true)} title={t('assurance.alerts.explain.ticketTitle')} testId="alert-explain-ticket">{t('assurance.alerts.explain.ticket')}</Btn>}
            {res.generated_at && (res.auto ? (
              <span className="ml-auto inline-flex items-center gap-1 text-xs text-muted" data-testid="alert-explain-auto">
                {t('assurance.alerts.explain.auto', { time: fmtTime(res.generated_at), model: modelLabel || t('assurance.alerts.explain.modelLocal') })}
                <InfoHint text={t('assurance.alerts.explain.autoHint')} />
              </span>
            ) : <span className="ml-auto text-xs text-muted">{t('assurance.alerts.explain.generated', { time: fmtTime(res.generated_at) })}</span>)}
          </div>
        </div>
      )}
      {inv && res?.subject && <InvestigatePanel subject={res.subject} onClose={() => setInv(false)} />}
      {ticket && res?.account && <AlertTicketDialog alertId={alertId} onClose={() => setTicket(false)} />}
    </section>
  );
}
