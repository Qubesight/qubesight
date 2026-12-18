// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// (i) info icon: a short explanation next to a heading, label or column header. Opens on hover (after a short delay), on click/tap
// (stays open) and on keyboard focus by the user's Tab key, not on focus moved by code (Enter/Space keep it open); closes on Esc, outside click and loss of focus. The explanation body is always in the DOM
// (tests and screen readers read it), is drawn into body via a portal (overflow containers do not clip it) and positioned with collision detection
// so it does not cover the icon. Warning, error and irreversible-consequence text is NOT carried here: that text always stays visible (docs/ux/EXPLANATION_COMPONENTS.md).

import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Info } from 'lucide-react';
import { useI18n } from '@/i18n';
import { docsUrl } from '@/lib/docsUrl';
import { computePlacement, type InfoSide, type Placement } from '@/lib/popoverPlacement';

export type { InfoSide };

const OPEN_EVENT = 'qs-infohint-open';
// Keyboard focus by the user (Tab / Shift+Tab) opens the hint; focus moved by code (a dialog's initial focus after Enter) does not.
// The time of the last Tab key is kept for the whole page; a focus within this window after it counts as the user's.
const TAB_FOCUS_MS = 400;
let lastTabAt = 0;
if (typeof window !== 'undefined') {
  window.addEventListener('keydown', (e) => { if (e.key === 'Tab') lastTabAt = Date.now(); }, true);
}
const HOVER_IN_MS = 150;
const HOVER_OUT_MS = 250;

export interface InfoHintProps {
  /** Explanation body (EN <= 240 characters; the translation is given as ready text). */
  text: React.ReactNode;
  /** Optional bold heading line. */
  title?: string;
  /** Guide path (e.g. "integrations/ldap/"): the "Guide ->" link opens in a new tab via docsUrl. */
  guide?: string;
  /** Accessible name of the button; "More information" if not given. Usually t('info.labelFor', { name }). */
  label?: string;
  side?: InfoSide;
  testId?: string;
  className?: string;
}

