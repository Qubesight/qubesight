// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Focus handling shared by every dialog (assurance Modal, ConfirmModal and the dialogs built on them): focus moves into the dialog
// (an `autofocus` / `data-autofocus` element wins, else the first control of the body, never an (i) hint), Tab stays inside, Escape
// closes only the topmost dialog (unless a menu or list inside it is open: that popup takes the Escape), and focus returns to the opener
// on close. The opener is taken in the render that opens the dialog, before an autoFocus control or a closing menu moves the focus
// (see focusReturn.ts for the fallbacks when the opener is gone).

import { useEffect, useId, useRef, type RefObject } from 'react';
import { captureOpener, restoreFocus, trackFocus, type FocusDoc, type FocusEl, type OpenerRecord } from './focusReturn';

// Open dialogs, innermost last: Escape and the focus trap act only on the topmost one, so a dialog opened from a dialog closes alone.
const MODAL_STACK: string[] = [];
export const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), summary, iframe, [contenteditable="true"], [tabindex]:not([tabindex="-1"])';

/** Controls Tab can reach inside `root`, in document order: shown (also position: fixed ones), not taken out of the order by tabindex -1.
 *  A named radio group is one tab stop, as in the browser: its checked radio, or its first one when none is checked. */
export function tabbables(root: ParentNode): HTMLElement[] {
  const all = Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((x) => x.tabIndex >= 0 && x.getClientRects().length > 0 && !x.closest('[inert]'));
  const group = (x: HTMLElement) => (x.getAttribute('type') === 'radio' ? x.getAttribute('name') || '' : '');
  const isChecked = (x: HTMLElement) => ('checked' in x ? !!(x as HTMLInputElement).checked : x.hasAttribute('checked'));
  const stop = new Map<string, HTMLElement>();
  for (const x of all) {
    const g = group(x);
    if (!g) continue;
    const cur = stop.get(g);
    if (!cur || (!isChecked(cur) && isChecked(x))) stop.set(g, x);
  }
  return all.filter((x) => !group(x) || stop.get(group(x)) === x);
}

/** First control that may take the initial focus: (i) hints are skipped, they open on focus and would cover the title. */
export function firstFocusable(root: ParentNode | null | undefined): HTMLElement | null {
  if (!root) return null;
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).find((x) => !x.closest('[data-infohint]')) ?? null;
}

/** True while the focus sits in an open popup (menu, list box, expanded combo box): Escape belongs to that popup, not to the dialog. */
export function focusInOpenPopup(active: Element | null): boolean {
  if (!active) return false;
  if (active.closest('[role="menu"], [role="listbox"]')) return true;
  return active.getAttribute('aria-expanded') === 'true' && (active.getAttribute('role') === 'combobox' || active.hasAttribute('aria-haspopup'));
}

export function useModalFocus(
  box: RefObject<HTMLElement>,
  open: boolean,
  onEscape: () => void,
  opts: { dismissible?: boolean; bodySelector?: string; capture?: boolean } = {},
): void {
  const id = useId();
  const escRef = useRef(onEscape);
  escRef.current = onEscape;
  const dismissRef = useRef(opts.dismissible !== false);
  dismissRef.current = opts.dismissible !== false;
  const bodySelector = opts.bodySelector ?? '[data-modal-body]';
  // capture: the dialog takes Escape before any other key listener of the page (used by the confirmation dialog, which may sit on top
  // of a screen's own key handling) and stops it there.
  const capture = !!opts.capture;
  // The opener, taken while rendering the change to open (no DOM change yet: no autoFocus has run, an open menu is still there).
  const openerRef = useRef<OpenerRecord | null>(null);
  const wasOpen = useRef(false);
  if (typeof document !== 'undefined') {
    trackFocus(document as unknown as FocusDoc);
    if (open && !wasOpen.current) openerRef.current = captureOpener(document as unknown as FocusDoc);
  }
  wasOpen.current = open;

  useEffect(() => {
    if (!open) return;
    MODAL_STACK.push(id);
    const opener = openerRef.current;
    const boxEl = box.current;
    const raf = requestAnimationFrame(() => {
      const el = box.current;
      if (!el || el.contains(document.activeElement)) return;
      const target = el.querySelector<HTMLElement>('[autofocus], [data-autofocus]') ?? firstFocusable(el.querySelector(bodySelector)) ?? firstFocusable(el) ?? el;
      target.focus();
    });
    const onKey = (e: KeyboardEvent) => {
      if (MODAL_STACK[MODAL_STACK.length - 1] !== id) return;
      if (e.key === 'Escape') {
        // A menu, list or hint inside the dialog that handled the key (or holds the focus) closes alone.
        if (e.defaultPrevented || focusInOpenPopup(document.activeElement)) return;
        if (capture) e.stopPropagation();
        if (dismissRef.current) escRef.current();
        return;
      }
      if (e.key !== 'Tab' || !box.current) return;
      const root = box.current;
      const items = tabbables(root);
      if (items.length === 0) {
        e.preventDefault();
        root.focus();
        return;
      }
      const first = items[0];
      const last = items[items.length - 1];
      if (e.shiftKey && (document.activeElement === first || !root.contains(document.activeElement))) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && (document.activeElement === last || !root.contains(document.activeElement))) {
        e.preventDefault();
        first.focus();
      } else {
        // Safety net for controls the list above does not know (custom widgets, content shown or hidden by the key itself): if the
        // browser's own move left the dialog, focus wraps around as it would from the last (or first) control.
        window.setTimeout(() => {
          if (MODAL_STACK[MODAL_STACK.length - 1] !== id || !box.current || box.current.contains(document.activeElement)) return;
          if (focusInOpenPopup(document.activeElement)) return;
          const now = tabbables(box.current);
          (e.shiftKey ? now[now.length - 1] : now[0])?.focus();
        }, 0);
      }
    };
    window.addEventListener('keydown', onKey, capture);
    return () => {
      cancelAnimationFrame(raf);
      window.removeEventListener('keydown', onKey, capture);
      const i = MODAL_STACK.lastIndexOf(id);
      if (i >= 0) MODAL_STACK.splice(i, 1);
      restoreFocus(opener, document as unknown as FocusDoc, (x: FocusEl) => !!boxEl && boxEl.contains(x as unknown as Node));
    };
  }, [open, id, box, bodySelector, capture]);
}
