// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* One date-time shape in the whole UI: "5 Dec 2026 14:05" / "5 Ara 2026 14:05" (lib/timezone.tsx formatShape, lib/format.ts helpers).
 * A browser-default toLocaleString / toLocaleDateString / toLocaleTimeString, a page-local Intl.DateTimeFormat or a raw formatZoned
 * call would bring back a second shape (and the browser's zone or language), so they are allowed only in the shared date modules and
 * in the few places listed below that build machine keys or input values, not display text.
 * Usage: node scripts/date-format.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const SRC = path.resolve(__dirname, '../src');
const SHARED = new Set(['lib/format.ts', 'lib/timezone.tsx', 'lib/zonedInput.ts']);
// file -> why a direct Intl.DateTimeFormat / formatZoned is needed there (machine values, never shown as a date to the user).
const ALLOW = {
  'components/assurance/audit/compliance/types.ts': 'zone validity check and YYYY-MM-DD day keys of a report period',
  'components/dashboards/shared.tsx': 'zoneDay: YYYY-MM-DD bucket key in the display zone (en-CA), compared with server day buckets',
};

function walk(dir) {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...walk(p));
    else if (/\.(ts|tsx)$/.test(e.name)) out.push(p);
  }
  return out;
}

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

const files = walk(SRC).map((f) => ({ rel: path.relative(SRC, f).split(path.sep).join('/'), src: fs.readFileSync(f, 'utf8') }));

test('no toLocaleString / toLocaleDateString / toLocaleTimeString outside the shared formatters', () => {
  const bad = [];
  for (const { rel, src } of files) {
    if (SHARED.has(rel)) continue;
    src.split('\n').forEach((line, i) => {
      if (/\.toLocale(String|DateString|TimeString)\(/.test(line)) bad.push(`${rel}:${i + 1}`);
    });
  }
  assert.deepEqual(bad, [], `use fmtNum/fmtDecimal for numbers and formatShape/fmtTime/fmtDate for dates:\n  ${bad.join('\n  ')}`);
});

test('no page-local Intl.DateTimeFormat or raw formatZoned outside the shared date modules and the allow list', () => {
  const bad = [];
  for (const { rel, src } of files) {
    if (SHARED.has(rel) || ALLOW[rel]) continue;
    src.split('\n').forEach((line, i) => {
      if (/new Intl\.DateTimeFormat\(|\bformatZoned\(/.test(line)) bad.push(`${rel}:${i + 1}`);
    });
  }
  assert.deepEqual(bad, [], `route display dates through formatShape (lib/timezone.tsx) or the lib/format.ts helpers:\n  ${bad.join('\n  ')}`);
});

test('allow-list entries still exist and still need the exception', () => {
  for (const rel of Object.keys(ALLOW)) {
    const f = files.find((x) => x.rel === rel);
    assert.ok(f, `${rel} no longer exists: drop it from ALLOW`);
    assert.match(f.src, /new Intl\.DateTimeFormat\(|\bformatZoned\(/, `${rel} no longer formats dates itself: drop it from ALLOW`);
  }
});

test('shared helpers use the one shape (formatShape), seconds only in the *Sec / event variants', () => {
  const fmt = fs.readFileSync(path.join(SRC, 'lib/format.ts'), 'utf8');
  for (const fn of ['fmtTime', 'fmtTimeSec', 'fmtDate', 'fmtDateTime', 'fmtDay', 'fmtShortTime', 'fmtClockOrDate']) {
    const body = new RegExp(`export function ${fn}\\([^]*?\\n}`).exec(fmt);
    assert.ok(body, `${fn} missing in lib/format.ts`);
    assert.match(body[0], /formatShape\(/, `${fn} must use formatShape`);
  }
  assert.match(/export function fmtTimeSec\([^]*?\n}/.exec(fmt)[0], /time: 'second'/);
  assert.doesNotMatch(/export function fmtTime\([^]*?\n}/.exec(fmt)[0], /second/, 'fmtTime is minute precision');
});

console.log(`\n${passed} passed${process.exitCode ? ', FAILED' : ''}`);
