#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// i18n key check: verifies that the t('...') keys in code exist in both the TR and EN dictionaries
// and that the two dictionaries have equal key sets.
// Usage: node scripts/i18n-keys.cjs [--fail]
const ts = require('typescript');
const fs = require('fs');
const os = require('os');
const path = require('path');

const src = path.resolve(__dirname, '..', 'src');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-i18n-'));
function transpileDir(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) transpileDir(p);
    else if (/\.tsx?$/.test(e.name) && !/index\.tsx$/.test(e.name)) {
      const rel = path.relative(path.join(src, 'i18n'), p).replace(/\.tsx?$/, '.js');
      const out = path.join(tmp, rel);
      fs.mkdirSync(path.dirname(out), { recursive: true });
      fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(p, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
    }
  }
}
transpileDir(path.join(src, 'i18n'));
const tr = require(path.join(tmp, 'tr.js')).default;
const en = require(path.join(tmp, 'en.js')).default;
function flatten(o, prefix = '', out = new Set()) {
  for (const [k, v] of Object.entries(o)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === 'object') flatten(v, key, out); else out.add(key);
  }
  return out;
}
const trKeys = flatten(tr), enKeys = flatten(en);
const used = new Map();
(function walk(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) { if (e.name !== 'dictionaries') walk(p); continue; }
    if (!/\.tsx?$/.test(e.name)) continue;
    const text = fs.readFileSync(p, 'utf8');
    for (const m of text.matchAll(/\b(?:t|translate)\(\s*(['"])([A-Za-z][\w]*(?:\.[\w$-]+)+)\1/g)) {
      if (!used.has(m[2])) used.set(m[2], path.relative(src, p));
    }
  }
})(src);
const missingTr = [...used].filter(([k]) => !trKeys.has(k));
const missingEn = [...used].filter(([k]) => !enKeys.has(k));
const onlyTr = [...trKeys].filter(k => !enKeys.has(k));
const onlyEn = [...enKeys].filter(k => !trKeys.has(k));
console.log(`Kodda kullanılan anahtar: ${used.size}; TR: ${trKeys.size}; EN: ${enKeys.size}`);
if (missingTr.length) console.log('\nTR sözlükte YOK:\n' + missingTr.slice(0, 80).map(([k, f]) => `  ${k}  (${f})`).join('\n'));
if (missingEn.length) console.log('\nEN sözlükte YOK:\n' + missingEn.slice(0, 80).map(([k, f]) => `  ${k}  (${f})`).join('\n'));
if (onlyTr.length) console.log('\nYalnız TR\'de var:\n' + onlyTr.slice(0, 40).map(k => '  ' + k).join('\n'));
if (onlyEn.length) console.log('\nYalnız EN\'de var:\n' + onlyEn.slice(0, 40).map(k => '  ' + k).join('\n'));
// Keys built from a template (t(`...${x}`)) are invisible to the scan above: their known value sets are checked here (if one is missing, the raw
// key shows on screen, e.g. a pre-check column showing "assurance.continuity.nodes.pf_ok").
const dynamicKeys = [
  ...['pass', 'warn', 'fail', 'none'].map((v) => `assurance.continuity.nodes.pf_${v}`),
  ...['init', 'join', 'detach', 'update'].map((v) => `assurance.continuity.nodes.job_${v}`),
  ...['running', 'succeeded', 'failed', 'interrupted'].map((v) => `assurance.continuity.nodes.jobState_${v}`),
  ...['full', 'witness'].map((v) => `assurance.continuity.nodes.role_${v}`),
  // Singular unit keys (<unit>One): reportAlert.ts builds them as t(`reportAlert.win.${unit}One`) / sched.${unit}One.
  ...['evidenced', 'no_events', 'review', 'not_evidenced', 'excluded'].flatMap((v) => [`compliance.status.${v}`, `compliance.statusShort.${v}`]),
  ...['minutes', 'hours', 'days'].map((u) => `reportAlert.win.${u}One`),
  ...['minutes', 'hours'].map((u) => `reportAlert.sched.${u}One`),
];
const missingDynamic = dynamicKeys.filter((k) => !trKeys.has(k) || !enKeys.has(k));
if (missingDynamic.length) console.log('\nŞablon anahtarı eksik:\n' + missingDynamic.map((k) => '  ' + k).join('\n'));
// The percent sign depends on the language: TR "%{pct}", EN "{pct}%" (the English loading indicator must not print "%12"). The wildcard SQL
// example ("%{value}%") is the same in both languages.
function leaves(o, prefix = '', out = []) {
  for (const [k, v] of Object.entries(o)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === 'object') leaves(v, key, out); else if (typeof v === 'string') out.push([key, v]);
  }
  return out;
}
const pctOk = new Set(['reportsPage.filterRow.exactMatchHint']);
const pctBad = [
  ...leaves(en).filter(([k, v]) => !pctOk.has(k) && /%\{\w+\}/.test(v)).map(([k, v]) => `EN ${k}: ${v}`),
  ...leaves(tr).filter(([k, v]) => !pctOk.has(k) && /\{\w+\}%/.test(v)).map(([k, v]) => `TR ${k}: ${v}`),
];
if (pctBad.length) console.log('\nYüzde işareti yanlış tarafta (TR "%{x}", EN "{x}%"):\n' + pctBad.map((l) => '  ' + l).join('\n'));
const bad = missingTr.length + missingEn.length + onlyTr.length + onlyEn.length + missingDynamic.length + pctBad.length;
console.log(bad ? `\n${bad} sorun.` : '\nTüm anahtarlar mevcut ve TR/EN eşit.');
fs.rmSync(tmp, { recursive: true, force: true });
if (process.argv.includes('--fail') && bad) process.exit(1);
