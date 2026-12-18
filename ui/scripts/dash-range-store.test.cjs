#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Dashboards: the chosen time range (preset or custom from/to) is kept for the browser session and restored after a visit to another tab; a stored value that is no longer valid falls back to the default.
'use strict';
const fs = require('fs');
const path = require('path');
const assert = require('assert');
const ts = require('typescript');

const src = path.resolve(__dirname, '..', 'src');
require.extensions['.ts'] = (m, file) => {
  m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file);
};
const S = require(path.join(src, 'lib/dashRangeStore.ts'));
const mem = () => { const m = new Map(); return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v) }; };
const NOW = Date.UTC(2026, 11, 17, 12, 0, 0);
const D = (y, mo, d) => Date.UTC(y, mo - 1, d);

// Summary tab: a custom range survives, open end stays open.
{
  const st = mem();
  S.saveSummaryRange({ range: 'custom', from: D(2024, 12, 1), to: D(2026, 12, 10) }, st);
  assert.deepStrictEqual(S.loadSummaryRange(NOW, st), { range: 'custom', from: D(2024, 12, 1), to: D(2026, 12, 10) });
  S.saveSummaryRange({ range: 'custom', from: D(2026, 12, 1), to: null }, st);
  assert.deepStrictEqual(S.loadSummaryRange(NOW, st), { range: 'custom', from: D(2026, 12, 1), to: null });
  S.saveSummaryRange({ range: '7d', from: null, to: null }, st);
  assert.deepStrictEqual(S.loadSummaryRange(NOW, st), { range: '7d', from: null, to: null });
}
// Nothing stored, damaged, unknown or invalid values: the default (null).
{
  const st = mem();
  assert.strictEqual(S.loadSummaryRange(NOW, st), null);
  for (const raw of ['x', '{}', '{"range":"2y"}', '{"range":"custom"}', '{"range":"custom","from":"a"}',
    JSON.stringify({ range: 'custom', from: NOW + 1000, to: null }), // start in the future
    JSON.stringify({ range: 'custom', from: D(2026, 12, 5), to: D(2026, 12, 1) }), // end before the start
    JSON.stringify({ range: 'custom', from: D(2026, 12, 5), to: 'x' })]) {
    st.setItem('qs.dash.summaryRange.v1', raw);
    assert.strictEqual(S.loadSummaryRange(NOW, st), null, raw);
  }
  assert.strictEqual(S.loadSummaryRange(NOW, null), null); // no storage at all
  assert.doesNotThrow(() => S.saveSummaryRange({ range: '24h', from: null, to: null }, { getItem() { throw new Error('blocked'); }, setItem() { throw new Error('blocked'); } }));
  assert.strictEqual(S.loadSummaryRange(NOW, { getItem() { throw new Error('blocked'); }, setItem() {} }), null);
}
// The other tabs.
{
  const st = mem();
  assert.strictEqual(S.loadTabsRange(st), null);
  S.saveTabsRange({ win: '168', from: '', to: '' }, st);
  assert.deepStrictEqual(S.loadTabsRange(st), { win: '168', from: '', to: '' });
  S.saveTabsRange({ win: 'custom', from: '2024-12-01T08:00', to: '2026-12-10T08:00' }, st);
  assert.deepStrictEqual(S.loadTabsRange(st), { win: 'custom', from: '2024-12-01T08:00', to: '2026-12-10T08:00' });
  S.saveTabsRange({ win: 'custom', from: '2026-12-01T08:00', to: '' }, st);
  assert.deepStrictEqual(S.loadTabsRange(st), { win: 'custom', from: '2026-12-01T08:00', to: '' });
  for (const v of [{ win: 'custom', from: '', to: '' }, { win: 'custom', from: 'nope', to: '' }, { win: 'custom', from: '2026-12-05T00:00', to: '2026-12-01T00:00' }, { win: '99', from: '', to: '' }]) {
    S.saveTabsRange(v, st);
    assert.strictEqual(S.loadTabsRange(st), null, JSON.stringify(v));
  }
}
// Static guards: the Activity tab restores before its first read and saves in both change paths; the tabs' hook saves in its setters (never in an effect).
{
  const a = fs.readFileSync(path.join(src, 'components/dashboards/ActivitySummary.tsx'), 'utf8');
  assert.ok(/loadSummaryRange\(\)[\s\S]{0,900}fetchData\(kept\.range, true\)/.test(a), 'restore before the first read');
  assert.strictEqual((a.match(/saveSummaryRange\(/g) || []).length, 2);
  const sh = fs.readFileSync(path.join(src, 'components/dashboards/shared.tsx'), 'utf8');
  assert.ok(/loadTabsRange\(\)/.test(sh) && (sh.match(/saveTabsRange\(cur\.current\)/g) || []).length === 3);
}
console.log('dash-range-store: ok');
