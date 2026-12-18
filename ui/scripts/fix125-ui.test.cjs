// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI contracts (browserless) for report and ticket fixes.
 * Usage: node scripts/fix125-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
function load(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
  return m.exports;
}
const flat = (o, pre = '', out = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, out); else out[key] = String(v); } return out; };
const dict = (n) => [flat(load(`src/i18n/dictionaries/${n}.tr.ts`).default), flat(load(`src/i18n/dictionaries/${n}.en.ts`).default)];

test('D1: normConfig bütün liste alanlarını [] yapar (null gelse de düşmez)', () => {
  const { normConfig } = load('src/components/automation/types.ts');
  const c = normConfig({ group_ids: null, tables: null, operations: null, servers: null, databases: null, exclude_users: null, exclude_apps: null, exclude_hosts: null, severity: 'low' });
  for (const k of ['group_ids', 'tables', 'operations', 'servers', 'databases', 'exclude_users', 'exclude_apps', 'exclude_hosts']) assert.deepEqual(c[k], [], k);
  assert.equal(c.severity, 'low');
});

test('D1: otomasyon bileşenleri listeleri null-güvenli okur', () => {
  const real = read('src/components/orchestration/flows/realFlows.ts');
  assert.ok(real.includes('normConfig(r.config)'), 'realFlows normConfig');
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(screen.includes('autoApi.data?.rules ?? []'), 'liste');
  assert.ok(read('src/components/orchestration/RuleItemsModal.tsx').includes('api.data?.items ?? []'), 'öğeler');
});

test('D9: çoğul/tekil — {n} === 1 iken <anahtar>One kullanılır; tüm One anahtarları TR + EN var', () => {
  const i18n = read('src/i18n/index.tsx');
  assert.ok(i18n.includes('`${key}One`') && i18n.includes('isOne(params.n)'));
  const [tr, en] = dict('reportAlert');
  for (const k of ['win.lastOne', 'win.hoursOne', 'win.minutesOne', 'win.daysOne', 'sched.intervalOne', 'sched.hoursOne', 'sched.minutesOne', 'rows.atLeastOne', 'cond.more_thanOne', 'cond.less_thanOne']) {
    assert.ok(tr[`reportAlert.${k}`] && en[`reportAlert.${k}`], k);
  }
  assert.equal(en['reportAlert.win.lastOne'], 'Last {unit}');
  assert.equal(en['reportAlert.win.hoursOne'], 'hour');
  const [atr, aen] = dict('automation');
  assert.equal(aen['automation.scope.tablesOne'], '1 table');
  assert.equal(atr['automation.scope.tablesOne'], '1 tablo');
  assert.ok(aen['automation.notice.capsOne'] && atr['automation.notice.capsOne']);
  const ra = read('src/components/reports/reportAlert.ts');
  assert.ok(ra.includes("'One' : ''"), 'reportAlert.ts tekil anahtarı seçer');
});

test('D9: rapor alarmı listesinde her alarmın kendi saat dilimi görünür', () => {
  const tab = read('src/components/assurance/alerts/ReportAlertsTab.tsx');
  assert.ok(tab.includes('report-alert-zone-cell') && tab.includes("a.schedule.kind !== 'interval'"), 'zaman dilimi hücresi');
  assert.ok(tab.includes('reportAlert.listZoneNote'));
});

test('D8: alarm ayrıntısındaki kod değerleri ve eksik etiketler yerelleştirilir', () => {
  const tab = read('src/components/assurance/alerts/AlertsTab.tsx');
  assert.ok(tab.includes('assurance.alerts.evidenceVal.'), 'değer sözlüğü kullanılıyor');
  const [tr, en] = dict('assurance');
  for (const [lang, d] of [['TR', tr], ['EN', en]]) {
    for (const k of ['evidenceKey.time_zone', 'evidenceKey.sample_columns', 'evidenceVal.condition.empty', 'evidenceVal.condition.not_empty', 'evidenceVal.condition.more_than', 'evidenceVal.condition.less_than', 'evidenceVal.policy.state_change', 'evidenceVal.policy.every_time']) {
      assert.ok(d[`assurance.alerts.${k}`], `${lang}: ${k}`);
    }
  }
  assert.ok(!/Sample columns|Time zone/.test(tr['assurance.alerts.evidenceKey.sample_columns'] + tr['assurance.alerts.evidenceKey.time_zone']), 'TR etiketleri Türkçe');
});

test('D10 (2.0.129 ile değişti): "Yeniden hazırla" formla çalışır; açık raporun çerçeve ve kapsamı forma yüklenir', () => {
  // Single-source form: when a report opens, the chips/period/scope are set to the report's own and the button runs what is in the form, so a run for one
  // framework (e.g. KVKK) does not start all six frameworks.
  const tab = read('src/components/assurance/audit/ComplianceTab.tsx');
  assert.ok(tab.includes('syncForm(r.params)') && tab.includes('setSel(p.frameworks)'), 'koşunun çerçeveleri forma yüklenir');
  for (const k of ['setServers(p.servers', 'setOrg(p.organization', 'setWithEvents(!!p.include_events)']) assert.ok(tab.includes(k), k);
  assert.ok(tab.includes('frameworks: chosen'), 'başlatma formdaki çerçevelerle');
});

test('D10: Zamanla penceresinde ad isteğe bağlı; varsayılan rapor adı + takvim', () => {
  const rd = read('src/components/reports/ReportDeliveries.tsx');
  assert.ok(rd.includes('autoName') && rd.includes('describe(x.schedule)'), 'varsayılan ad takvimi içerir');
  assert.ok(rd.includes('name: d.name.trim() || autoName(d)'), 'boş ad otomatik dolar');
  assert.ok(!rd.includes("t('reportDelivery.editor.missing.name')"), 'ad zorunlu değil');
});

test('D10: otomasyon "bekleyen" sayısı sunucudan gelir ve sınır uyarısı bayat kalmaz', () => {
  const real = read('src/components/orchestration/flows/realFlows.ts');
  assert.ok(real.includes("r.notice === 'caps' ? r.waiting"), 'bekleyen sayısı sunucudan');
  assert.ok(read('src/components/orchestration/flows/FlowSettings.tsx').includes('flow-caps-notice'));
  assert.ok(read('src/components/automation/types.ts').includes('waiting?: number'));
});

test('D7: "kopya olarak düzenle" kopyanın rolünü (kanıt/istisna) sunucuya söyler', () => {
  const c = read('src/components/assurance/audit/compliance/Customize.tsx');
  assert.ok(c.includes("kind: which === 'ev' ? 'evidence' : 'exception'"));
});

console.log(`${passed} geçti`);
