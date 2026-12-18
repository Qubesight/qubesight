// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Assistant page: on the left the user's saved chats (newest first; Today / Yesterday / Older), "New chat" and a row menu with Delete;
// on the right the chat. A new (empty) chat shows the intro and a link to today's briefing, which lives in the Decision Center.
// The chat needs Enterprise and an enabled language model; without them the chat area explains why, with a
// link to Settings -> Assistant. The page does not scroll: the chat list and the messages scroll in their own columns. Sessions live on
// the server and only their owner sees them.

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { MessageSquarePlus, MessagesSquare, Trash2 } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import RowActions from '@/components/ui/RowActions';
import { SkeletonLine } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { PageHeader, WithSuspense } from '@/components/shell/PageShell';
import AiChat from '@/components/assistant/AiChat';
import { deleteSession, getSession, listSessions, useChatStatus, type AssistantSession, type StoredMessage } from '@/lib/aiChat';

const SIDE_KEY = 'qs.assistant.sideWidth';
const SIDE_DEFAULT = 256;
const SIDE_MIN = 200;
const SIDE_MAX = 640;

type Bucket = 'today' | 'yesterday' | 'older';

function bucketOf(iso: string, now = new Date()): Bucket {
  const d = new Date(iso);
  const start = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  if (d.getTime() >= start) return 'today';
  if (d.getTime() >= start - 86400000) return 'yesterday';
  return 'older';
}

