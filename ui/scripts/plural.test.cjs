// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* English singular/plural (src/i18n/plural.ts): "{n} rows" reads "1 row" when n is 1.
 *  - the rule itself (numbers, TR untouched, verbs untouched, "1.000" is not one);
 *  - every EN dictionary text that puts a placeholder in front of a word ending in "s" either knows the word as a plural noun or lists it
 *    here as a non-noun (verb, unit, name), so a new "{n} widgets" text cannot ship as "1 widgets".
 * Usage: node scripts/plural.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

const src = path.resolve(__dirname, '..', 'src');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-plural-'));
(function transpile(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) transpile(p);
    else if (/\.tsx?$/.test(e.name) && !/index\.tsx$/.test(e.name)) {
      const out = path.join(tmp, path.relative(path.join(src, 'i18n'), p).replace(/\.tsx?$/, '.js'));
      fs.mkdirSync(path.dirname(out), { recursive: true });
      fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(p, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
    }
  }
})(path.join(src, 'i18n'));
const en = require(path.join(tmp, 'en.js')).default;
const plural = require(path.join(tmp, 'plural.js'));
fs.rmSync(tmp, { recursive: true, force: true });

// Words ending in "s" after a placeholder that are not plural nouns: verbs, units and words that are singular already.
const NOT_NOUNS = new Set(['s', 'ms', 'differs', 'expires', 'does', 'exists', 'stays', 'yours', 'series', 'leaves', 'matches', 'is', 'was', 'has', 'this',
  'its', 'as', 'yes', 'always', 'less', 'status', 'access', 'process', 'address', 'analysis', 'plus', 'minus', 'us', 'across', 'unless',
  'gives', 'shows', 'needs', 'means', 'uses', 'keeps', 'takes', 'goes', 'makes', 'sends', 'reads', 'writes', 'returns', 'contains',
  'requires', 'remains', 'becomes', 'starts', 'ends', 'applies', 'happens', 'works', 'fails', 'passes', 'misses', 'reaches', 'sees', 'says',
  'gets', 'sets', 'puts', 'lets', 'tells', 'asks', 'opens', 'closes', 'turns', 'moves', 'waits', 'follows', 'belongs', 'holds',
  'falls', 'stops', 'comes', 'lacks']);

test('rule: EN singular for exactly 1, plural otherwise; TR untouched', () => {
  const { pluralizeTemplate } = plural;
  assert.equal(pluralizeTemplate('en', '{n} rows', { n: 1 }), '{n} row');
  assert.equal(pluralizeTemplate('en', '{n} rows', { n: '1' }), '{n} row');
  assert.equal(pluralizeTemplate('en', '{n} rows', { n: 2 }), '{n} rows');
  assert.equal(pluralizeTemplate('en', '{n} rows', { n: '1,000' }), '{n} rows');
  assert.equal(pluralizeTemplate('en', '{n} queries in {d} days', { n: 1, d: 1 }), '{n} query in {d} day');
  assert.equal(pluralizeTemplate('en', '{n} People', { n: 1 }), '{n} Person');
  assert.equal(pluralizeTemplate('en', '{id} stays shown', { id: 1 }), '{id} stays shown', 'verbs never change');
  assert.equal(pluralizeTemplate('tr', '{n} satır', { n: 1 }), '{n} satır');
  assert.equal(plural.isOne('1.000'), false, 'TR thousands text is not one');
});

test('modifiers before the noun and the verb after it follow the count', () => {
  const { pluralizeTemplate: p } = plural;
  assert.equal(p('en', '{n} events in total, {g} distinct activities', { n: 1, g: 1 }), '{n} event in total, {g} distinct activity');
  assert.equal(p('en', '{n} items need attention:', { n: 1 }), '{n} item needs attention:');
  assert.equal(p('en', 'but {n} enabled alert rules have email recipients', { n: 1 }), 'but {n} enabled alert rule has email recipients');
  assert.equal(p('en', '{n} more decisions are not listed here', { n: 1 }), '{n} more decision is not listed here');
  assert.equal(p('en', '{n} of the rows', { n: 1 }), '{n} of the rows', 'a preposition ends the noun phrase');
  assert.equal(p('en', '{n} enabled alert rules have', { n: 3 }), '{n} enabled alert rules have');
});

