// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Every result header a report can return must have a TR and EN column label (2.0.140, item 23).
 * Headers are collected from the server code: qubesightColumnLabels (row reports), the summary reports, the session report, the count mode.
 * A header counts as labelled when the UI (toCleanColumnKey -> reportsUi.inline.col.<key>.label) finds a text in BOTH languages.
 * Usage: node scripts/report-column-labels.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const api = path.resolve(root, '../cmd/control-plane/internal/api');
const read = (p) => fs.readFileSync(path.isAbsolute(p) ? p : path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

function loadDict(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  return m.exports.default;
}
const dict = (lang) => loadDict(`src/i18n/dictionaries/reportsUi.${lang}.ts`).reportsUi.inline.col;

// --- the UI's own key resolution (InlineCreateReport.tsx), rebuilt from its source ---
const icr = read('src/components/reports/InlineCreateReport.tsx');
function objectBody(name) {
  const m = icr.match(new RegExp(`${name}[^=]*= \\{([\\s\\S]*?)\\n\\};`));
  assert.ok(m, `${name} not found`);
  return m[1];
}
const pairs = (body) => [...body.matchAll(/^\s*(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)"|([A-Za-z_][A-Za-z0-9_]*)):\s*(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)")/gm)]
  .map((m) => [(m[1] ?? m[2] ?? m[3]).replace(/\\'/g, "'"), (m[4] ?? m[5]).replace(/\\'/g, "'")]);
const KEY_TO_LABEL = Object.fromEntries(pairs(objectBody('KEY_TO_LABEL_MAP')));
const LABEL_TO_KEY = Object.fromEntries(pairs(objectBody('LABEL_TO_KEY_MAP')));
for (const [k, l] of Object.entries(KEY_TO_LABEL)) { LABEL_TO_KEY[l] = k; LABEL_TO_KEY[l.toLowerCase()] = k; }
for (const m of icr.matchAll(/\{ key: "([a-z_0-9]+)", label: "([^"]+)"/g)) { LABEL_TO_KEY[m[2]] = m[1]; LABEL_TO_KEY[m[2].toLowerCase()] = m[1]; LABEL_TO_KEY[m[1]] = m[1]; }
const canonical = new Set(Object.keys(KEY_TO_LABEL));
function cleanKey(col) {
  const trimmed = col.trim(); const lower = trimmed.toLowerCase();
  if (LABEL_TO_KEY[trimmed]) return LABEL_TO_KEY[trimmed];
  if (LABEL_TO_KEY[lower]) return LABEL_TO_KEY[lower];
  if (canonical.has(trimmed)) return trimmed;
  if (canonical.has(lower)) return lower;
  const cleaned = lower.replace(/[\s\-_()]+/g, '_').replace(/^_+|_+$/g, '');
  if (LABEL_TO_KEY[cleaned]) return LABEL_TO_KEY[cleaned];
  return cleaned;
}

// --- headers the server can return ---
function goStrings(src, re) { const out = []; for (const m of src.matchAll(re)) for (const s of m[1].matchAll(/"((?:[^"\\]|\\.)*)"/g)) out.push(s[1]); return out; }
function headers() {
  const set = new Map(); // header -> where from
  const add = (h, from) => { if (h && !set.has(h)) set.set(h, from); };
  const g = read(path.join(api, 'guardium_reports.go'));
  const lab = g.match(/var qubesightColumnLabels = map\[string\]string\{([\s\S]*?)\n\}/)[1];
  for (const m of lab.matchAll(/"[a-z_0-9]+":\s*"([^"]+)"/g)) add(m[1], 'qubesightColumnLabels');
  const sum = read(path.join(api, 'guardium_report_summary.go'));
  for (const h of goStrings(sum, /columns: \[\]string\{([\s\S]*?)\},\n/g)) add(h, 'summary report');
  const ses = read(path.join(api, 'report_sessions.go'));
  for (const h of goStrings(ses, /var sessionsHeaders = \[\]string\{([\s\S]*?)\}/g)) add(h, 'session report');
  const agg = read(path.join(api, 'report_aggregate.go'));
  for (const h of goStrings(agg, /columns := \[\]string\{([\s\S]*?)\}/g)) add(h, 'count mode');
  return set;
}

test('L1: server headers were found (guards the extraction itself)', () => {
  const h = headers();
  assert.ok(h.size > 80, `only ${h.size} headers found`);
  for (const must of ['Session ID', 'Successful Logins', 'Duration', 'State']) assert.ok(h.has(must), `${must} missing from the extraction`);
});

test('L2: every result header has a TR and an EN label', () => {
  const tr = dict('tr'), en = dict('en');
  const missing = [];
  for (const [h, from] of headers()) {
    const k = cleanKey(h);
    for (const [lang, d] of [['TR', tr], ['EN', en]]) {
      const label = d[k] && d[k].label;
      if (!label || !String(label).trim()) missing.push(`${lang} "${h}" (${from}) -> key "${k}"`);
    }
  }
  assert.equal(missing.length, 0, `unlabelled result headers:\n  ${missing.join('\n  ')}`);
});

console.log(`${passed} passed`);
