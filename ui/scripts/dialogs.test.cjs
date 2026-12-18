#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Every dialog of the app has the same keyboard behaviour: Escape closes the topmost dialog, focus moves into it (never onto an (i)
// hint), Tab stays inside and focus returns to the opener. The shared Modal and ConfirmModal provide it through useModalFocus; a screen
// that keeps its own overlay markup calls the same hook. A new hand-rolled "fixed inset-0" overlay without it fails here.
'use strict';
const fs = require('fs');
const path = require('path');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const read = (rel) => fs.readFileSync(path.join(src, rel), 'utf8');
let passed = 0;
const test = (name, fn) => { fn(); passed++; console.log(`PASS ${name}`); };

// Overlays that are not dialogs, with the reason.
const NOT_DIALOGS = {
  'components/Sidebar.tsx': 'backdrop of the mobile navigation drawer; the drawer has its own Escape, focus trap and focus return',
  'components/assurance/shared.tsx': 'the shared Modal itself',
  'components/ui/ConfirmModal.tsx': 'the shared confirmation dialog itself',
};

function walk(dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.tsx$/.test(e.name)) out.push(path.relative(src, p).split(path.sep).join('/'));
  }
  return out;
}

test('every fixed full-screen overlay uses the shared dialog focus hook or is listed as not a dialog', () => {
  const bad = [];
  for (const f of walk(src)) {
    const s = read(f);
    if (!/fixed inset-0/.test(s) || NOT_DIALOGS[f]) continue;
    if (!/useModalFocus\(/.test(s)) bad.push(f);
  }
  assert.deepStrictEqual(bad, [], `overlays without useModalFocus:\n${bad.join('\n')}`);
});

test('shared Modal and ConfirmModal use the hook; the hook skips (i) hints for the initial focus', () => {
  assert.match(read('components/assurance/shared.tsx'), /useModalFocus\(box, open, onClose, \{ dismissible \}\)/);
  assert.match(read('components/ui/ConfirmModal.tsx'), /useModalFocus\(box, true, \(\) => onClose\(false\)/);
  const hook = read('components/ui/useModalFocus.ts');
  assert.match(hook, /closest\('\[data-infohint\]'\)/);
  assert.match(hook, /MODAL_STACK\[MODAL_STACK\.length - 1\] !== id/);
  assert.match(hook, /restoreFocus\(opener, document/);
});

test('destructive confirmations start on Cancel; no destructive button takes the initial focus anywhere', () => {
  const ui = read('components/ui/ConfirmModal.tsx');
  assert.match(ui, /const startOnCancel = \(tone === 'danger' \|\| !!pending\.startOnCancel\) && !pending\.infoOnly && !pending\.requireText;/);
  // A confirm that changes a running system starts on Cancel too, also when it is not red (rc3: TLS renew, Guardium policy reinstall).
  assert.equal((read('components/settings/TlsCertificateView.tsx').match(/tone: 'primary', startOnCancel: true/g) || []).length, 2, 'TLS apply/renew start on Cancel');
  assert.match(read('components/guardium/PoliciesView.tsx'), /t\('policiesUi\.reinstall'\), tone: 'primary', startOnCancel: true/);
  assert.match(ui, /<Button autoFocus=\{startOnCancel\}[^>]*onClick=\{\(\) => onClose\(false\)\}/);
  assert.match(ui, /autoFocus=\{!pending\.requireText && !startOnCancel\}/);
  assert.match(read('components/assurance/ConfirmModal.tsx'), /testId="confirm-cancel" initialFocus=\{opts\?\.danger !== false\}/);
  const bad = [];
  for (const f of walk(src)) {
    const s = read(f);
    for (const m of s.matchAll(/\b(autoFocus|data-autofocus|initialFocus)\b/g)) {
      // The opening tag around the attribute: from its '<' to the first '>' that ends a line.
      const start = s.lastIndexOf('<', m.index);
      const open = s.slice(start, m.index + 400).split(/>\s*\n/)[0];
      if (/variant=(["'])danger\1|variant=\{['"]danger['"]\}|\bbg-danger\b/.test(open)) bad.push(`${f}:${s.slice(0, m.index).split('\n').length}`);
    }
  }
  assert.deepStrictEqual(bad, [], `destructive buttons with initial focus:\n${bad.join('\n')}`);
});

test('InfoHint opens on keyboard focus only after the user pressed Tab, not on focus moved by code', () => {
  const s = read('components/ui/InfoHint.tsx');
  assert.match(s, /data-infohint=""/);
  assert.match(s, /if \(e\.key === 'Tab'\) lastTabAt = Date\.now\(\)/);
  assert.match(s, /matches\(':focus-visible'\) && Date\.now\(\) - lastTabAt < TAB_FOCUS_MS\) show\(\)/);
});

test('the dialogs found without Escape or focus handling now use the shared Modal or ConfirmModal', () => {
  for (const f of ['components/streams/EventHubView.tsx', 'components/streams/KinesisView.tsx', 'components/streams/CloudWatchLogsView.tsx',
    'components/streams/CloudWatchHistory.tsx', 'components/settings/BenchmarkView.tsx', 'components/reports/data-table/ReportDataTable.tsx']) {
    const s = read(f);
    assert.match(s, /<Modal\b/, f);
    assert.ok(!/fixed inset-0/.test(s), `${f} still has its own overlay`);
  }
  const d = read('components/reports/ReportDeliveries.tsx');
  assert.match(d, /<Modal open onClose=\{onClose\} wide testId="delivery-history-dialog"/);
  assert.match(d, /testIds: \{ dialog: 'delivery-delete-dialog', ok: 'delivery-delete-confirm' \}/);
  assert.ok(!/setConfirmDelete/.test(d));
});

console.log(`${passed} passed`);
