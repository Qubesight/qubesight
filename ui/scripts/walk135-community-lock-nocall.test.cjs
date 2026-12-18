// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Community: locked tabs draw the locked state without calling endpoints (no 501 / console error). Browserless contract test.
 * Usage: node scripts/walk135-community-lock-nocall.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('Akışlar ekranı yetenek yoksa iç gövdeyi (ve /api/v1/automations çağrısını) hiç çizmez', () => {
  const s = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(s, /hasCapability\('orchestration'\)/);
  assert.match(s, /function FlowsBody\(\)/);
  const outer = s.slice(s.indexOf('export default function FlowsScreen'), s.indexOf('function FlowsBody'));
  assert.ok(!outer.includes('useApi'), 'dış bileşen uç çağırmaz');
  assert.match(outer, /<FlowsBody \/>/);
});
test('Gruplar > Kişi, sunucu ve diğer gruplar sekmesi guardium_management yoksa kilit durumunu çizer', () => {
  const s = read('src/app/assurance/groups/page.tsx');
  assert.match(s, /hasCapability\('guardium_management'\) \? <HubBlocked reason="capability" \/> : <GeneralGroupsView \/>/);
});
test('Guardium sayfası Community\'de entegrasyon-yok çıkmaz sokağı yerine sürüm kilidini gösterir', () => {
  const s = read('src/app/guardium/page.tsx');
  assert.match(s, /none && !hasCapability\('guardium_management'\)/);
  assert.match(s, /lockKeys\('capability', capabilities\?\.edition === 'community', 'page'\)/);
});
test('Giriş sayfası sloganı formla aynı dilde (seçili dil), tarayıcı diline bakmaz', () => {
  const s = read('src/app/login/page.tsx');
  assert.ok(!s.includes('browserLocale'));
  assert.match(s, /translateIn\(locale, 'login\.brand\.tagline'\)/);
});
test('Sistem durumu: bilerek kurulmamış (optional) bileşen "Kapalı" sayılmaz, "Kurulu değil" denir', () => {
  const s = read('src/components/assurance/sources/PlatformTab.tsx');
  assert.match(s, /comps\.filter\(\(c\) => !c\.up && !c\.optional\)/);
  assert.match(s, /assurance\.sources\.notInstalled/);
});
test('Panolar: değer ekseni genişliği içeriğe uyar (10.500 gibi etiket kesilmez), başlık altyazıdan önce yer alır, ısı ızgarası 7 gün', () => {
  for (const f of ['OptimizationDashboard', 'AuditDashboard', 'SecurityDashboard', 'OptWidgets', 'AuditWidgets', 'SecWidgets']) {
    const s = read(`src/components/dashboards/${f}.tsx`);
    assert.ok(!/<YAxis[^>]*width=\{44\}/.test(s), f + ' sabit 44px eksen genişliği kullanmaz');
  }
  assert.ok(!/width=\{44\}/.test(read('src/components/charts/TimeSeriesChart.tsx')));
  const sh = read('src/components/dashboards/shared.tsx');
  // Panel titles wrap instead of being cut, so the header menu on the right never overlaps or hides them.
  assert.match(sh, /<h3 className="min-w-0 break-words text-sm font-medium leading-snug text-foreground">/);
  // The subtitle moved into an InfoHint next to the title (UI 85), so it can no longer push the title out.
  assert.match(sh, /const explain = \[subtitle, drill\]/);
  assert.match(sh, /\{explain && <InfoHint text=\{explain\}/);
  assert.match(sh, /grid-rows-\[auto_repeat\(7,minmax\(12px,1fr\)\)\]/);
});
console.log(`${passed} tests passed`);
