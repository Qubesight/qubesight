#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Every alert kind the UI can receive from the server has a TR and EN name in assurance.alerts.ruleKind (otherwise ruleKindLabel shows
// the raw code, e.g. in Settings -> Assistant -> Alert explanations). The kinds are read from the Go sources: the explanation templates
// and activity kinds (the lists the explanation settings return), the rule-kind catalog and every built-in AlertRule literal.
'use strict';
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');
const { readRepo, skipFileIfStandalone } = require('./lib/monorepo.cjs');

if (skipFileIfStandalone('alert-kinds.test.cjs')) process.exit(0);

const src = path.resolve(__dirname, '..', 'src');
function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m._compile(out, file);
  return m.exports.default;
}
const dicts = { tr: load(path.join(src, 'i18n/dictionaries/assurance.tr.ts')), en: load(path.join(src, 'i18n/dictionaries/assurance.en.ts')) };

const apiDir = 'cmd/control-plane/internal/api';
const apiFiles = fs.readdirSync(path.resolve(__dirname, '..', '..', apiDir)).filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'));
const api = apiFiles.map((f) => readRepo(`${apiDir}/${f}`)).join('\n');

// Package-level string constants (const X = "v", or one tab deep inside a const block), to resolve identifiers used as kinds.
const consts = new Map();
for (const m of api.matchAll(/^(?:const\s+|\t)(\w+)\s*(?:string\s*)?=\s*"([a-z0-9_]+)"/gm)) consts.set(m[1], m[2]);
const value = (tok) => (/^"[a-z0-9_]+"$/.test(tok) ? tok.slice(1, -1) : consts.get(tok));

function block(text, start) {
  const i = text.indexOf(start);
  assert.ok(i >= 0, `${start} not found in the Go sources`);
  let depth = 0;
  for (let j = text.indexOf('{', i); j < text.length; j++) {
    if (text[j] === '{') depth++;
    else if (text[j] === '}' && --depth === 0) return text.slice(i, j + 1);
  }
  return '';
}

const kinds = new Map(); // kind -> where it was found
const add = (k, where) => { if (k && !kinds.has(k)) kinds.set(k, where); };
for (const m of block(api, 'var explainTemplates = map').matchAll(/^\t"([a-z0-9_]+)":\s*\{/gm)) add(m[1], 'explainTemplates');
for (const m of block(api, 'var activityKinds = map').matchAll(/("[a-z0-9_]+"|\w+):\s*true/g)) add(value(m[1]), 'activityKinds');
for (const m of readRepo(`${apiDir}/assurance_alert_catalog.go`).matchAll(/\bKind:\s*("[a-z0-9_]+"|\w+)/g)) add(value(m[1]), 'alertKindCatalog');
for (const m of api.matchAll(/\bAlertRule\{[^{}]*?\bKind:\s*("[a-z0-9_]+"|\w+)/g)) add(value(m[1]), 'AlertRule literal');
assert.ok(kinds.size > 30, `only ${kinds.size} kinds read from the Go sources: the extraction is broken`);

const missing = [];
for (const lc of ['tr', 'en']) {
  const labels = dicts[lc].assurance.alerts.ruleKind;
  for (const [k, where] of kinds) if (typeof labels[k] !== 'string') missing.push(`${lc} ${k} (${where})`);
}
assert.deepStrictEqual(missing, [], `alert kinds without a label:\n${missing.join('\n')}`);
console.log(`alert-kinds: ${kinds.size} alert kinds from the Go sources have TR/EN labels`);
