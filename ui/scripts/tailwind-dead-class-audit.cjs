// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Scan for spacing/size classes that Tailwind does not generate (silently ineffective).
 *
 * Tailwind 3 only generates values on its scale (0.5, 1.5, 2.5, 3.5 exist; 4.5, 5.5 ... do not). If an off-scale value such as `px-4.5` is written in source,
 * the build does not fail and the class produces no CSS at all: e.g. card headers stay glued to the edge. The script compares the class names in the source with the compiled CSS and
 * lists spacing/size/position classes that have no counterpart.
 * Usage: node scripts/tailwind-dead-class-audit.cjs <compiled.css> [--fail]
 *   (compiled CSS: npx tailwindcss -c tailwind.config.ts -i src/app/globals.css -o <compiled.css>)
 */
const fs = require('node:fs');
const path = require('node:path');

const cssPath = process.argv[2];
if (!cssPath) { console.error('kullanım: node scripts/tailwind-dead-class-audit.cjs <derlenmiş.css> [--fail]'); process.exit(2); }
const css = fs.readFileSync(cssPath, 'utf8');
const SRC = path.resolve(__dirname, '..', 'src');
const PREFIX = '(?:-?(?:p|px|py|pt|pr|pb|pl|ps|pe|m|mx|my|mt|mr|mb|ml|ms|me|gap|gap-x|gap-y|space-x|space-y|w|h|size|min-w|min-h|max-w|max-h|top|left|right|bottom|inset|inset-x|inset-y|start|end|translate-x|translate-y|scroll-mt|scroll-mb|scroll-pt|scroll-pb|basis|indent|leading))';
const VALUE = '(?:\\d+(?:\\.\\d+)?|\\d+\\/\\d+|px)';
// A class is taken as a WHOLE whitespace-separated part: arbitrary variants such as `fit:[&>[data-testid=x]]:min-h-0`, `[@media(max-width:767px)]:h-1/2`
// (containing @ ( ) =) must not be matched from the middle and wrongly reported as "not generated".
const TOKEN = new RegExp(`^((?:\\S+:)?!?${PREFIX}-${VALUE})$`);
const trimTok = (t) => t.replace(/^(?:\$\{|['"`{])+/, '').replace(/['"`},;]+$/, '');

// CSS identifier escape as Tailwind writes it: punctuation gets a backslash, and a leading digit is written as a hex code point
// ("2xl:w-56" -> ".\32xl\:w-56"; a space ends the code point only when a hex digit follows).
const esc = (cls) => {
  const body = cls.replace(/([^a-zA-Z0-9_-])/g, '\\$1');
  const m = /^(\d)(.?)/.exec(body);
  if (!m) return body;
  return `\\3${m[1]}${/[0-9a-fA-F]/.test(m[2]) ? ' ' : ''}${body.slice(1)}`;
};
const files = [];
(function walk(d) {
  for (const e of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, e.name);
    if (e.isDirectory()) walk(p);
    else if (/\.(tsx|ts)$/.test(e.name) && !/\.test\./.test(e.name)) files.push(p);
  }
})(SRC);

const dead = new Map(); // class -> [file:line]
for (const f of files) {
  const lines = fs.readFileSync(f, 'utf8').split('\n');
  lines.forEach((line, i) => {
    // only text inside quotes/templates (class names)
    for (const lit of line.match(/(['"`])(?:\\.|(?!\1).)*\1/g) || []) {
      for (const raw of lit.slice(1, -1).split(/\s+/)) {
        const m = trimTok(raw).match(TOKEN);
        if (!m) continue;
        const cls = m[1];
        if (css.includes('.' + esc(cls))) continue;
        const where = `${path.relative(path.resolve(SRC, '..'), f)}:${i + 1}`;
        dead.set(cls, [...(dead.get(cls) || []), where]);
      }
    }
  });
}
const rows = [...dead.entries()].sort((a, b) => b[1].length - a[1].length);
for (const [cls, where] of rows) console.log(`${cls}\t${where.length}\t${where.slice(0, 6).join(', ')}${where.length > 6 ? ` +${where.length - 6}` : ''}`);
console.log(`\n${rows.length} üretilmeyen sınıf, ${rows.reduce((n, r) => n + r[1].length, 0)} kullanım (${files.length} dosya tarandı).`);
if (process.argv.includes('--fail') && rows.length) process.exit(1);
