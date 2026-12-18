// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Intent mail: UI contracts (browserless).
 * - The rule form only calls documented endpoints; it creates with type alert_intent; the platform type option is not written in the UI (it comes from the server's allow list).
 * - The reason codes of the intent mail (alert_types.go) have a TR and EN label; term standard for the cancel and enabled/disabled labels.
 * - The alert dialog draws the "Asked the person" row; the endpoint is documented; the row state is selected by askedLineKey.
 * - The Automations tab has an "Alert -> ask the person" button and a type-specific form when editing.
 * Usage: node scripts/intent-mail-139-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const monorepo = require('./lib/monorepo.cjs');
if (monorepo.skipFileIfCommunity(__filename)) process.exit(0);
const root = path.resolve(__dirname, '..');
const repo = path.resolve(root, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const readRepo = (p) => (monorepo.available ? fs.readFileSync(path.join(repo, p), 'utf8') : '');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

const form = read('src/components/orchestration/flows/CfgEditors.tsx') + read('src/components/orchestration/flows/FlowsScreen.tsx') + read('src/components/orchestration/flows/realFlows.ts');
const line = read('src/components/automation/AlertAskedLine.tsx');
const panel = read('src/components/orchestration/flows/FlowsScreen.tsx') + read('src/components/orchestration/flows/FlowSettings.tsx');
const detail = read('src/components/orchestration/RuleItemsModal.tsx');
const alertsTab = read('src/components/assurance/alerts/AlertsTab.tsx');
const typesTs = read('src/components/automation/types.ts');
const autoYaml = readRepo('cmd/control-plane/internal/apidocs/openapi/50-automations.yaml');
const ptYaml = readRepo('cmd/control-plane/internal/apidocs/openapi/44-person-tickets.yaml');
const alertTypes = readRepo('cmd/control-plane/ee/automation/alert_types.go');

function dict(file) {
  const out = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  return (m.exports.default || m.exports).automation;
}
const en = dict('src/i18n/dictionaries/automation.en.ts');
const tr = dict('src/i18n/dictionaries/automation.tr.ts');

serverTest('form belgeli uçları çağırır ve alert_intent türüyle oluşturur', () => {
  assert.match(form, /'\/api\/v1\/automations\/defaults'/);
  assert.match(form, /'POST', '\/api\/v1\/automations', ruleCreateBody\(f\)/);
  assert.match(form, /kind: KIND_ALERT_INTENT, template: KIND_ALERT_INTENT/);
  assert.match(form, /`\/api\/v1\/automations\/\$\{f\.src\.id\}`/);
  assert.match(autoYaml, /^  \/api\/v1\/automations:/m);
  assert.match(autoYaml, /^  \/api\/v1\/automations\/defaults:/m);
  assert.match(autoYaml, /alert_intent/);
  assert.match(typesTs, /KIND_ALERT_INTENT = 'alert_intent'/);
});

test('alarm türleri sunucudan gelir; arayüzde health_* yazılı değil', () => {
  assert.match(form, /defsApi\.data\?\.alert_kinds/);
  for (const src of [form, panel, line]) assert.doesNotMatch(src, /health_/);
});

serverTest('niyet e-postası neden kodları TR + EN etiketli', () => {
  const reasons = [...alertTypes.matchAll(/Reason\w+\s*=\s*"([a-z_]+)"/g)].map((m) => m[1]);
  assert.ok(reasons.length >= 6, `${reasons.length}`);
  for (const r of reasons) {
    assert.ok(en.reason[r], `EN reason.${r}`);
    assert.ok(tr.reason[r], `TR reason.${r}`);
  }
  const fmt = read('src/components/automation/format.ts');
  for (const r of reasons) assert.match(fmt, new RegExp(`'${r}'`), `format.ts KNOWN ${r}`);
});

test('metinler iki dilde ve terim standardında', () => {
  const keys = (o, p = '') => Object.entries(o).flatMap(([k, v]) => (v && typeof v === 'object' ? keys(v, `${p}${k}.`) : [`${p}${k}`]));
  assert.deepEqual(keys(en.intent).sort(), keys(tr.intent).sort());
  assert.equal(tr.cancel, 'Vazgeç');
  assert.equal(tr.intent.on, 'Etkin');
  assert.equal(tr.intent.off, 'Devre dışı');
  for (const k of ['kinds', 'minSeverity', 'quiet', 'refire', 'users']) {
    assert.ok(en.intent[k].info.length <= 240 && tr.intent[k].info.length <= 280, `${k}.info uzunluğu`);
    assert.match(form, new RegExp(`automation\\.intent\\.${k === 'users' ? 'users' : k}\\.info`), `(i) ipucu: ${k}`);
  }
});

serverTest('alarm penceresinde "Kişiye soruldu" satırı ve belgeli uç', () => {
  assert.match(alertsTab, /<AlertAskedLine alertId=\{a\.id\} \/>/);
  assert.match(line, /`\/api\/v1\/person-tickets\/by-alert\/\$\{alertId\}`/);
  assert.match(ptYaml, /^  \/api\/v1\/person-tickets\/by-alert\/\{id\}:/m);
  assert.match(line, /hasCapability\('orchestration'\)/);
  for (const k of ['proposed', 'awaiting', 'answered', 'notSent', 'closed']) {
    assert.ok(en.intent.line[k] && tr.intent.line[k], `line.${k}`);
    assert.match(en.intent.line[k], /\{id\}/);
    assert.match(tr.intent.line[k], /\{id\}/);
  }
});

test('askedLineKey: yanıt > öneri > kapalı > soruldu > gönderilmedi', () => {
  const src = ts.transpileModule(typesTs, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', src)(m, m.exports, require);
  const k = m.exports.askedLineKey;
  const b = { ticket_id: 'TCK-1', person_name: 'A', status: 'awaiting_reply', asked: true, proposed: false, ai_class: '', created_at: '' };
  assert.equal(k({ ...b, replied_at: '2026-12-05T10:00:00Z' }), 'answered');
  assert.equal(k({ ...b, asked: false, proposed: true, status: 'open' }), 'proposed');
  assert.equal(k({ ...b, status: 'closed', asked: false }), 'closed');
  assert.equal(k(b), 'awaiting');
  assert.equal(k({ ...b, asked: false, status: 'open' }), 'notSent');
});

test('Akışlar ekranı: niyet kuralı türe göre düzenlenir, alarm bağlantısı kalır', () => {
  assert.match(panel, /KIND_ALERT_INTENT|alert_intent|isRule/);
  assert.match(fs.readFileSync(path.join(__dirname, '../src/components/automation/format.ts'), 'utf8'), /automation\.intent\.scope/);
  assert.match(detail, /\/assurance\/alerts\?tab=alerts&alert=/);
});

console.log(`${passed} geçti`);
