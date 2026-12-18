#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Pre-sign test fixes (FC2/FA7 stale Decision Center rows, dashboard edit-mode focus, report-alert row menu at 1280, footer label variant).
// Static contract tests; the real behaviour (skeleton order, activeElement, elementFromPoint, one-line footer) was checked in a headless browser.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const read = (p) => fs.readFileSync(path.resolve(__dirname, '..', p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
const load = (rel) => {
  const out = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
  return m.exports;
};

test('Decision Center: the stored briefing never paints while the live checklist is awaited; a skeleton stands in', () => {
  const dc = read('src/components/decisions/DecisionCenter.tsx');
  assert.match(dc, /live\.loading \? \{ items: \[\], stamp: '', live: false \} : resolveChecklist\(live, b\)/);
  assert.match(dc, /rows=\{counts\.pending\.length \+ \(live\.loading \? 1 : 0\)\}/);
  assert.ok(dc.includes('data-testid="decisions-updating"') && dc.includes("t('decisions.updating')"), 'visible "updating" mark');
  assert.ok(dc.includes("counts.approx ? '≥ ' : ''"), 'header total is a lower bound while something is missing');
  assert.ok(dc.includes('data-unknown="1"') && dc.includes("t('decisions.unknown')"), 'unknown row shows a dash with an explanation');
});

test('useDecisionCounts: no item / stale / failed read keep the row as unknown and never feed the total', () => {
  const hook = read('src/lib/useDecisionCounts.ts');
  assert.ok(hook.includes('!x || r.data?.stale || x.stale || x.state === \'unavailable\'') && hook.includes('unknownRow(src)'));
  assert.ok(hook.includes('if (err) row = unknownRow(src)'), 'a failed read drops the old number, keeps the row');
  assert.ok(hook.includes('x.unknown ? 0 : x.count') && hook.includes('const approx = pending.length > 0 || items.some((x) => x.unknown)'));
  assert.ok(!hook.includes('err && p[src] !== undefined ? p'), 'the old number is not kept as if current');
  assert.ok(read('src/components/assistant/aiHubShared.ts').includes('stale?: boolean'));
  for (const l of ['tr', 'en']) { const d = read(`src/i18n/dictionaries/decisions.${l}.ts`); assert.ok(d.includes('unknown:') && d.includes('updating:'), l); }
  assert.match(read('src/i18n/dictionaries/decisions.tr.ts'), /updating: "güncelleniyor"/);
});

test('mergeDecisionRows keeps an unknown source as a row with count 0', () => {
  const { mergeDecisionRows } = load('src/lib/decisionRows.ts');
  const rows = mergeDecisionRows([
    { source: 'masking', count: 0, link: '/decisions?source=masking', unknown: true },
    { source: 'tickets', count: 0, link: '/assurance/tickets' },
    { source: 'open_alerts', count: 2, link: '/assurance/alerts' },
  ], []);
  assert.deepEqual(rows.map((r) => [r.source, r.count, !!r.unknown]), [['open_alerts', 2, false], ['masking', 0, true]]);
});

test('dashboard edit mode: focus to the toolbar on entry, back to Customize on Cancel/Save/Escape; Escape yields to the picker and dialogs', () => {
  const lay = read('src/components/dashboards/useDashLayout.ts');
  assert.ok(lay.includes('useEditFocus(editing, cancel)'));
  assert.ok(lay.includes('[data-testid="home-layout-bar"] [data-testid="home-layout-add"]') && lay.includes('[data-customize]'));
  assert.ok(lay.includes("e.key !== 'Escape' || e.defaultPrevented") && lay.includes('home-layout-picker') && lay.includes('aria-modal="true"'));
  assert.ok(lay.includes('!a || a === document.body'), 'focus is only taken back when it was lost');
  const btn = read('src/components/dashboards/CustomizeButton.tsx');
  assert.equal((btn.match(/data-customize=""/g) || []).length, 2, 'icon and worded button');
  assert.ok(read('src/components/dashboards/ActivityGrid.tsx').includes("[data-testid=\"home-layout-add\"]')?.focus()"), 'closing the picker with Escape returns to the Add button');
});

test('report alerts table fits 1280 px: the actions column is not pushed out of the scroll box', () => {
  const t = read('src/components/assurance/alerts/ReportAlertsTab.tsx');
  assert.ok(t.includes('flex w-0 min-w-full flex-wrap gap-1'), 'badges never widen the name column');
  assert.ok(!/min-w-\[(200|130|150)px\]/.test(t) && !t.includes('max-w-[260px]'), 'column minimums trimmed');
  assert.ok(!t.includes('className="whitespace-nowrap" title={a.time_zone'), 'next-run date may wrap');
  assert.ok(read('src/components/ui/RowActions.tsx').includes('separatorBefore'), 'separatorBefore kept');
});

console.log(`${passed} tests passed`);
