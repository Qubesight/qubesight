// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { useLayoutEffect, type RefObject } from 'react';

// Same query as the Tailwind `fit` variant: wide and tall screens use the no-scroll layout.
const FIT_QUERY = '(min-width: 1280px) and (min-height: 760px)';

/** Height of the table head plus as many whole body rows as fit into `room` (at least `min`). */
function wholeRowsHeight(body: HTMLElement, room: number, min = 48): number {
  let h = body.querySelector('thead')?.getBoundingClientRect().height ?? 0;
  for (const tr of Array.from(body.querySelectorAll('tbody > tr'))) {
    const rh = tr.getBoundingClientRect().height;
    if (h + rh > room) break;
    h += rh;
  }
  return Math.max(h, min);
}

/**
 * Column mode: in the no-scroll (fit) layout, caps a scrolling table body inside a fixed-height column so the column ends on a whole
 * row and no card shows half a row. The body first takes its natural height; if the column then overflows, the body shrinks by the
 * overflow and is rounded down to whole rows. Outside the fit layout nothing is capped.
 */
export function useWholeRowFit(colRef: RefObject<HTMLElement | null>, bodyRef: RefObject<HTMLElement | null>, deps: unknown[]) {
  useLayoutEffect(() => {
    const col = colRef.current;
    const body = bodyRef.current;
    if (!col || !body || typeof window === 'undefined') return undefined;
    const mq = window.matchMedia(FIT_QUERY);
    const apply = () => {
      body.style.maxHeight = '';
      if (!mq.matches) return;
      const last = col.lastElementChild as HTMLElement | null;
      const overflow = (last ? last.getBoundingClientRect().bottom : 0) - col.getBoundingClientRect().bottom;
      if (overflow <= 0) return;
      body.style.maxHeight = `${wholeRowsHeight(body, body.getBoundingClientRect().height - overflow)}px`;
    };
    apply();
    // The column's height is set by the page grid, so observing it does not feed back into the cap.
    const ro = new ResizeObserver(apply);
    ro.observe(col);
    mq.addEventListener('change', apply);
    return () => {
      ro.disconnect();
      mq.removeEventListener('change', apply);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
}

/**
 * Self mode: for a table scroller that grows to fill its card (flex-1) in the fit layout, rounds its height down to whole rows so the
 * last visible row is never cut. Re-measured on window resize and when `deps` change.
 */
export function useWholeRowBody(bodyRef: RefObject<HTMLElement | null>, deps: unknown[]) {
  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (!body || typeof window === 'undefined') return undefined;
    const mq = window.matchMedia(FIT_QUERY);
    const apply = () => {
      body.style.maxHeight = '';
      if (!mq.matches) return;
      const room = body.clientHeight;
      if (body.scrollHeight <= room) return;
      body.style.maxHeight = `${wholeRowsHeight(body, room)}px`;
    };
    apply();
    window.addEventListener('resize', apply);
    mq.addEventListener('change', apply);
    return () => {
      window.removeEventListener('resize', apply);
      mq.removeEventListener('change', apply);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
}

let ownerSeq = 0;

/** Nearest ancestor that scrolls or clips vertically and is height-limited (its content is taller than its box). */
function scrollingAncestor(from: HTMLElement): HTMLElement | null {
  for (let el = from.parentElement, depth = 0; el && depth < 8 && el !== document.body; el = el.parentElement, depth++) {
    const oy = window.getComputedStyle(el).overflowY;
    if ((oy === 'auto' || oy === 'scroll' || oy === 'hidden') && el.scrollHeight > el.clientHeight + 1) return el;
  }
  return null;
}

/**
 * Ancestor mode (used by DataTable): in the fit layout, when the table sits in a height-limited scrolling card body and a table row
 * is cut by the bottom edge of that body, the body is shortened so it ends on the last whole row. Nothing changes when no row is cut
 * (the edge falls on other content) or outside the fit layout. The cut is measured at the top of the scroll range.
 */
export function useWholeRowScroller(anchorRef: RefObject<HTMLElement | null>, deps: unknown[]) {
  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    if (!anchor || typeof window === 'undefined' || typeof ResizeObserver === 'undefined') return undefined;
    const mq = window.matchMedia(FIT_QUERY);
    const id = String(++ownerSeq);
    let scroller: HTMLElement | null = null;
    // Several tables may share one scroller: each one only undoes a cap it set itself.
    const release = () => {
      if (scroller && scroller.dataset.wholeRowOwner === id) {
        scroller.style.maxHeight = '';
        delete scroller.dataset.wholeRowOwner;
      }
    };
    const apply = () => {
      release();
      if (!mq.matches) return;
      scroller = scrollingAncestor(anchor);
      if (!scroller || (scroller.dataset.wholeRowOwner && scroller.dataset.wholeRowOwner !== id)) return;
      // The scroller can change size without the table changing (the card around it settles later): watch it too.
      if (watched !== scroller) {
        if (watched) ro.unobserve(watched);
        watched = scroller;
        ro.observe(scroller);
      }
      const box = scroller.getBoundingClientRect();
      const top = box.top + scroller.clientTop - scroller.scrollTop;
      const room = scroller.clientHeight;
      const rows = Array.from(anchor.querySelectorAll('tbody > tr'));
      for (let i = 0; i < rows.length; i++) {
        const r = rows[i].getBoundingClientRect();
        const start = r.top - top;
        const end = r.bottom - top;
        if (start < room && end > room + 1) {
          // Trim only when at least one whole row stays: a first row taller than the room is left to scroll.
          if (i > 0 && start > 24) {
            scroller.style.maxHeight = `${Math.floor(start + (scroller.offsetHeight - room))}px`;
            scroller.dataset.wholeRowOwner = id;
          }
          return;
        }
      }
    };
    let watched: HTMLElement | null = null;
    const ro = new ResizeObserver(() => apply());
    ro.observe(anchor);
    apply();
    window.addEventListener('resize', apply);
    mq.addEventListener('change', apply);
    return () => {
      ro.disconnect();
      window.removeEventListener('resize', apply);
      mq.removeEventListener('change', apply);
      release();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
}
