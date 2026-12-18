// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Report alerts ("Alert on this") and the Orchestration name: UI contracts (browserless).
 * Usage: node scripts/fix124-reportalerts-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

function loadDict(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  return m.exports.default;
}
const flat = (o, pre = '', out = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, out); else out[key] = String(v); } return out; };

test('R1: Yapay zeka merkezi artık "Orkestrasyon" / "Orchestration" (menü, sayfa, ana sayfa kartı) ve yeni simge', () => {
  const tr = flat(loadDict('src/i18n/dictionaries/aiHub.tr.ts')), en = flat(loadDict('src/i18n/dictionaries/aiHub.en.ts'));
  for (const k of ['aiHub.nav', 'aiHub.title']) { assert.equal(tr[k], 'Orkestrasyon', k); assert.equal(en[k], 'Orchestration', k); }
  for (const d of [tr, en]) for (const v of Object.values(d)) assert.ok(!/yapay zek[aâ] merkezi|AI hub/i.test(v), `eski ad kalmış: ${v}`);
  const nav = read('src/lib/nav.ts');
  assert.match(nav, /id: 'ai-hub', labelKey: 'aiHub\.nav', href: '\/assistant\/hub', icon: Waypoints/);
  assert.match(read('src/app/assistant/hub/page.tsx'), /icon=\{Waypoints\}/);
  assert.match(read('src/components/assurance/HomeAICard.tsx'), /<Waypoints /);
  assert.ok(!/Sparkles/.test(read('src/app/assistant/hub/page.tsx')) && !/Sparkles/.test(read('src/components/assurance/HomeAICard.tsx')));
});

test('R2: Rapor alarmları sekmesi Alarmlar merkezinde, Enterprise (report_alerts) + alarmlar kapısıyla', () => {
  const nav = read('src/lib/nav.ts');
  assert.match(nav, /\{ id: 'report-alerts', labelKey: 'reportAlert\.tab', capability: 'alerts', requires: \['report_alerts'\], roles: READ_ROLES \}/);
  const page = read('src/app/assurance/alerts/page.tsx');
  assert.match(page, /tab === 'report-alerts' && <ReportAlertsTab canEdit=\{isAdmin\} canTry=\{canAct\} \/>/); // analyst/DBA tries it
});

test('R3: sözlük TR ve EN aynı anahtarlara sahip; sekme, düğme, durum ve koşul metinleri var', () => {
  const tr = flat(loadDict('src/i18n/dictionaries/reportAlert.tr.ts')), en = flat(loadDict('src/i18n/dictionaries/reportAlert.en.ts'));
  assert.deepEqual(Object.keys(tr).sort(), Object.keys(en).sort());
  assert.equal(tr['reportAlert.tab'], 'Rapor alarmları'); assert.equal(en['reportAlert.tab'], 'Report alerts');
  assert.equal(tr['reportAlert.button'], 'Alarmla'); assert.equal(en['reportAlert.button'], 'Alert');
  for (const k of ['empty', 'not_empty', 'more_than', 'less_than']) assert.ok(tr[`reportAlert.cond.${k}`] && en[`reportAlert.cond.${k}`], k);
  for (const k of ['clear', 'fired', 'steady', 'resolved', 'snoozed', 'quiet', 'error']) assert.ok(tr[`reportAlert.state.${k}`] && en[`reportAlert.state.${k}`], k);
  const as = loadDict('src/i18n/dictionaries/assurance.tr.ts'), ae = loadDict('src/i18n/dictionaries/assurance.en.ts');
  assert.equal(as.assurance.alerts.category.report_alert, 'Rapor alarmı'); assert.equal(ae.assurance.alerts.category.report_alert, 'Report alert');
});

