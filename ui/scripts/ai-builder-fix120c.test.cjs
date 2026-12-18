#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Static contract: step 1 text of "Create with AI" is a full sentence (starts with a capital, ends with a period, names the report), every answer
// format has a template, both languages carry the same placeholders; "Not applied" label names come from the dictionary (no English fragments); a single time zone.
const fs = require('fs');
const path = require('path');
const assert = require('assert');
const ts = require('typescript');

function dict(lang) {
  const f = path.join(__dirname, '..', 'src', 'i18n', 'dictionaries', `aiBuilder.${lang}.ts`);
  const js = ts.transpileModule(fs.readFileSync(f, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', js)(m, m.exports);
  return m.exports.default.aiBuilder;
}
const tr = dict('tr'), en = dict('en');
const intents = ['list', 'count', 'first', 'last', 'when', 'top'];
for (const [name, d] of [['tr', tr], ['en', en]]) {
  for (const k of intents) {
    const s = d.understoodBy[k];
    assert.ok(s, `${name}: understoodBy.${k} yok`);
    assert.ok(/^[A-ZÇĞİÖŞÜ]/.test(s), `${name}.${k}: büyük harfle başlamalı: ${s}`);
    assert.ok(/[.]$/.test(s), `${name}.${k}: nokta ile bitmeli: ${s}`);
    assert.ok(s.includes('{report}'), `${name}.${k}: raporu adlandırmalı`);
  }
  assert.ok(d.understoodBy.top.includes('{dim}'), `${name}: top boyutu söylemeli`);
  assert.ok(/^[A-ZÇĞİÖŞÜ]/.test(d.understoodNoReport), `${name}: understoodNoReport büyük harf`);
  for (const dim of ['user', 'database', 'object', 'server', 'client', 'program', 'operation']) assert.ok(d.dimPlural[dim], `${name}: dimPlural.${dim}`);
  for (const k of ['business_hours', 'sensitive', 'row_count', 'dormant', 'change_record', 'sequence', 'service_accounts', 'login', 'threshold', 'single']) assert.ok(d.unsupportedKey[k], `${name}: unsupportedKey.${k}`);
  assert.ok(d.windowLine.includes('{zone}'), `${name}: pencere satırı saat dilimini söylemeli`);
  assert.ok(d.groupsLine.includes('{events}') && d.groupsLine.includes('{groups}'), `${name}: groupsLine olay ve grup sayısı`);
  assert.ok(!/\{n\}/.test(d.ranBody), `${name}: ranBody sayıyı yinelememeli`);
}
// The Turkish dictionary must not contain English fragments ("change record").
assert.ok(!/change record|business hours/i.test(Object.values(tr.unsupportedKey).join(' ')), 'TR etiket adları Türkçe');

const tsx = fs.readFileSync(path.join(__dirname, '..', 'src', 'components', 'reports', 'AIReportBuilder.tsx'), 'utf8');
assert.ok(tsx.includes('res.time_zone'), 'pencere satırı cevabın saat dilimiyle yazılmalı');
assert.ok(!tsx.includes('fmtDateTime'), 'pencere satırı yerel/ekran saatiyle ikinci bir saat üretmemeli');
assert.ok(tsx.includes('group_count'), 'gruplu cevap grup sayısını söylemeli');
assert.ok(tsx.includes('capFirst(error'), 'hata metni büyük harfle başlamalı');
assert.ok(!tsx.includes("n.key.replace(/_/g, ' ')}"), 'Uygulanmadı etiketi ham anahtar yazmamalı');

const ex = fs.readFileSync(path.join(__dirname, '..', 'src', 'components', 'assurance', 'alerts', 'AlertExplainBox.tsx'), 'utf8');
assert.ok(ex.includes('loadingExternal') && ex.includes('active_model'), 'Açıkla yükleme metni gerçek sağlayıcıyı söylemeli');
console.log('ai-builder-fix120c: ok');
