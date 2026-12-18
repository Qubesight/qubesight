// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Contract test for Tailwind theme colors.
 *
 * Theme colors are CSS variables (globals.css: hex). Tailwind cannot derive opacity from a color defined as a variable, so without special handling classes with modifiers such as `bg-primary/70`,
 * `border-warning/40`, `text-muted/70` generate no CSS at all (background transparent, border stays light gray).
 * This test runs the real Tailwind compiler with tailwind.config.ts and verifies:
 *   - classes without modifiers (`bg-primary`) generate plain `var(--primary)` (existing CSS does not change);
 *   - classes with modifiers (`/70`, `/[0.08]`, with variants `hover:`/`dark:`) make the variable's color transparent via `color-mix()`;
 *   - every theme color + modifier combination used in code really generates CSS (a new use silently having no effect is prevented).
 * Usage: node scripts/tailwind-alpha-contract.test.cjs
 */
const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const UI = path.resolve(__dirname, '..');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-tw-'));
const run = (classes) => {
  const html = path.join(tmp, 'sample.html');
  const out = path.join(tmp, 'out.css');
  fs.writeFileSync(html, `<div class="${classes.join(' ')}"></div>`);
  fs.writeFileSync(path.join(tmp, 'in.css'), '@tailwind utilities;\n');
  execFileSync(process.execPath, [path.join(UI, 'node_modules', 'tailwindcss', 'lib', 'cli.js'), '-c', path.join(UI, 'tailwind.config.ts'), '--content', html, '-i', path.join(tmp, 'in.css'), '-o', out], { cwd: UI, stdio: 'pipe' });
  return fs.readFileSync(out, 'utf8');
};
const rule = (css, selector) => {
  const start = css.indexOf(selector);
  assert.ok(start >= 0, `${selector} için kural üretilmedi`);
  return css.slice(start, css.indexOf('}', start) + 1);
};

let passed = 0;
let failed = 0;
const test = (name, fn) => {
  try {
    fn();
    passed++;
    console.log(`PASS ${name}`);
  } catch (e) {
    failed++;
    console.log(`FAIL ${name}\n     ${String(e.message || e).split('\n')[0]}`);
    process.exitCode = 1;
  }
};

const sample = run(['bg-primary', 'bg-primary/10', 'border-border/60', 'text-muted/70', 'bg-primary/[0.12]', 'dark:bg-primary/[0.12]', 'hover:bg-primary/90', 'ring-primary/30', 'shadow-primary/20', 'divide-border/60', 'bg-surface-2/50', 'border-warning/30', 'bg-danger/10', 'text-success', 'from-primary/10']);

test('değiştiricisiz renk düz değişken olarak kalır (var(--primary), color-mix yok)', () => {
  const r = rule(sample, '.bg-primary {');
  assert.match(r, /background-color: var\(--primary\)/);
  assert.doesNotMatch(r, /color-mix/);
  assert.match(rule(sample, '.text-success {'), /color: var\(--success\)/);
});

test('değiştiricili sınıflar color-mix ile değişkenin rengini saydamlaştırır', () => {
  assert.match(rule(sample, '.bg-primary\\/10 {'), /background-color: color-mix\(in srgb, var\(--primary\) 10%, transparent\)/);
  assert.match(rule(sample, '.border-border\\/60 {'), /border-color: color-mix\(in srgb, var\(--border\) 60%, transparent\)/);
  assert.match(rule(sample, '.text-muted\\/70 {'), /color: color-mix\(in srgb, var\(--muted-foreground\) 70%, transparent\)/);
  assert.match(rule(sample, '.bg-surface-2\\/50 {'), /color-mix\(in srgb, var\(--surface-2\) 50%, transparent\)/);
  assert.match(rule(sample, '.border-warning\\/30 {'), /color-mix\(in srgb, var\(--warning\) 30%, transparent\)/);
});

test('keyfi değer (/[0.12]), varyantlar (hover:, dark:), halka/gölge/ayraç/gradyan renkleri de çalışır', () => {
  assert.match(rule(sample, '.bg-primary\\/\\[0\\.12\\] {'), /var\(--primary\) 12%/);
  assert.match(sample, /\.dark\\:bg-primary\\\/\\\[0\\\.12\\\]:is\(\.dark \*\)/);
  assert.match(sample, /\.hover\\:bg-primary\\\/90:hover/);
  assert.match(rule(sample, '.ring-primary\\/30 {'), /--tw-ring-color: color-mix\(in srgb, var\(--primary\) 30%, transparent\)/);
  assert.match(rule(sample, '.shadow-primary\\/20 {'), /--tw-shadow-color: color-mix\(in srgb, var\(--primary\) 20%, transparent\)/);
  assert.match(rule(sample, '.divide-border\\/60 > :not([hidden]) ~ :not([hidden]) {'), /color-mix\(in srgb, var\(--border\) 60%, transparent\)/);
  assert.match(rule(sample, '.from-primary\\/10 {'), /--tw-gradient-from: color-mix/);
});

test('kodda kullanılan her tema rengi + değiştirici birleşimi CSS üretir', () => {
  const used = new Set();
  const re = /(?:^|[\s"'`:])((?:[a-z-]+:)*(?:bg|text|border|ring|divide|from|to|via|shadow|outline|fill|stroke|accent|caret|decoration|placeholder)-(?:background|foreground|surface(?:-2)?|border|muted|primary|success|warning|danger|info)(?:-foreground)?\/(?:\[[0-9.%]+\]|[0-9]+))(?=[\s"'`)\]}])/g;
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) walk(full);
      else if (/\.(tsx|ts|jsx|js|mdx)$/.test(entry.name) && /[\\/]src[\\/](components|app|pages)[\\/]/.test(full)) {
        for (const m of fs.readFileSync(full, 'utf8').matchAll(re)) used.add(m[1]);
      }
    }
  };
  walk(path.join(UI, 'src'));
  assert.ok(used.size > 50, `kullanım taraması beklenenden az sınıf buldu (${used.size})`);
  const css = run([...used]);
  const esc = (c) => c.replace(/[:/\[\].%]/g, (ch) => `\\${ch}`);
  const missing = [...used].filter((c) => !css.includes(`.${esc(c)}`));
  assert.deepEqual(missing, [], `CSS üretmeyen sınıflar: ${missing.slice(0, 8).join(', ')}`);
});

fs.rmSync(tmp, { recursive: true, force: true });
console.log(`SUMMARY PASS=${passed} FAIL=${failed}`);
