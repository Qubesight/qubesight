// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Consistency contract tests (browserless): dictionary + component source.
 * Usage: node scripts/fix139-consistency-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const ROOT = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(ROOT, p), 'utf8');
function dict(name) {
  const out = ts.transpileModule(read(`src/i18n/dictionaries/${name}.ts`), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, require);
  return m.exports.default;
}
const get = (o, k) => k.split('.').reduce((x, p) => (x == null ? x : x[p]), o);
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('1: bağlama ipucu --recreate der; küme ipucu ayrı ve gerçek yolu söyler', () => {
  for (const l of ['en', 'tr']) {
    const a = dict(`assurance.${l}`);
    const h = get(a, 'assurance.sources.host');
    assert.match(h.mountsMissingHint, /install\.sh --recreate/);
    assert.match(h.mountsMissingHintCluster, /install\.sh --recreate/);
    assert.ok(!/re-render the cluster node|düğümü yeniden üretin/.test(h.mountsMissingHint + h.mountsMissingHintCluster));
  }
  assert.match(read('src/components/assurance/sources/HostResourcesPanel.tsx'), /t\(cluster \? 'assurance\.sources\.host\.mountsMissingHintCluster' : 'assurance\.sources\.host\.mountsMissingHint'\)/);
});

test('2: yerleşik kural kartı varsayılanı default_enabled\'dan okur', () => {
  const src = read('src/components/pipeline/IngestPoliciesView.tsx');
  assert.match(src, /t\(rule\.default_enabled \? 'ingestPol\.builtin\.defaultOn' : 'ingestPol\.builtin\.defaultOff'\)/);
  assert.equal(get(dict('ingestPol.en'), 'ingestPol.builtin.defaultOn'), 'default: on');
  assert.equal(get(dict('ingestPol.tr'), 'ingestPol.builtin.defaultOn'), 'varsayılan: etkin');
});

test('3: "Kim okuyabilir?" formunda Yetki alanı var ve sorguya gider', () => {
  const src = read('src/components/assurance/entitlements/SensitiveTab.tsx');
  assert.match(src, /label=\{t\('entitlements\.sens\.privilege'\)\}/);
  assert.match(src, /privilege: string \}/);
});

test('4: rapor alarmı sınama analist ve DBA\'ya açık (yalnız sınama kipi)', () => {
  assert.match(read('src/app/assurance/alerts/page.tsx'), /<ReportAlertsTab canEdit=\{isAdmin\} canTry=\{canAct\} \/>/);
  const tab = read('src/components/assurance/alerts/ReportAlertsTab.tsx');
  assert.match(tab, /tryOnly=\{!canEdit\}/);
  assert.match(tab, /hidden: !\(!canEdit && canTry\)/, 'the Try item shows only for testers who cannot edit');
  const dlg = read('src/components/reports/ReportAlertDialog.tsx');
  assert.match(dlg, /footer=\{tryOnly \?/);
  assert.match(dlg, /if \(!open \|\| tryOnly\) return;/, 'sınama kipinde kanal listesi istenmez');
});

test('5–9: Türkçe/İngilizce etiketler', () => {
  assert.equal(get(dict('sessionTimeline.tr'), 'stl.detail.close'), 'Kapat');
  assert.equal(get(dict('orch.tr'), 'orch.agents.detail.cancel'), 'Vazgeç');
  assert.equal(get(dict('orch.tr'), 'orch.agents.wiz.cancel'), 'Vazgeç', 'iletişim kutusu kapatma Vazgeç kalır');
  assert.equal(get(dict('automation.tr'), 'automation.pause.label'), 'Tümünü duraklat');
  assert.equal(get(dict('orch.tr'), 'orch.pause.all'), 'Tümünü duraklat');
  assert.equal(get(dict('automation.en'), 'automation.enabled'), 'Enabled');
  assert.equal(get(dict('kinesis.tr'), 'kinesis.form.region'), get(dict('cwl.tr'), 'cwl.form.region'));
  assert.equal(get(dict('kinesis.en'), 'kinesis.form.region'), get(dict('cwl.en'), 'cwl.form.region'));
  assert.ok(!/label="Consumer Group"/.test(read('src/components/streams/EventHubView.tsx')));
  assert.ok(get(dict('eventhub.tr'), 'eventhub.form.consumerGroup') && get(dict('eventhub.en'), 'eventhub.form.consumerGroup'));
  for (const l of ['en', 'tr']) {
    const p = dict(`personTickets.${l}`);
    assert.ok(get(p, 'personTickets.deliveryLine.gaveUp').includes(get(p, 'personTickets.action.resend')), `${l}: gaveUp düğme adını anar`);
    assert.match(get(p, 'personTickets.settings.rule.tryPh'), /CORP\\jdoe/);
    assert.notEqual(get(dict(`mindmap.${l}`), 'mindmap.timeline.title'), get(dict(`sessionTimeline.${l}`), 'stl.button'));
  }
});

test('10–11: bildirim girişi, rapor alarmı koşulları, büyük-küçük harf, eşik varsayılanı', () => {
  for (const l of ['en', 'tr']) {
    assert.ok(!/category selection|kategori seçimi/.test(get(dict(`hubs.${l}`), 'hubs.settings.notifyIntro')));
    const intro = get(dict(`reportAlert.${l}`), 'reportAlert.introInfo');
    assert.match(intro, l === 'en' ? /column value[\s\S]*change of the row count[\s\S]*per group/ : /sütunun değeri[\s\S]*değişimi[\s\S]*grup başına/);
    assert.match(get(dict(`assurance.${l}`), 'assurance.sources.host.titleHint'), l === 'en' ? /Default alarms/ : /Varsayılan alarmlar/);
  }
  for (const n of ['cwl', 'kinesis', 'eventhub']) {
    assert.equal(findKey(dict(`${n}.en`), 'addFirst'), 'Add first integration');
    assert.equal(findKey(dict(`${n}.tr`), 'addFirst'), 'İlk entegrasyonu ekle');
  }
});

function findKey(o, k) {
  if (!o || typeof o !== 'object') return undefined;
  if (typeof o[k] === 'string') return o[k];
  for (const v of Object.values(o)) {
    const r = findKey(v, k);
    if (r !== undefined) return r;
  }
  return undefined;
}

console.log(`${passed} tests passed`);
