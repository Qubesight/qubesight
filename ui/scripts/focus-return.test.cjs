#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Dialog focus return (src/components/ui/focusReturn.ts, used by useModalFocus) against a small fake DOM:
//   - opener = plain button; the dialog's own autoFocus field must not become the "opener";
//   - opener = menu item that is removed when the menu closes: focus goes to the menu's trigger (aria-controls, nearby expanded button,
//     or, for a menu without ARIA wiring, the control focused before the item);
//   - nested confirm inside a dialog: focus returns to the inner opener, then to the outer one;
//   - Escape inside an open menu belongs to the menu; the focus trap list skips hidden and tabindex -1 controls and knows <summary>.
// Plus source checks: the hook takes the opener during render (before autoFocus), RowActions lets Escape (menu closed) and Tab reach the
// dialog, and no component swallows every key of a subtree.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

const src = path.resolve(__dirname, '..', 'src');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-focus-'));
for (const f of ['focusReturn.ts', 'useModalFocus.ts']) {
  const out = ts.transpileModule(fs.readFileSync(path.join(src, 'components/ui', f), 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  fs.writeFileSync(path.join(tmp, f.replace(/\.ts$/, '.js')), out.replace(/require\("react"\)/g, `require(${JSON.stringify(require.resolve('react'))})`));
}
const fr = require(path.join(tmp, 'focusReturn.js'));
const mf = require(path.join(tmp, 'useModalFocus.js'));
fs.rmSync(tmp, { recursive: true, force: true });

// ---- fake DOM: elements with attributes, a tree, focus, and the attribute selectors the modules use ----
function parseSel(sel) {
  return sel.split(',').map((part) => {
    const full = part.trim();
    const p = full.replace(/:not\([^)]*\)/g, '');
    const tag = (p.match(/^[a-z]+/) || [''])[0];
    const attrs = [...p.matchAll(/\[([\w-]+)(?:="((?:[^"\\]|\\.)*)")?\]/g)].map((m) => [m[1], m[2] === undefined ? null : m[2].replace(/\\(.)/g, '$1')]);
    const nots = [...full.matchAll(/:not\(\[([\w-]+)(?:="([^"]*)")?\]\)/g)].map((m) => [m[1], m[2] === undefined ? null : m[2]]);
    return { tag, attrs, nots };
  });
}
function matches(el, sel) {
  return parseSel(sel).some(({ tag, attrs, nots }) => (!tag || el.tag === tag)
    && attrs.every(([k, v]) => (v === null ? el.attrs[k] !== undefined : el.attrs[k] === v))
    && nots.every(([k, v]) => !(v === null ? el.attrs[k] !== undefined : el.attrs[k] === v)));
}
function makeDoc() {
  const doc = {
    activeElement: null,
    listeners: [],
    addEventListener(type, fn) { this.listeners.push({ type, fn }); },
    querySelector(sel) { return this.body.querySelector(sel); },
    querySelectorAll(sel) { return this.body.querySelectorAll(sel); },
  };
  const make = (tag, attrs = {}) => {
    const el = {
      tag, attrs: { ...attrs }, children: [], parentElement: null, tabIndex: attrs.tabindex !== undefined ? Number(attrs.tabindex) : 0, shown: true,
      get id() { return this.attrs.id || ''; },
      get isConnected() { let x = this; while (x.parentElement) x = x.parentElement; return x === doc.body; },
      getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; },
      hasAttribute(k) { return this.attrs[k] !== undefined; },
      setAttribute(k, v) { this.attrs[k] = String(v); },
      append(...kids) { for (const k of kids) { k.parentElement = this; this.children.push(k); } return this; },
      remove() { if (!this.parentElement) return; const s = this.parentElement.children; s.splice(s.indexOf(this), 1); this.parentElement = null; },
      contains(o) { for (let x = o; x; x = x.parentElement) if (x === this) return true; return false; },
      closest(sel) { for (let x = this; x; x = x.parentElement) if (matches(x, sel)) return x; return null; },
      querySelectorAll(sel) { const out = []; const walk = (n) => { for (const c of n.children) { if (matches(c, sel)) out.push(c); walk(c); } }; walk(this); return out; },
      querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
      getClientRects() { for (let x = this; x; x = x.parentElement) if (!x.shown) return []; return [{}]; },
      focus() { doc.activeElement = this; fr.noteFocus(doc, this); },
    };
    return el;
  };
  doc.body = make('body');
  doc.activeElement = doc.body;
  doc.make = make;
  return doc;
}
// Opening a dialog the way React does it: the hook's render takes the opener, then the commit mounts the dialog and runs autoFocus.
function openDialog(doc, { autoFocusField = true } = {}) {
  const rec = fr.captureOpener(doc);
  const box = doc.make('div', { role: 'dialog' });
  const input = doc.make('input', { 'data-testid': 'dlg-field' });
  const cancel = doc.make('button', { 'data-testid': 'dlg-cancel' });
  box.append(input, cancel);
  doc.body.append(box);
  if (autoFocusField) input.focus(); else cancel.focus();
  return { rec, box, input, cancel };
}
function closeDialog(doc, d) {
  d.box.remove();
  return fr.restoreFocus(d.rec, doc, (x) => d.box.contains(x));
}

test('opener = plain button: focus returns to it, also when the dialog autofocuses its own field', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const btn = doc.make('button', { 'data-testid': 'open-btn' });
  doc.body.append(btn);
  btn.focus();
  const d = openDialog(doc, { autoFocusField: true });
  assert.equal(d.rec.el, btn, 'opener taken before autoFocus');
  assert.equal(doc.activeElement, d.input);
  assert.equal(closeDialog(doc, d), btn);
  assert.equal(doc.activeElement, btn);
});

test('opener node replaced by a re-render: the same test id finds the new node', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const row = doc.make('button', { 'data-testid': 'row-7-edit' });
  doc.body.append(row);
  row.focus();
  const d = openDialog(doc);
  row.remove();
  const fresh = doc.make('button', { 'data-testid': 'row-7-edit' });
  doc.body.append(fresh);
  assert.equal(closeDialog(doc, d), fresh);
});

test('opener = item of a portal menu (aria-controls): focus goes to the menu trigger after the menu is gone', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const trigger = doc.make('button', { 'aria-haspopup': 'menu', 'aria-expanded': 'true', 'aria-controls': ':r5:', 'data-testid': 'row-actions-menu' });
  const cell = doc.make('span').append(trigger);
  const menu = doc.make('div', { role: 'menu', id: ':r5:' });
  const item = doc.make('button', { role: 'menuitem', tabindex: '-1', 'data-testid': 'row-action-delete' });
  menu.append(item);
  doc.body.append(cell, menu);
  trigger.focus();
  item.focus();
  const d = openDialog(doc);
  assert.equal(d.rec.trigger, trigger);
  menu.remove();
  trigger.setAttribute('aria-expanded', 'false');
  assert.equal(closeDialog(doc, d), trigger);
});

test('opener = item of a dropdown next to its button (aria-haspopup, no id): focus goes to that button', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const other = doc.make('button', { 'aria-haspopup': 'menu', 'aria-expanded': 'false' });
  const trigger = doc.make('button', { 'aria-haspopup': 'menu', 'aria-expanded': 'true', 'data-testid': 'report-save-menu' });
  const menu = doc.make('div', { role: 'menu' });
  const item = doc.make('button', { role: 'menuitem' });
  menu.append(item);
  doc.body.append(other, doc.make('div').append(trigger, menu));
  item.focus();
  const d = openDialog(doc);
  menu.remove();
  assert.equal(closeDialog(doc, d), trigger);
});

