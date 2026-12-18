// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Layout state of a Dashboards card tab (kept apart from the grid so the page can use it without loading every card).

import { useCallback, useEffect, useReducer, useRef, useState } from 'react';
import { useToast } from '@/components/ui/Toast';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { defaultLayout, layoutReducer, layoutStorageKey, parseLayout, type Layout, type LayoutAction, type TabId } from '@/components/dashboards/activityLayout';
import { LayoutHttpError, readCache, resetLayout, saveLayout, syncFromServer } from '@/components/dashboards/layoutSync';
import { prefApi } from '@/components/dashboards/prefApi';

/**
 * Layout state of a card tab. `layout` is what is drawn: the saved layout, or the draft while editing. The layout is a personal preference
 * stored per user on the server (/api/v1/me/preferences/dashboard.layout.<tab>), with a browser copy that paints first (see layoutSync.ts).
 */
export function useDashLayout(tab: TabId, enabled = true) {
  const { user } = useAuth();
  const toast = useToast();
  const { t } = useI18n();
  const username = user?.username ?? '';
  const cacheKey = layoutStorageKey(username, tab);
  const [saved, setSaved] = useState<Layout>(() => defaultLayout(tab));
  const reducer = useCallback((s: Layout, a: LayoutAction) => layoutReducer(s, a, tab), [tab]);
  const [draft, dispatchDraft] = useReducer(reducer, tab, defaultLayout);
  const [editing, setEditing] = useState(false);
  const [saving, setSaving] = useState(false);
  const [note, setNote] = useState('');
  // Widget whose move handle gets the focus after the next render (a moved card keeps the keyboard focus).
  const focusId = useRef<string | null>(null);
  // Counts every save/reset of this hook: a server read that started before one of them must not paint over it.
  const writes = useRef(0);
  const warned = useRef('');
  // A toast for "this reached the browser only": warned once per tab and sign-in so it does not nag on every re-read.
  const warnLocal = useCallback((key: string) => {
    if (warned.current === key) return;
    warned.current = key;
    toast(t('homeX.layout.localOnly'), 'warning');
  }, [toast, t]);

  // Paint from the browser copy at once (after mount: the server render and the first client render both draw the default layout), then
  // let the server's value win. A server that cannot be reached leaves the browser copy in place.
  useEffect(() => {
    setEditing(false);
    if (!enabled || !user) { setSaved(defaultLayout(tab)); return; }
    let cancelled = false;
    const store = window.localStorage;
    setSaved(readCache(store, cacheKey, tab) ?? defaultLayout(tab));
    const startedAt = writes.current;
    syncFromServer({ api: prefApi, store, cacheKey, tab }).then((r) => {
      if (cancelled || writes.current !== startedAt) return; // unmounted, or the person saved meanwhile (that layout is newer than this read)
      setSaved(r.layout ?? defaultLayout(tab));
      if (r.localOnly) warnLocal(cacheKey);
    }).catch(() => { /* keep the browser copy */ });
    return () => { cancelled = true; };
    // `user` is a new object at every session re-read (tab focus, after a 403); the person (username) is what the layout belongs to. Depending on
    // the object ended the edit mode in the middle of an edit and threw the draft away.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab, cacheKey, enabled, !!user]);

  const dispatch = useCallback((a: LayoutAction, focus?: string) => {
    if (focus) focusId.current = focus;
    dispatchDraft(a);
  }, []);

  const start = () => { dispatchDraft({ type: 'load', layout: saved }); setNote(''); setEditing(true); };
  const cancel = useCallback(() => setEditing(false), []);
  const save = async () => {
    const next = parseLayout(draft, tab);
    setSaving(true);
    writes.current++;
    try {
      const where = await saveLayout({ api: prefApi, store: window.localStorage, cacheKey, tab, layout: next });
      setSaved(next);
      setEditing(false);
      if (where === 'local') toast(t('homeX.layout.localOnly'), 'warning'); // not on the server: must not look saved everywhere
    } catch (e) {
      toast(e instanceof LayoutHttpError ? t('homeX.layout.saveRefused', { status: e.status }) : t('homeX.layout.saveFailed'), 'error'); // the edit mode stays open, nothing is lost
    } finally { setSaving(false); }
  };
  // Back to the default: the server's copy is deleted at once (the saved layout is the default from here on).
  const reset = async () => {
    dispatchDraft({ type: 'reset' });
    writes.current++;
    try {
      const where = await resetLayout({ api: prefApi, store: window.localStorage, cacheKey, tab });
      setSaved(defaultLayout(tab));
      if (where === 'local') toast(t('homeX.layout.localOnly'), 'warning');
    } catch (e) { toast(e instanceof LayoutHttpError ? t('homeX.layout.saveRefused', { status: e.status }) : t('homeX.layout.saveFailed'), 'error'); }
  };
  useEditFocus(editing, cancel);
  return { tab, layout: editing ? draft : saved, draft, editing, saving, start, cancel, save, reset, dispatch, focusId, note, setNote };
}
export type DashLayoutState = ReturnType<typeof useDashLayout>;


/** First control of the edit toolbar (the info hint before it is only an explanation). */
const BAR_FIRST = '[data-testid="home-layout-bar"] [data-testid="home-layout-add"]';
/** The Customize button that is on screen (the icon-only and the worded button share one attribute; one of them is hidden by CSS). */
function visibleCustomize(): HTMLElement | null {
  const all = Array.from(document.querySelectorAll<HTMLElement>('[data-customize]'));
  return all.find((el) => el.offsetParent !== null) ?? all[0] ?? null;
}

/**
 * Keyboard focus of the edit mode: entering it moves focus to the first control of the toolbar; leaving it (Cancel, Save, Escape) returns focus to the
 * Customize button (it is mounted again in the same commit). Focus is only taken back when it was lost (on <body>, or inside the toolbar that just
 * closed), so a person who already moved on to another control is not pulled away. Escape cancels the edit mode unless an inner layer (the add-chart
 * picker, a dialog, a menu) is open: that layer takes the key first.
 */
function useEditFocus(editing: boolean, cancel: () => void) {
  const was = useRef(false);
  useEffect(() => {
    if (editing && !was.current) document.querySelector<HTMLElement>(BAR_FIRST)?.focus();
    if (!editing && was.current) {
      const a = document.activeElement;
      if (!a || a === document.body) visibleCustomize()?.focus();
    }
    was.current = editing;
  }, [editing]);
  useEffect(() => {
    if (!editing) return undefined;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return;
      if (document.querySelector('[data-testid="home-layout-picker"], [role="dialog"][aria-modal="true"], [role="menu"]')) return;
      e.preventDefault();
      cancel();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [editing, cancel]);
}
