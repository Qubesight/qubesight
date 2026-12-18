// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Brand colours (2.0.140, owner decision: darken the logo in the light theme): in the LIGHT theme the wordmark's "Sight" and the cube mark use a darker indigo scale; the DARK theme keeps the
 * original brand tones. The wordmark colour must meet WCAG AA (4.5:1) against the light theme's page and surface backgrounds.
 * Reads the tokens from globals.css and the component source (browserless). Usage: node scripts/fix140-brand-contrast.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const css = fs.readFileSync(path.resolve(__dirname, '..', 'src/app/globals.css'), 'utf8');
const brand = fs.readFileSync(path.resolve(__dirname, '..', 'src/components/ui/Brand.tsx'), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const lum = (hex) => {
  const c = hex.replace('#', '').match(/../g).map((h) => parseInt(h, 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
};
const contrast = (a, b) => { const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };
// block of a selector (first rule that starts with it)
const block = (sel) => { const i = css.indexOf(`\n${sel} {`); assert.ok(i >= 0, sel); return css.slice(i, css.indexOf('\n}', i)); };
const tok = (blk, name) => (blk.match(new RegExp(`${name}:\\s*(#[0-9a-fA-F]{6})`)) || [])[1];

test('light theme wordmark colour passes WCAG AA on the light backgrounds', () => {
  const light = block(':root');
  const sight = tok(light, '--qs-wordmark-sight');
  assert.ok(sight, 'token missing');
  const bgs = [(light.match(/--background:\s*(#[0-9a-fA-F]{6})/) || [])[1], (light.match(/--surface:\s*(#[0-9a-fA-F]{6})/) || [])[1], '#ffffff'].filter(Boolean);
  assert.ok(bgs.length >= 2, 'light backgrounds not found');
  for (const bg of bgs) assert.ok(contrast(sight, bg) >= 4.5, `${sight} on ${bg} = ${contrast(sight, bg).toFixed(2)}`);
});

test('light theme is darker than the dark theme tones (mark gradients and wordmark)', () => {
  const light = block(':root'); const dark = block('.dark');
  for (const t of ['mark-top-a', 'mark-top-b', 'mark-left-a', 'mark-left-b', 'wordmark-sight']) {
    const n = t.startsWith('mark') ? `--qs-${t}` : '--qs-wordmark-sight';
    assert.ok(lum(tok(light, n)) < lum(tok(dark, n)), `${n}: light ${tok(light, n)} must be darker than dark ${tok(dark, n)}`);
  }
});

test('dark theme keeps the original brand tones', () => {
  const dark = block('.dark');
  assert.equal(tok(dark, '--qs-wordmark-sight').toLowerCase(), '#a5b4fc');
  assert.equal(tok(dark, '--qs-mark-top-a').toLowerCase(), '#a5b4fc');
  assert.equal(tok(dark, '--qs-mark-top-b').toLowerCase(), '#818cf8');
  assert.equal(tok(dark, '--qs-mark-left-a').toLowerCase(), '#6366f1');
  assert.equal(tok(dark, '--qs-mark-right-b').toLowerCase(), '#312e81');
});

test('Brand.tsx draws the mark and wordmark from the tokens (no theme-blind hard-coded pale colours)', () => {
  assert.ok(!/stopColor="#(a5b4fc|818cf8)"/i.test(brand), 'pale stop colours are still hard-coded');
  assert.match(brand, /var\(--qs-mark-top-a\)/);
  assert.match(brand, /var\(--qs-wordmark-sight\)/);
});

console.log(`${passed} tests passed`);