function Inner() {
  const { t, locale } = useI18n();
  const toast = useToast();
  const router = useRouter();
  const sp = useSearchParams();
  const active = sp.get('s');
  // The Ask AI page is the one place that warms the local model (warm=1): the first question then does not wait for the instructions to be read.
  const { status } = useChatStatus({ warm: true, lang: locale === 'en' ? 'en' : 'tr' });
  const [sessions, setSessions] = useState<AssistantSession[] | null>(null);
  // Width of the chat list on wide screens: dragged with the mouse on its right edge, kept in this browser. Double click resets it.
  const [sideW, setSideW] = useState(SIDE_DEFAULT);
  useEffect(() => {
    const v = Number(window.localStorage.getItem(SIDE_KEY));
    if (v >= SIDE_MIN && v <= SIDE_MAX) setSideW(v);
  }, []);
  const startSideResize = useCallback((e: React.MouseEvent) => {
    e.preventDefault();
    const startX = e.clientX;
    const startW = sideW;
    let last = startW;
    const move = (ev: MouseEvent) => {
      last = Math.min(SIDE_MAX, Math.max(SIDE_MIN, startW + ev.clientX - startX));
      setSideW(last);
    };
    const up = () => {
      document.removeEventListener('mousemove', move);
      document.removeEventListener('mouseup', up);
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
      window.localStorage.setItem(SIDE_KEY, String(last));
    };
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    document.addEventListener('mousemove', move);
    document.addEventListener('mouseup', up);
  }, [sideW]);
  const resetSide = () => { setSideW(SIDE_DEFAULT); window.localStorage.removeItem(SIDE_KEY); };
  const [listErr, setListErr] = useState('');
  const [loaded, setLoaded] = useState<{ id: string; messages: StoredMessage[] } | null>(null);
  const [loadErr, setLoadErr] = useState('');
  // The chat component's key changes only when the user opens another chat or presses "New chat"; it does not change when the first
  // question opens a session and the address becomes ?s=<id> (remounting during the stream would cut the turn).
  const [chatKey, setChatKey] = useState(() => (active ? `s:${active}` : 'new:0'));
  const [ask, confirmEl] = useConfirm();

  const refresh = useCallback(async () => {
    try {
      setSessions(await listSessions());
      setListErr('');
    } catch (e) {
      setListErr((e as Error).message);
      setSessions((cur) => cur ?? []);
    }
  }, []);
  useEffect(() => { void refresh(); }, [refresh]);

  // History of the selected session.
  useEffect(() => {
    if (!active) {
      setLoaded(null);
      setLoadErr('');
      return undefined;
    }
    if (loaded?.id === active) return undefined;
    let live = true;
    setLoadErr('');
    void getSession(active).then(
      (r) => { if (live) setLoaded({ id: active, messages: r.messages }); },
      (e) => { if (live) { setLoadErr((e as Error).message); setLoaded(null); } },
    );
    return () => { live = false; };
  }, [active]); // eslint-disable-line react-hooks/exhaustive-deps

  const open = (id: string | null) => {
    setChatKey(id ? `s:${id}` : `new:${Date.now()}`);
    router.replace(id ? `/assistant?s=${encodeURIComponent(id)}` : '/assistant');
  };

  // The shared confirmation dialog: starts on Cancel, Escape closes it, focus goes back to the row's "..." button.
  const askRemove = async (s: AssistantSession) => {
    const ok = await ask({ title: t('asstPage.deleteConfirm'), body: s.title || t('asstPage.untitled'), confirmLabel: t('asstPage.delete'),
      testIds: { dialog: 'assistant-delete-confirm', ok: 'assistant-delete-yes' } });
    if (ok) void remove(s.id);
  };

  const remove = async (id: string) => {
    try {
      await deleteSession(id);
      toast(t('asstPage.deleted'), 'success');
      setSessions((cur) => (cur || []).filter((s) => s.id !== id));
      if (active === id) open(null);
    } catch (e) {
      setListErr((e as Error).message);
    }
  };

  const groups = useMemo(() => {
    const out: Record<Bucket, AssistantSession[]> = { today: [], yesterday: [], older: [] };
    for (const s of sessions || []) out[bucketOf(s.updated_at)].push(s);
    return out;
  }, [sessions]);

  const empty = (
    <div className="space-y-2 p-2" data-testid="assistant-empty" data-empty-state="">
      <p className="text-sm text-muted">{t('aichat.intro')}</p>
      <Link href="/decisions" className="text-sm font-medium text-primary hover:underline" data-testid="assistant-briefing-link">{t('asstPage.briefingMoved')}</Link>
    </div>
  );

  const ready = !active || loaded?.id === active;

  return (
    <div className="flex-1 flex flex-col bg-background h-screen max-h-screen text-foreground font-sans overflow-hidden" data-testid="assistant-page">
      <PageHeader
        icon={MessagesSquare}
        title={t('asstPage.title')}
        subtitle={t('asstPage.subtitle')}
        info={t('aichat.footnoteInfo')}
        guide="using/assistant/"
      />
      {/* Narrow screens: the chat list is a short strip on top (it scrolls itself); wide screens: a column on the left. Base classes are
          for narrow screens and md: draws the wide one (the custom "fit" screen in tailwind.config keeps max-* variants from generating CSS). */}
      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <aside className="relative flex max-h-44 w-full shrink-0 flex-col border-b border-border md:max-h-none md:w-[var(--asst-side)] md:border-b-0 md:border-r" style={{ ['--asst-side' as string]: `${sideW}px` }} data-testid="assistant-sessions">
          <div
            role="separator"
            aria-orientation="vertical"
            aria-label={t('asstPage.resize')}
            title={t('asstPage.resize')}
            onMouseDown={startSideResize}
            onDoubleClick={resetSide}
            data-testid="assistant-sessions-resize"
            className="absolute right-0 top-0 z-10 hidden h-full w-1.5 cursor-col-resize select-none transition-colors hover:bg-primary/50 md:block"
          />
          <div className="flex items-center gap-2 p-3">
            <span className="inline-flex flex-1 items-center gap-1 text-sm font-medium text-foreground">
              {t('asstPage.sessions')}
              <InfoHint text={t('asstPage.privacy')} />
            </span>
            <button type="button" onClick={() => open(null)} className="inline-flex h-control-sm items-center gap-1.5 rounded-md border border-border-strong px-2.5 text-xs font-medium text-foreground hover:bg-surface-2 cursor-pointer" data-testid="assistant-new">
              <MessageSquarePlus className="h-3.5 w-3.5" aria-hidden="true" /> {t('asstPage.newChat')}
            </button>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3" data-testid="assistant-session-list">
            {sessions === null && <div className="space-y-2 px-2 py-1" role="status" aria-label={t('asstPage.loading')}><SkeletonLine className="w-full" /><SkeletonLine className="w-4/5" /><SkeletonLine className="w-3/5" /></div>}
            {listErr && <p className="px-2 text-sm text-danger break-words">{listErr}</p>}
            {sessions && sessions.length === 0 && !listErr && <p className="px-2 text-sm text-muted" data-testid="assistant-no-sessions">{t('asstPage.noSessions')}</p>}
            {(['today', 'yesterday', 'older'] as Bucket[]).map((b) => groups[b].length > 0 && (
              <div key={b} className="mt-2">
                <p className="border-b border-border px-2 pb-1 text-xs font-medium text-muted">{t(`asstPage.bucket.${b}`)}</p>
                <ul>
                  {groups[b].map((s) => (
                    <li key={s.id} className={`group flex items-center gap-1 border-b border-border ${active === s.id ? 'bg-surface-2 text-foreground' : 'text-foreground hover:bg-surface-2'}`}>
                      <button type="button" onClick={() => open(s.id)} title={s.title} className={`min-w-0 flex-1 truncate px-2 py-2 text-left text-sm cursor-pointer ${active === s.id ? 'font-medium' : ''}`} data-testid="assistant-session">
                        {s.title || t('asstPage.untitled')}
                      </button>
                      <RowActions
                        className="mr-1"
                        testId="assistant-session-delete"
                        menuLabel={s.title || t('asstPage.untitled')}
                        items={[{ id: 'delete', label: t('asstPage.delete'), icon: Trash2, danger: true, onSelect: () => void askRemove(s) }]}
                      />
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </aside>
        <section className="flex min-h-0 min-w-0 flex-1 flex-col p-4">
          {loadErr ? (
            <p className="text-sm text-danger" data-testid="assistant-load-error">{loadErr}</p>
          ) : !ready ? (
            <div className="space-y-2" role="status" aria-label={t('asstPage.loading')}><SkeletonLine className="w-2/3" /><SkeletonLine className="w-1/2" /></div>
          ) : status && !status.available ? (
            <div className="min-h-0 flex-1 space-y-3 overflow-y-auto">
              {empty}
              <AiChat status={status} />
            </div>
          ) : (
            <AiChat
              key={chatKey}
              status={status}
              persist
              sessionId={active}
              initial={active ? loaded?.messages : undefined}
              empty={empty}
              onSession={(s) => {
                setSessions((cur) => [{ id: s.id, title: s.title, created_at: new Date().toISOString(), updated_at: new Date().toISOString(), messages: 1 }, ...(cur || [])]);
                setLoaded({ id: s.id, messages: [] });
                router.replace(`/assistant?s=${encodeURIComponent(s.id)}`);
              }}
              onTurnDone={() => void refresh()}
              className="min-h-0 flex-1"
            />
          )}
        </section>
      </div>
      {confirmEl}
    </div>
  );
}

export default function AssistantPage() {
  return <WithSuspense><Inner /></WithSuspense>;
}
