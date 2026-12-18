// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { apiGet } from '@/components/assurance/shared';
import { DATA_CHANGED_EVENT } from '@/lib/api';
import { useAccess } from '@/components/shell/useAccess';
import { decisionHref, type AIHubInboxItem } from '@/components/assistant/aiHubShared';
import { leafVisible, navLeaf } from '@/lib/nav';

/** One kind of work that waits for a person. */
export interface DecisionItem {
  /** Inbox source id (agent_proposals, tickets, ...) or 'open_alerts'. */
  source: string;
  count: number;
  /** Where the work is done. */
  link: string;
  /** Set when the source cannot work yet (missing licence, model or mail server); the row then offers setup instead of counting. */
  reason?: 'not_licensed' | 'no_llm' | 'no_smtp';
  reasonText?: { tr: string; en: string };
  detail?: Record<string, number>;
  /** The source answered without a usable figure (no item, flagged stale, or the request failed): the row stays, shows a dash and is read again on the next poll. Its count is 0 and never enters the total. */
  unknown?: boolean;
}

export interface DecisionCounts {
  items: DecisionItem[];
  /** Sum of the known counts. */
  total: number;
  /** The total is a lower bound ("at least N"): a source has not answered yet or answered without a figure. */
  approx: boolean;
  /** No data yet and the first request is running. */
  loading: boolean;
  /** Sources whose first answer has not arrived yet (the page draws a skeleton row for each; the others are already shown). */
  pending: string[];
  /** A request failed and there is nothing to show. */
  error: string;
  reload: () => Promise<void>;
}

/** Quiet refresh while the tab is visible and nothing changed (a hidden tab does not poll; a change, a return to the tab and a focus read at once). */
const POLL_MS = 120000;
/** The menu badge, the header button and the page each use this hook: one read per URL serves all of them for this long (they start together and tick together). */
const SHARE_MS = 5000;
const shared = new Map<string, { at: number; p: Promise<unknown> }>();
/** Time of the last stored change: a read that started before it is never shared (the server dropped its counter caches on that change). */
let changedAt = 0;
function sharedGet<T>(url: string): ReturnType<typeof apiGet<T>> {
  const hit = shared.get(url);
  if (hit && Date.now() - hit.at < SHARE_MS && hit.at >= changedAt) return hit.p as ReturnType<typeof apiGet<T>>;
  const p = apiGet<T>(url);
  shared.set(url, { at: Date.now(), p });
  return p;
}
/** Re-read shortly after a change: the server drops its counter caches when the change is stored (the request is already answered by then). */
const CHANGE_REFETCH_MS = 350;
const INBOX_URL = '/api/v1/ai/inbox?source=';
/** Decision sources read one by one (GET /api/v1/ai/inbox?source=): a slow source never delays the others. Tickets and alerts have their own endpoints below. */
export const INBOX_SOURCES = ['agent_proposals', 'automation_proposals', 'change_proposals', 'sensitive_review', 'masking', 'needs_mapping'] as const;
const ALERTS_URL = '/api/v1/assurance/alerts?limit=1';
/** Tickets that need attention, by the Tickets screen's own filter (attention=1: flagged or replied, not closed); `total` is the count. */
const TICKETS_URL = '/api/v1/person-tickets?limit=1&attention=1';
const TICKETS_LINK = '/assurance/tickets?filter=attention';

/** Menu leaf a person must be able to open to be shown a source (a row the role cannot open is not listed). Tickets and alerts are added by the hook itself, gated the same way. */
/** Where a row without a figure still leads. */
const FALLBACK_LINK: Record<string, string> = { tickets: TICKETS_LINK, open_alerts: '/assurance/alerts' };
const unknownRow = (source: string): DecisionItem => ({ source, count: 0, link: FALLBACK_LINK[source] ?? `/decisions?source=${encodeURIComponent(source)}`, unknown: true });

const SOURCE_LEAF: Record<string, string> = {
  sensitive_review: 'assurance-sensitive',
  masking: 'assurance-sensitive',
  open_alerts: 'assurance-alerts',
};

/** One source's answer: a row, or null when the source is absent / the role cannot read it. Absent key = not answered yet. */
type Answers = Record<string, DecisionItem | null>;

/**
 * Everything that waits for a human decision or review: the inbox sources (GET /api/v1/ai/inbox?source=, one request per source, shown as each
 * arrives) plus the open alerts and the tickets that need attention. Tickets are counted with the Tickets screen's own filter (not the inbox's
 * figure, which also counts escalated tickets nobody flagged), and the row opens that same filter, so the number equals the rows the person sees.
 * The Decision Center page, the menu badge and the header button all read this one hook, so they always show the same numbers: the total is the
 * sum of the row counts, nothing else.
 * Freshness: every source refreshes every two minutes while the tab is visible (a hidden tab does not poll), when the tab becomes visible again or gets focus, and right after ANY successful change request (decision,
 * apply, mark, close: lib/api.ts fires DATA_CHANGED_EVENT; the server drops its counter caches on the same change). Nothing is requested for a role
 * that cannot open the Decision Center.
 */