test('R4: rapor ekranında "Alarmla" Zamanla\'nın yanında; yalnız yetkili (Enterprise + yönetici) görür; liste göstergesi "N alarm"', () => {
  const p = read('src/app/reports/page.tsx');
  // Schedule and Alert live in the report header's overflow menu (one primary action: Run), Alert right after Schedule.
  assert.match(p, /id: 'report-alert', label: t\('reportAlert\.button'\), icon: BellRing, onSelect: alertCurrent, hidden: !onAlert/);
  assert.ok(p.indexOf("id: 'report-schedule'") > 0 && p.indexOf("id: 'report-schedule'") < p.indexOf("id: 'report-alert'"), 'Alert must follow Schedule');
  assert.match(p, /const alertOn = scheduleOn && alertCaps\.hasCapability\('alerts'\) && isAdminUser;/);
  assert.match(p, /onAlert=\{alertOn \? setAlertPrefill : undefined\}/);
  assert.match(p, /data-testid="report-alert-count"/);
  assert.match(p, /<ReportAlertDialog/);
  // Create with AI: "Alert on this" through the same path
  assert.match(p, /alert: mode === 'alert'/);
  assert.match(p, /if \(pending\.alert && onAlert\)/);
  assert.match(read('src/components/reports/AIReportBuilder.tsx'), /data-testid="aib-alert"/);
});

test('R5: pencere tek birincil düğme; koşul, aralık, takvim, saat dilimi notu, "Şimdi dene" ve gelişmiş bölüm var; açıklamalar InfoHint arkasında', () => {
  const d = read('src/components/reports/ReportAlertDialog.tsx');
  assert.equal((d.match(/variant="primary"/g) || []).length, 1, 'tek birincil düğme');
  for (const id of ['report-alert-dialog', 'report-alert-save', 'report-alert-test', 'report-alert-test-result', 'report-alert-zone', 'report-alert-recipients']) assert.ok(d.includes(id), id);
  assert.match(d, /\/api\/v1\/assurance\/report-alerts/);
  assert.match(d, /\$\{BASE\}\/test/);
  assert.match(d, /\$\{BASE\}\/preview/);
  assert.match(d, /Disclosure kind="advanced"/);
  assert.match(d, /info=\{t\('reportAlert\.dialog\.conditionInfo'\)\}/);
  assert.match(d, /info=\{t\('reportAlert\.dialog\.windowInfo'\)\}/);
  assert.match(d, /reportAlert\.zoneNote/);
});

test('R6: sekme boş durumu tek satır + birincil eylem (Raporlara git); satır eylemleri: şimdi çalıştır / düzenle / duraklat / sil / geçmiş', () => {
  const t = read('src/components/assurance/alerts/ReportAlertsTab.tsx');
  assert.match(t, /data-testid="report-alerts-empty"[\s\S]{0,300}variant="primary"/);
  for (const a of ["'run'", "'enabled'", "'snooze'", "'refresh-snapshot'", 'report-alert-edit-', 'report-alert-history-', 'report-alert-delete-']) assert.ok(t.includes(a), a);
  assert.equal((t.match(/variant="primary"/g) || []).length, 1, 'tek birincil düğme');
  assert.match(t, /role="alert"/, 'değerlendirme hatası satırda görünür kalır');
});

test('R7: alarm ayrıntısı "Raporu aç" bağlantısını ve örnek satırları gösterir; yalnız /reports? yoluna bağlanır', () => {
  const e = read('src/components/assurance/alerts/ReportAlertExtras.tsx');
  assert.match(e, /startsWith\('\/reports\?'\)/);
  assert.match(e, /report-alert-open/);
  assert.match(read('src/components/assurance/alerts/AlertsTab.tsx'), /<ReportAlertExtras evidence=\{a\.evidence\} \/>/);
});

test('R8: denetim işlem kodları TR/EN okunur', () => {
  const tr = flat(loadDict('src/i18n/dictionaries/auditActions.tr.ts')), en = flat(loadDict('src/i18n/dictionaries/auditActions.en.ts'));
  for (const k of ['create', 'update', 'delete', 'pause', 'resume', 'snooze', 'refresh', 'run']) {
    assert.ok(tr[`auditActions.codes.report_alert_${k}`], `tr ${k}`);
    assert.ok(en[`auditActions.codes.report_alert_${k}`], `en ${k}`);
  }
});

console.log(`${passed} passed`);
