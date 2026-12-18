#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// InfoHint placement logic (pure function) and the subtitle truncation rule: does not cover the icon, does not overflow the viewport, a long subtitle moves into the InfoHint.
const ts = require('typescript');
const fs = require('fs');
const os = require('os');
const path = require('path');
const assert = require('assert');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ih-'));
const load = (rel) => {
  const out = path.join(tmp, path.basename(rel).replace(/\.ts$/, '.js'));
  fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(path.join(__dirname, '..', 'src', rel), 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText);
  return require(out);
};
const { computePlacement } = load('lib/popoverPlacement.ts');
const { splitSubtitle, SUBTITLE_MAX } = load('lib/subtitle.ts');
let pass = 0;
const test = (name, fn) => {
  try {
    fn();
    pass++;
    console.log('PASS ' + name);
  } catch (e) {
    console.error('FAIL ' + name + ': ' + e.message);
    process.exitCode = 1;
  }
};
const vp = { w: 1440, h: 900 };
const pop = { w: 320, h: 100 };
const overlaps = (a, p) => !(p.left >= a.right || p.left + pop.w <= a.left || p.top >= a.bottom || p.top + pop.h <= a.top);
const inView = (p) => p.left >= 8 && p.top >= 8 && p.left + pop.w <= vp.w - 8 && p.top + pop.h <= vp.h - 8;

test('auto: opens below the icon when there is room', () => {
  const a = { top: 100, bottom: 120, left: 500, right: 520 };
  const r = computePlacement(a, pop, vp, 'auto');
  assert.strictEqual(r.side, 'bottom');
  assert(!overlaps(a, r) && inView(r));
});
test('flips above when there is no room below', () => {
  const a = { top: 850, bottom: 870, left: 500, right: 520 };
  const r = computePlacement(a, pop, vp, 'auto');
  assert.strictEqual(r.side, 'top');
  assert(!overlaps(a, r) && inView(r));
});
test('Field preference "top" flips below near the top edge (never off-screen)', () => {
  const a = { top: 10, bottom: 30, left: 500, right: 520 };
  const r = computePlacement(a, pop, vp, 'top');
  assert.strictEqual(r.side, 'bottom');
  assert(inView(r));
});
test('shifts left at the right screen edge and stays inside the viewport', () => {
  const a = { top: 300, bottom: 320, left: 1410, right: 1430 };
  const r = computePlacement(a, pop, vp, 'auto');
  assert(inView(r) && !overlaps(a, r));
});
test('shifts right at the left screen edge', () => {
  const a = { top: 300, bottom: 320, left: 2, right: 22 };
  const r = computePlacement(a, pop, vp, 'bottom');
  assert(inView(r));
});
test('end side flips to start at the right edge', () => {
  const a = { top: 300, bottom: 320, left: 1300, right: 1320 };
  const r = computePlacement(a, pop, vp, 'end');
  assert.strictEqual(r.side, 'start');
  assert(inView(r) && !overlaps(a, r));
});
test('subtitle: short text unchanged, no hint', () => {
  const r = splitSubtitle('Short subtitle');
  assert.strictEqual(r.line, 'Short subtitle');
  assert.strictEqual(r.hint, undefined);
});
test('subtitle: long text is cut at a word to <= 90 chars and the full text moves to the hint', () => {
  const long = 'Which tables are sensitive is decided by name rules, server scans and log discovery; a manual label always wins over every automatic decision.';
  const r = splitSubtitle(long);
  assert(r.line.length <= SUBTITLE_MAX && r.line.endsWith('…'));
  assert.strictEqual(r.hint, long);
});
test('subtitle: an explicit info wins over the auto hint; non-string subtitles pass through', () => {
  assert.strictEqual(splitSubtitle('x'.repeat(120), 'INFO').hint, 'INFO');
  const node = { $$typeof: 1 };
  assert.strictEqual(splitSubtitle(node).line, node);
});
console.log(`${pass} geçti`);