export default function InfoHint({ text, title, guide, label, side = 'auto', testId, className = '' }: InfoHintProps) {
  const { t } = useI18n();
  const uid = useId();
  const popId = `${uid}-pop`;
  const btnRef = useRef<HTMLButtonElement>(null);
  const popRef = useRef<HTMLDivElement>(null);
  const inTimer = useRef<number>();
  const outTimer = useRef<number>();
  const [open, setOpen] = useState(false);
  const [pinned, setPinned] = useState(false);
  const [mounted, setMounted] = useState(false);
  const [pos, setPos] = useState<Placement | null>(null);

  useEffect(() => setMounted(true), []);

  const close = useCallback(() => {
    window.clearTimeout(inTimer.current);
    window.clearTimeout(outTimer.current);
    setOpen(false);
    setPinned(false);
  }, []);

  const show = useCallback(() => {
    window.dispatchEvent(new CustomEvent(OPEN_EVENT, { detail: uid }));
    setOpen(true);
  }, [uid]);

  // Only one hint is open at a time: when another opens, this one closes.
  useEffect(() => {
    const onOther = (e: Event) => {
      if ((e as CustomEvent).detail !== uid) close();
    };
    window.addEventListener(OPEN_EVENT, onOther);
    return () => {
      window.removeEventListener(OPEN_EVENT, onOther);
      window.clearTimeout(inTimer.current);
      window.clearTimeout(outTimer.current);
    };
  }, [uid, close]);

  const reposition = useCallback(() => {
    const b = btnRef.current;
    const p = popRef.current;
    if (!b || !p) return;
    const r = b.getBoundingClientRect();
    const next = computePlacement({ top: r.top, bottom: r.bottom, left: r.left, right: r.right }, { w: p.offsetWidth, h: p.offsetHeight }, { w: window.innerWidth, h: window.innerHeight }, side);
    setPos((cur) => (cur && cur.top === next.top && cur.left === next.left && cur.side === next.side ? cur : next));
  }, [side]);

  // Top layer: the explanation opens in the browser's "top layer"; no z-indexed layer (dialog, menu) can cover it and a scrolled
  // dialog does not clip it. In an old browser (no showPopover) a high z-index remains as a fallback. Must run BEFORE reposition: it has to be open to be measured.
  useLayoutEffect(() => {
    const el = popRef.current as (HTMLDivElement & { showPopover?: () => void; hidePopover?: () => void }) | null;
    if (!el || typeof el.showPopover !== 'function' || typeof el.hidePopover !== 'function') return;
    try {
      const shown = el.matches(':popover-open');
      if (open && !shown) el.showPopover();
      else if (!open && shown) el.hidePopover();
    } catch {
      /* yedek: z-index */
    }
  }, [open, mounted]);

  useLayoutEffect(() => {
    if (open) reposition();
  }, [open, reposition, text]);

  useEffect(() => {
    if (!open) return;
    const onScroll = () => reposition();
    const onDown = (e: PointerEvent) => {
      const n = e.target as Node;
      if (btnRef.current?.contains(n) || popRef.current?.contains(n)) return;
      close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      // So another layer (modal) does not handle Esc before this hint: while a hint is open, Esc closes it first.
      e.stopPropagation();
      const hadFocus = popRef.current?.contains(document.activeElement);
      close();
      if (hadFocus || document.activeElement === btnRef.current) btnRef.current?.focus();
    };
    window.addEventListener('scroll', onScroll, true);
    window.addEventListener('resize', onScroll);
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey, true);
    return () => {
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', onScroll);
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
    };
  }, [open, reposition, close]);

  const enter = () => {
    window.clearTimeout(outTimer.current);
    if (open) return;
    window.clearTimeout(inTimer.current);
    inTimer.current = window.setTimeout(show, HOVER_IN_MS);
  };
  const leave = () => {
    window.clearTimeout(inTimer.current);
    if (pinned) return;
    window.clearTimeout(outTimer.current);
    outTimer.current = window.setTimeout(() => setOpen(false), HOVER_OUT_MS);
  };

  const onBlur = (e: React.FocusEvent) => {
    const next = e.relatedTarget as Node | null;
    if (next && (btnRef.current?.contains(next) || popRef.current?.contains(next))) return;
    close();
  };

  const hasLink = !!guide;
  const accessible = label || t('info.label');
  const popup = (
    <div
      ref={popRef}
      id={popId}
      role={hasLink ? 'dialog' : 'tooltip'}
      aria-modal={hasLink ? 'false' : undefined}
      aria-label={hasLink ? accessible : undefined}
      hidden={!open}
      {...({ popover: 'manual' } as Record<string, string>)}
      data-info-content=""
      data-testid={testId ? `${testId}-content` : undefined}
      data-side={pos?.side}
      onMouseEnter={() => window.clearTimeout(outTimer.current)}
      onMouseLeave={leave}
      onBlur={onBlur}
      style={{ position: 'fixed', inset: 'auto', margin: 0, overflow: 'visible', top: pos?.top ?? 0, left: pos?.left ?? 0, maxWidth: 'min(320px, calc(100vw - 16px))', width: 'max-content', visibility: pos ? 'visible' : 'hidden' }}
      className="z-popover rounded-md border border-border bg-surface px-3 py-2 text-xs font-normal normal-case leading-relaxed tracking-normal text-foreground shadow-overlay"
    >
      {title && <p className="mb-0.5 font-semibold">{title}</p>}
      <div className="whitespace-normal break-words text-left">{text}</div>
      {guide && (
        <a href={docsUrl(guide)} target="_blank" rel="noopener noreferrer" className="mt-1.5 inline-block font-semibold text-primary hover:underline" data-testid={testId ? `${testId}-guide` : undefined}>
          {t('info.guide')} →
        </a>
      )}
    </div>
  );

  return (
    <span className={`relative inline-flex align-middle ${className}`} onMouseEnter={enter} onMouseLeave={leave}>
      <button
        ref={btnRef}
        type="button"
        data-testid={testId}
        data-infohint=""
        aria-label={accessible}
        aria-expanded={open}
        aria-controls={popId}
        aria-describedby={popId}
        onClick={(e) => {
          // So the icon in a column header does not trigger sorting, and the icon in a label does not focus the field.
          e.stopPropagation();
          e.preventDefault();
          if (pinned) close();
          else {
            window.clearTimeout(inTimer.current);
            window.clearTimeout(outTimer.current);
            setPinned(true);
            show();
          }
        }}
        onFocus={(e) => {
          if (e.currentTarget.matches(':focus-visible') && Date.now() - lastTabAt < TAB_FOCUS_MS) show();
        }}
        onBlur={onBlur}
        className="inline-flex h-5 w-5 items-center justify-center rounded-full text-muted transition hover:text-primary focus:outline-none before:absolute before:-inset-1.5 before:content-['']"
      >
        <Info className="h-3.5 w-3.5" aria-hidden />
      </button>
      {mounted ? createPortal(popup, document.body) : null}
    </span>
  );
}
