#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Design language check. `npm run check:design`
 *
 * Searches the source for forbidden patterns. There are two sets:
 *  - SCOPE (scripts/check-design.scope.json): files that have been brought up to the design language. A single violation here is an error (exit code 1).
 *  - The rest of the app: violations are COUNTED per rule and reported (not an error); files move into the scope as their counts reach zero.
 * Justified exceptions are in scripts/check-design.allow.json ({ rule, file, reason }); every entry carries a reason.
 * Usage: node scripts/check-design.cjs [--json] [--verbose]
 */
const fs = require('node:fs');
const path = require('node:path');

const UI = path.resolve(__dirname, '..');
const SRC = path.join(UI, 'src');
const verbose = process.argv.includes('--verbose');
const asJson = process.argv.includes('--json');

const scope = JSON.parse(fs.readFileSync(path.join(__dirname, 'check-design.scope.json'), 'utf8')).files;
const allow = JSON.parse(fs.readFileSync(path.join(__dirname, 'check-design.allow.json'), 'utf8')).allow;
for (const a of allow) if (!a.reason || !a.rule || !a.file) { console.error('allow girişi rule, file ve reason ister:', JSON.stringify(a)); process.exit(2); }

const SHADOW_OK = /^shadow-(overlay|none)$/;
const RULES = {
  'backdrop-blur': { re: /(?<![\w-])backdrop-blur(?:-[\w[\].]+)?(?![\w-])/g },
  'animate-pulse': { re: /(?<![\w-])animate-(?:pulse|ping)(?![\w-])/g, skip: (f) => /components\/ui\/Skeleton\.tsx$/.test(f) },
  gradient: { re: /(?<![\w-])(?:bg-gradient-[\w-]+|bg-clip-text)(?![\w-])/g },
  'rounded-2xl': { re: /(?<![\w-])rounded-(?:2xl|3xl)(?![\w-])/g },
  'border-l-accent': { re: /(?<![\w-])border-l-(?:4|8)(?![\w-])/g },
  shadow: { re: /(?<![\w-])shadow-(?!overlay(?![\w-])|none(?![\w-]))[\w/[\].-]+/g },
  'text-tiny': { re: /(?<![\w-])text-\[(?:8|9|10|11)px\]/g },
  'hex-colour': { re: /(?<![\w&-])#[0-9a-fA-F]{3,8}\b(?![\w-])|(?<![\w-])rgba?\(/g },
  emoji: { re: /[\u{1F300}-\u{1FAFF}\u{2600}-\u{26FF}\u{2700}-\u{27BF}\u{1F000}-\u{1F2FF}\u{FE0F}]/gu },
};

function walk(dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (e.name === 'node_modules' || e.name.startsWith('.')) continue;
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.(tsx?|jsx?)$/.test(e.name)) out.push(p);
  }
  return out;
}

/** Tertiary ink (hint, axis) is not used in a data cell: a violation if the same line has number/value classes. */
function tertiaryData(line) {
  return /(?<![\w-])text-tertiary(?![\w-])/.test(line) && /(?<![\w-])(?:tabular-nums|font-mono|font-medium|text-2xl|text-xl)(?![\w-])/.test(line);
}

/** `border-l-2` is forbidden only as a colored decoration: if the same line has a color class. */
function borderL2(line) {
  return /(?<![\w-])border-l-2(?![\w-])/.test(line) && /(?<![\w-])border-(?:primary|success|warning|danger|info|destructive|(?:red|rose|amber|orange|yellow|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|pink)-\d+)/.test(line);
}

/** Panel inside Panel: a simple tag-stack scan. */
function nestedPanels(src) {
  const hits = [];
  const tag = /<(\/?)Panel(?=[\s>/])([^>]*?)(\/?)>/gs;
  let depth = 0;
  let m;
  while ((m = tag.exec(src))) {
    const closing = m[1] === '/';
    const self = m[3] === '/' || /\/\s*$/.test(m[2]);
    if (closing) depth = Math.max(0, depth - 1);
    else if (!self) { if (depth > 0) hits.push(src.slice(0, m.index).split('\n').length); depth += 1; }
  }
  return hits;
}

const allowed = (rule, rel) => allow.some((a) => a.rule === rule && (a.file === rel || (a.file.endsWith('/') && rel.startsWith(a.file))));
const inScope = (rel) => scope.some((s) => rel === s || (s.endsWith('/') && rel.startsWith(s)));

const counts = {}; // rule -> { scope, rest }
const problems = [];
for (const r of [...Object.keys(RULES), 'border-l-accent', 'tertiary-data', 'nested-panel']) counts[r] = { scope: 0, rest: 0 };
const perFile = {};

for (const file of walk(SRC)) {
  const rel = path.relative(UI, file).split(path.sep).join('/');
  const text = fs.readFileSync(file, 'utf8');
  const lines = text.split('\n');
  const found = [];
  for (const [rule, def] of Object.entries(RULES)) {
    if (def.skip && def.skip(rel)) continue;
    if (allowed(rule, rel)) continue;
    lines.forEach((line, i) => {
      if (/^\s*(\/\/|\*|\/\*)/.test(line) && rule !== 'emoji') return; // comment lines are not counted
      const m = line.match(def.re);
      if (m) m.forEach(() => found.push([rule, i + 1]));
    });
  }
  if (!allowed('border-l-accent', rel)) lines.forEach((line, i) => { if (borderL2(line)) found.push(['border-l-accent', i + 1]); });
  if (!allowed('tertiary-data', rel)) lines.forEach((line, i) => { if (tertiaryData(line)) found.push(['tertiary-data', i + 1]); });
  if (!allowed('nested-panel', rel) && /<Panel[\s>]/.test(text)) nestedPanels(text).forEach((ln) => found.push(['nested-panel', ln]));
  for (const [rule, ln] of found) {
    const bucket = inScope(rel) ? 'scope' : 'rest';
    counts[rule][bucket] += 1;
    if (bucket === 'scope') problems.push(`${rel}:${ln} ${rule}`);
    (perFile[rel] ||= {})[rule] = ((perFile[rel] || {})[rule] || 0) + 1;
  }
}

if (asJson) {
  console.log(JSON.stringify({ counts, problems }, null, 2));
} else {
  console.log('check:design — tasarım dili denetimi');
  console.log(`kapsam: ${scope.length} giriş; istisna: ${allow.length}\n`);
  console.log('kural'.padEnd(18) + 'kapsam'.padStart(8) + 'uygulamanın kalanı'.padStart(22));
  for (const [rule, c] of Object.entries(counts)) console.log(rule.padEnd(18) + String(c.scope).padStart(8) + String(c.rest).padStart(22));
  if (verbose) {
    console.log('\ndosya başına (kalan):');
    Object.entries(perFile).filter(([f]) => !inScope(f)).sort((a, b) => Object.values(b[1]).reduce((x, y) => x + y, 0) - Object.values(a[1]).reduce((x, y) => x + y, 0)).slice(0, 40)
      .forEach(([f, r]) => console.log(`  ${f}: ${JSON.stringify(r)}`));
  }
  if (problems.length) {
    console.log(`\nKAPSAMDA ${problems.length} ihlal:`);
    problems.slice(0, 80).forEach((p) => console.log('  ' + p));
  } else {
    console.log('\nkapsamdaki dosyalarda ihlal yok.');
  }
}
process.exit(problems.length ? 1 : 0);