test('opener = item of a menu without ARIA wiring: focus goes to the control focused before the item', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const exportBtn = doc.make('button');
  const list = doc.make('div');
  const item = doc.make('button');
  list.append(item);
  doc.body.append(exportBtn, list);
  exportBtn.focus();
  item.focus();
  const d = openDialog(doc);
  list.remove();
  assert.equal(closeDialog(doc, d), exportBtn);
});

test('nested confirm inside a dialog: focus returns to the inner opener, then to the outer opener', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const outerOpener = doc.make('button', { 'data-testid': 'outer-open' });
  doc.body.append(outerOpener);
  outerOpener.focus();
  const outer = openDialog(doc);
  const innerOpener = doc.make('button', { 'data-testid': 'member-remove' });
  outer.box.append(innerOpener);
  innerOpener.focus();
  const inner = openDialog(doc, { autoFocusField: false });
  assert.equal(inner.rec.el, innerOpener);
  assert.equal(closeDialog(doc, inner), innerOpener);
  assert.equal(closeDialog(doc, outer), outerOpener);
});

test('dialog opened by a click on plain text (no focused opener): focus is left alone', () => {
  fr.resetFocusHistory();
  const doc = makeDoc();
  const d = openDialog(doc);
  assert.equal(d.rec.el, null);
  assert.equal(closeDialog(doc, d), null);
});

