// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Where focus goes back to when a dialog closes. Pure module (no React): scripts/focus-return.test.cjs drives it with a small fake DOM.
//
// The opener is taken when the dialog starts to open (during the render that opens it), i.e. before an `autoFocus` control of the dialog
// moves the focus and before a menu that opened the dialog is removed. When the opener is gone at close time, focus goes to:
//   1. the trigger of the menu the opener was an item of (the button whose `aria-controls` names the menu, or the expanded
//      `aria-haspopup` button next to it),
//   2. the element now carrying the opener's test id (a list that re-rendered replaced the node),
//   3. the last element that had focus before the opener and is still on the page (menus without ARIA wiring).

/** Minimal element shape this module needs (a real HTMLElement fits). */
export interface FocusEl {
  isConnected: boolean;
  focus: (opts?: { preventScroll?: boolean }) => void;
  getAttribute: (name: string) => string | null;
  closest: (sel: string) => FocusEl | null;
  contains: (other: FocusEl | null) => boolean;
  parentElement: FocusEl | null;
  querySelector: (sel: string) => FocusEl | null;
  id: string;
}

/** Minimal document shape this module needs. */
export interface FocusDoc {
  activeElement: FocusEl | null;
  body: FocusEl | null;
  querySelector: (sel: string) => FocusEl | null;
  querySelectorAll: (sel: string) => ArrayLike<FocusEl>;
  addEventListener: (type: string, fn: (e: { target: unknown }) => void, capture?: boolean) => void;
}

export interface OpenerRecord {
  /** The focused element when the dialog started to open (null when nothing but the page body had focus). */
  el: FocusEl | null;
  testId: string;
  /** Trigger button of the menu the opener sits in, if any. */
  trigger: FocusEl | null;
  triggerTestId: string;
  /** Elements focused before the opener, most recent last. */
  earlier: FocusEl[];
}

const HISTORY_MAX = 8;
const history: FocusEl[] = [];
const installed = new WeakSet<object>();

/** Records the focus moves of the page so a removed opener can fall back to the control focused before it. Safe to call more than once. */
export function trackFocus(doc: FocusDoc): void {
  if (installed.has(doc)) return;
  installed.add(doc);
  doc.addEventListener('focusin', (e) => noteFocus(doc, e.target as FocusEl), true);
}

export function noteFocus(doc: FocusDoc, el: FocusEl | null): void {
  if (!el || el === doc.body) return;
  const i = history.indexOf(el);
  if (i >= 0) history.splice(i, 1);
  history.push(el);
  if (history.length > HISTORY_MAX) history.shift();
}

/** For tests: forget the recorded focus moves. */
export function resetFocusHistory(): void {
  history.length = 0;
}

const quote = (s: string) => `"${s.replace(/["\\]/g, '\\$&')}"`;

/** Trigger of the menu (role menu/listbox) that contains `el`, or null. */
export function menuTrigger(doc: FocusDoc, el: FocusEl): FocusEl | null {
  const menu = el.closest('[role="menu"], [role="listbox"]');
  if (!menu) return null;
  if (menu.id) {
    const byControls = doc.querySelector(`[aria-controls=${quote(menu.id)}]`);
    if (byControls) return byControls;
  }
  const labelledBy = menu.getAttribute('aria-labelledby');
  if (labelledBy) {
    const byLabel = doc.querySelector(`[id=${quote(labelledBy.split(/\s+/)[0])}]`);
    if (byLabel) return byLabel;
  }
  // A dropdown drawn next to its button: the expanded popup button of the nearest common parent.
  for (let p = menu.parentElement; p; p = p.parentElement) {
    const near = p.querySelector('[aria-haspopup][aria-expanded="true"]');
    if (near) return near;
  }
  // A menu drawn in a portal: the only expanded popup button of the page.
  const open = Array.from(doc.querySelectorAll('[aria-haspopup][aria-expanded="true"]'));
  return open.length === 1 ? open[0] : null;
}

/** Takes the opener; call it when the dialog starts to open (before its controls mount). */
export function captureOpener(doc: FocusDoc): OpenerRecord {
  const active = doc.activeElement;
  const el = active && active !== doc.body ? active : null;
  const trigger = el ? menuTrigger(doc, el) : null;
  return {
    el,
    testId: el?.getAttribute('data-testid') || '',
    trigger,
    triggerTestId: trigger?.getAttribute('data-testid') || '',
    earlier: history.filter((x) => x !== el),
  };
}

/**
 * Moves focus back for a dialog that closed; `inside` tells whether an element belongs to the closing dialog (never a target).
 * Returns the element that got focus, or null (nothing usable, e.g. the dialog was opened by a click on plain text).
 */
export function restoreFocus(rec: OpenerRecord | null, doc: FocusDoc, inside: (el: FocusEl) => boolean = () => false): FocusEl | null {
  if (!rec || !rec.el) return null;
  const usable = (x: FocusEl | null | undefined): x is FocusEl => !!x && x.isConnected && x !== doc.body && !inside(x);
  const byTestId = (id: string) => (id ? doc.querySelector(`[data-testid=${quote(id)}]`) : null);
  const candidates: (FocusEl | null)[] = [rec.el, rec.trigger, byTestId(rec.testId), byTestId(rec.triggerTestId)];
  for (let i = rec.earlier.length - 1; i >= 0; i--) candidates.push(rec.earlier[i]);
  const target = candidates.find(usable) ?? null;
  target?.focus();
  return target;
}
