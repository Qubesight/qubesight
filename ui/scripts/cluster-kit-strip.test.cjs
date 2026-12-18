// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Cluster screen (2.0.140, lab round 8 F5 + the dash observation): the rejoin-kit strip is one row from 1280 px up (text truncated with the full sentence in the
 * title, the revoke button always visible, wrapping allowed below), and a node whose version read failed in a refresh keeps its last known version
 * instead of a dash; the first read shows a skeleton.
 * Usage: node scripts/cluster-kit-strip.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const src = read('src/components/assurance/continuity/ClusterNodesPanel.tsx');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

test('kit strip: a flex row that does not wrap from 1280 px (xl), the text truncates with a title, the button never shrinks', () => {
  assert.ok(/testId="cluster-kit-live" className="[^"]*\bflex\b[^"]*\bxl:flex-nowrap\b/.test(src), 'strip is not a no-wrap flex row at xl');
  assert.ok(src.includes('xl:truncate" title={kitText}'), 'text is not truncated with a title');
  assert.ok(/<span className="shrink-0">\s*<Btn variant="danger" size="sm"/.test(src), 'revoke button can shrink');
});

test('kit strip texts stay short in both languages', () => {
  for (const f of ['assurance.tr.ts', 'assurance.en.ts']) {
    const d = read(`src/i18n/dictionaries/${f}`);
    const live = /kitLive: '([^']*)'/.exec(d)[1];
    assert.ok(live.length <= 75, `${f}: kitLive ${live.length} chars`);
  }
});

test('version cell: last known version instead of "—", skeleton while the first read runs', () => {
  assert.ok(src.includes('lastVersions = useRef<Record<string, Record<string, string>>>({})'), 'no last-known store');
  assert.ok(src.includes('data-state="stale"'), 'no stale state');
  assert.ok(/data-state="loading" role="status"[^>]*><Skeleton /.test(src), 'no skeleton while loading');
  for (const f of ['assurance.tr.ts', 'assurance.en.ts']) assert.ok(/versionLastKnown: '/.test(read(`src/i18n/dictionaries/${f}`)), `${f}: versionLastKnown`);
});

console.log(`\n${passed}/3 passed`);