test('Escape belongs to an open menu or expanded combo box inside the dialog', () => {
  const doc = makeDoc();
  const menu = doc.make('div', { role: 'menu' });
  const item = doc.make('button', { role: 'menuitem' });
  menu.append(item);
  const combo = doc.make('input', { role: 'combobox', 'aria-expanded': 'true' });
  const closedCombo = doc.make('input', { role: 'combobox', 'aria-expanded': 'false' });
  const plain = doc.make('button');
  doc.body.append(menu, combo, closedCombo, plain);
  assert.equal(mf.focusInOpenPopup(item), true);
  assert.equal(mf.focusInOpenPopup(combo), true);
  assert.equal(mf.focusInOpenPopup(closedCombo), false);
  assert.equal(mf.focusInOpenPopup(plain), false);
});

test('focus trap list: <summary> is a stop; hidden, closed <details> content and tabindex -1 controls are not', () => {
  const doc = makeDoc();
  const box = doc.make('div');
  const close = doc.make('button');
  const hint = doc.make('button', { 'data-infohint': '' });
  const summary = doc.make('summary');
  const inClosed = doc.make('input');
  const closedBody = doc.make('div').append(inClosed);
  closedBody.shown = false;
  const skip = doc.make('button', { tabindex: '-1' });
  const disabled = doc.make('button', { disabled: '' });
  box.append(close, hint, doc.make('details').append(summary, closedBody), skip, disabled);
  doc.body.append(box);
  assert.deepEqual(mf.tabbables(box), [close, hint, summary]);
  assert.equal(mf.firstFocusable(box), close);
});

test('focus trap list: a named radio group is one stop (the checked radio, else the first)', () => {
  const doc = makeDoc();
  const box = doc.make('div');
  const name = doc.make('input');
  const smart = doc.make('input', { type: 'radio', name: 'policy' });
  const open = doc.make('input', { type: 'radio', name: 'policy' });
  const a = doc.make('input', { type: 'radio', name: 'other' });
  const b = doc.make('input', { type: 'radio', name: 'other' });
  const close = doc.make('button');
  smart.checked = true;
  open.checked = false;
  box.append(name, smart, open, a, b, close);
  doc.body.append(box);
  assert.deepEqual(mf.tabbables(box), [name, smart, a, close]);
  smart.checked = false;
  open.checked = true;
  assert.deepEqual(mf.tabbables(box), [name, open, a, close], 'the last stop is the checked radio, not the last radio of the group');
});

// ---- source checks ----
const read = (rel) => fs.readFileSync(path.join(src, rel), 'utf8');

test('useModalFocus takes the opener while rendering (before autoFocus) and restores it through focusReturn', () => {
  const s = read('components/ui/useModalFocus.ts');
  const capture = s.indexOf('captureOpener(document');
  const effect = s.indexOf('useEffect(');
  assert.ok(capture > 0 && capture < effect, 'captureOpener must run in the hook body, not inside the effect');
  assert.match(s, /restoreFocus\(opener, document/);
  assert.ok(!/const opener = document\.activeElement/.test(s), 'the effect must not read the opener from document.activeElement');
  assert.match(s, /e\.defaultPrevented \|\| focusInOpenPopup\(document\.activeElement\)/);
});

test('RowActions lets Escape (menu closed) and Tab reach a dialog around the row', () => {
  const s = read('components/ui/RowActions.tsx');
  assert.match(s, /if \(e\.key === 'Tab' \|\| \(e\.key === 'Escape' && !open\)\) return;\s*e\.stopPropagation\(\);/);
  assert.match(s, /onKeyDown=\{onCellKey\}/);
  assert.match(s, /else if \(e\.key === 'Tab'\) close\(\);/);
});

test('no component swallows every key of a subtree (Escape and Tab must reach dialogs)', () => {
  const bad = [];
  const walk = (dir) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (/\.tsx?$/.test(e.name) && /onKeyDown=\{\(\w*\)\s*=>\s*\w+\.stopPropagation\(\)\}/.test(fs.readFileSync(p, 'utf8'))) bad.push(path.relative(src, p));
    }
  };
  walk(src);
  assert.deepEqual(bad, []);
});

test('portal menus put focus back on their button when Tab closes them', () => {
  for (const f of ['components/ui/RowActions.tsx', 'components/shell/PageShell.tsx']) {
    const s = read(f);
    assert.ok(/key === 'Tab'\)\s*(close\(\)|\{\s*\/\/[^\n]*\n\s*setOpen\(false\);\s*btn\.current\?\.focus\(\);)/.test(s), f);
  }
});

console.log(`${passed} passed`);