export function useDecisionCounts(): DecisionCounts {
  const access = useAccess();
  const visible = useMemo(() => {
    const open = (id: string) => {
      const leaf = navLeaf(id);
      return !!leaf && leafVisible(leaf, access);
    };
    return { page: open('decisions'), leaf: open };
  }, [access]);
  const showAlerts = visible.page && visible.leaf('assurance-alerts');
  const showTickets = visible.page && visible.leaf('assurance-tickets');
  const [answers, setAnswers] = useState<Answers>({});
  const [failed, setFailed] = useState<Record<string, string>>({});
  const seq = useRef(0);

  const sources = useMemo<string[]>(() => {
    if (!visible.page) return [];
    const list: string[] = INBOX_SOURCES.filter((s) => { const leafId = SOURCE_LEAF[s]; return !leafId || visible.leaf(leafId); });
    if (showTickets) list.push('tickets');
    if (showAlerts) list.push('open_alerts');
    return list;
  }, [visible, showAlerts, showTickets]);

  const fetchOne = useCallback(async (src: string, gen: number) => {
    let row: DecisionItem | null = null;
    let err = '';
    if (src === 'tickets') {
      const r = await sharedGet<{ total?: number }>(TICKETS_URL);
      if (r.ok) row = { source: 'tickets', count: r.data?.total ?? 0, link: TICKETS_LINK }; else err = r.error;
    } else if (src === 'open_alerts') {
      const r = await sharedGet<{ stats?: { open?: number } }>(ALERTS_URL);
      if (r.ok) row = { source: 'open_alerts', count: r.data?.stats?.open ?? 0, link: '/assurance/alerts' }; else err = r.error;
    } else {
      const r = await sharedGet<{ item: AIHubInboxItem | null; stale?: boolean }>(`${INBOX_URL}${encodeURIComponent(src)}`);
      const x = r.ok ? r.data?.item : null;
      if (r.ok && (!x || r.data?.stale || x.stale || x.state === 'unavailable')) {
        row = unknownRow(src); // no item, or the server says its figure is old: never shown as a current number
      } else if (r.ok && x) {
        row = {
          source: x.source,
          count: x.state === 'waiting' ? x.count || 0 : 0,
          link: decisionHref(x.link),
          reason: x.state === 'needs_setup' ? x.reason : undefined,
          reasonText: x.state === 'needs_setup' ? x.reason_text : undefined,
          detail: x.detail,
        };
      } else if (!r.ok) err = r.error;
    }
    if (err) row = unknownRow(src); // a failed read keeps the row, without the old number

    if (gen !== seq.current) return; // a newer round has started: the older answer is dropped
    setAnswers((p) => ({ ...p, [src]: row }));
    setFailed((p) => { const n = { ...p }; if (err) n[src] = err; else delete n[src]; return n; });
  }, []);

  const reload = useCallback(async () => {
    const gen = ++seq.current;
    await Promise.all(sources.map((s) => fetchOne(s, gen)));
  }, [sources, fetchOne]);

  useEffect(() => {
    if (!sources.length) return undefined;
    void reload();
    const id = window.setInterval(() => { if (!document.hidden) void reload(); }, POLL_MS);
    let t: number | undefined;
    const onChange = () => { changedAt = Date.now(); window.clearTimeout(t); t = window.setTimeout(() => void reload(), CHANGE_REFETCH_MS); };
    const onBack = () => { if (document.visibilityState === 'visible') void reload(); };
    window.addEventListener(DATA_CHANGED_EVENT, onChange);
    document.addEventListener('visibilitychange', onBack);
    window.addEventListener('focus', onBack);
    return () => {
      window.clearInterval(id);
      window.clearTimeout(t);
      window.removeEventListener(DATA_CHANGED_EVENT, onChange);
      document.removeEventListener('visibilitychange', onBack);
      window.removeEventListener('focus', onBack);
    };
  }, [sources, reload]);

  const items = useMemo<DecisionItem[]>(() => sources.map((s) => answers[s]).filter((x): x is DecisionItem => !!x), [sources, answers]);
  const total = useMemo(() => items.reduce((n, x) => n + (x.unknown ? 0 : x.count), 0), [items]);
  const pending = useMemo(() => sources.filter((s) => answers[s] === undefined), [sources, answers]);
  const approx = pending.length > 0 || items.some((x) => x.unknown);
  const loading = visible.page && pending.length > 0 && items.length === 0;
  // Nothing readable at all: every source failed (a source that merely has no figure is not an error).
  const error = visible.page && sources.length > 0 && pending.length === 0 && items.every((x) => x.unknown) ? Object.values(failed)[0] || '' : '';
  return { items, total, approx, loading, pending, error, reload };
}