test('no "(s)" pseudo-plural in the EN dictionaries (the count picks the form)', () => {
  const bad = [];
  (function walk(o, p) {
    for (const [k, v] of Object.entries(o)) {
      const key = p ? `${p}.${k}` : k;
      if (v && typeof v === 'object') walk(v, key);
      else if (typeof v === 'string' && /[A-Za-z]\((s|es|ies)\)/.test(v)) bad.push(`${key}: ${v}`);
    }
  })(en, '');
  assert.deepEqual(bad, []);
});

test('no "(ler)/(lar)" pseudo-plural in the TR dictionaries', () => {
  const dir = path.join(src, 'i18n', 'dictionaries');
  const bad = [];
  for (const f of fs.readdirSync(dir).filter((x) => x.endsWith('.tr.ts'))) {
    fs.readFileSync(path.join(dir, f), 'utf8').split('\n').forEach((l, i) => {
      if (!/^\s*\/\//.test(l) && /[a-zçğıöşü]\((ler|lar)\)/i.test(l)) bad.push(`${f}:${i + 1}`);
    });
  }
  assert.deepEqual(bad, []);
});

test('tickets count: "1 ticket" / "2 tickets"', () => {
  const tpl = en.personTickets.count;
  const fill = (n) => plural.pluralizeTemplate('en', tpl, { n }).replace('{n}', String(n));
  assert.equal(fill(1), '1 ticket');
  assert.equal(fill(2), '2 tickets');
});

test('every "{x} <word>s" in the EN dictionary uses a known plural noun or a listed non-noun', () => {
  const unknown = new Map();
  (function walk(o, p) {
    for (const [k, v] of Object.entries(o)) {
      const key = p ? `${p}.${k}` : k;
      if (v && typeof v === 'object') walk(v, key);
      else if (typeof v === 'string') {
        for (const m of v.matchAll(/\{\w+\}\s+([A-Za-z]+)\b/g)) {
          const w = m[1];
          const lower = w.toLowerCase();
          if (!/s$/.test(lower) || NOT_NOUNS.has(lower) || /(ss|us|is)$/.test(lower)) continue;
          if (plural.singularEn(w) === null && !unknown.has(lower)) unknown.set(lower, key);
        }
      }
    }
  })(en, '');
  assert.deepEqual([...unknown].map(([w, k]) => `${w} (${k})`), [], 'add the noun to src/i18n/plural.ts (or to NOT_NOUNS here if it is not a noun)');
});

// "{n} <noun> are/were/have ...": the noun becomes singular for n = 1 but the verb does not, so these texts need a `<key>One` sibling
// ("1 hit ... is"). A text listed here losing its One form, or a new such {n} text without one, fails.
test('{n} texts with a plural verb after the noun have a One form', () => {
  const VERB = /^(are|were|have|they)$/i;
  // n is never 1 here: a cluster window adds at least two servers.
  const NEVER_ONE = new Set(['assurance.continuity.nodes.wizardNeed']);
  const missing = [];
  (function walk(o, p) {
    for (const [k, v] of Object.entries(o)) {
      const key = p ? `${p}.${k}` : k;
      if (v && typeof v === 'object') walk(v, key);
      else if (typeof v === 'string' && !k.endsWith('One')) {
        for (const m of v.matchAll(/\{n\}\s+([A-Za-z]+)\b([^.;:!?]*)/g)) {
          // "{p}/{n} tables have": the verb follows the count in front of the slash.
          if (!plural.singularEn(m[1]) || v[m.index - 1] === '/' || NEVER_ONE.has(key)) continue;
          const next = m[2].trim().split(/[\s,()]+/).slice(0, 5);
          // "{n} findings, {e} failed": a verb after another placeholder belongs to that one.
          const cut = next.findIndex((w) => /^\{\w+\}$/.test(w));
          const words = cut < 0 ? next : next.slice(0, cut);
          if (words.some((w) => VERB.test(w)) && typeof o[`${k}One`] !== 'string') missing.push(key);
        }
      }
    }
  })(en, '');
  assert.deepEqual(missing, [], 'add a <key>One text (EN singular verb; TR same text) for these keys');
});

test('known nouns map to a different, non-empty singular', () => {
  for (const w of plural.knownPluralNouns()) {
    const one = plural.singularEn(w);
    assert.ok(one && one !== w, w);
  }
});

console.log(`\n${passed} passed${process.exitCode ? ', FAILED' : ''}`);
