// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Immutable archive review: UI contract. Browserless: the version-gate reason in ArchiveTab (both languages, with the old node name), the decision-revoke dialog
 * (note required, admin only, API path), quarantine download link for STRICT admins only, catalog conflict and failed decision are visible, TR/EN dictionaries equal.
 * Usage: node scripts/cold-tier-review4.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const panel = read('src/components/assurance/archive/LateRowsPanel.tsx');
const tab = read('src/components/assurance/archive/ArchiveTab.tsx');
const types = read('src/components/assurance/archive/types.ts');
const page = read('src/app/assurance/audit/page.tsx');
function loadDict(file) {
  const out = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, require);
  return m.exports.default;
}
const get = (o, key) => key.split('.').reduce((n, p) => (n && typeof n === 'object' ? n[p] : undefined), o);
const en = loadDict('src/i18n/dictionaries/assurance.en.ts');
const tr = loadDict('src/i18n/dictionaries/assurance.tr.ts');
const auEn = loadDict('src/i18n/dictionaries/auditActions.en.ts');
const auTr = loadDict('src/i18n/dictionaries/auditActions.tr.ts');

test('H2: sürüm kapısı nedeni ArchiveTab durum kartında: iki dil, çalışan/gereken sürüm, beklenen eski düğümler adıyla', () => {
  assert.ok(types.includes('version_gate?: ColdVersionGate') && types.includes('waiting_on?: string[]') && types.includes('reason_en: string'));
  assert.ok(tab.includes('data-testid="coldtier-version-gate"') && tab.includes('coldtier-version-gate-waiting') && tab.includes('role="alert"'));
  assert.ok(tab.includes("(locale === 'en' && st.version_gate.reason_en) || st.version_gate.reason"), 'neden arayüz diline göre');
  assert.ok(tab.includes("(st.version_gate.waiting_on ?? []).join(', ')"), 'beklenen düğümler adıyla listelenir');
  assert.match(tab, /!!st\.version_gate\) tone = 'attention'/, 'bant sürüm kapısında uyarı tonuna geçer');
  for (const k of ['title', 'versions', 'waiting']) {
    const a = get(en, `assurance.coldtier.gate.${k}`), b = get(tr, `assurance.coldtier.gate.${k}`);
    assert.ok(a && b && a !== b, k);
  }
  assert.ok(get(en, 'assurance.coldtier.gate.waiting').includes('{nodes}') && get(tr, 'assurance.coldtier.gate.waiting').includes('{nodes}'));
});

test('M2: karar geri çekme iletişim kutusu: not zorunlu, POST withdraw, yalnız yönetici ve geri çekilebilir karar', () => {
  assert.ok(panel.includes('`${COLD_BASE}/late/exceptions/${x.id}/withdraw`') && panel.includes("{ note: note.trim(), confirm: true }"));
  assert.match(panel, /disabled=\{!note\.trim\(\)\}/);
  assert.match(panel, /if \(isAdmin && x\.withdrawable\) items\.push\(\{[^\n]*testId: 'coldtier-late-exception-withdraw'/);
  for (const id of ['coldtier-withdraw-dialog', 'coldtier-withdraw-warning', 'coldtier-withdraw-confirm', 'coldtier-withdraw-cancel']) assert.ok(panel.includes(id), id);
  for (const k of ['button', 'title', 'warning', 'note', 'confirm', 'done']) {
    const a = get(en, `assurance.coldtier.late.withdraw.${k}`), b = get(tr, `assurance.coldtier.late.withdraw.${k}`);
    assert.ok(a && b && a !== b, k);
  }
  assert.ok(get(en, 'assurance.coldtier.late.exceptionState.withdrawn') && get(tr, 'assurance.coldtier.late.exceptionState.withdrawn'));
  assert.ok(types.includes('withdrawable?: boolean') && types.includes("'withdrawn'"));
});

test('M2: başarısız karar (sonraki deneme), katalog çakışması ve karar hataları durumda görünür', () => {
  assert.ok(panel.includes('coldtier-late-exception-retry') && panel.includes('x.retry_after'));
  assert.ok(panel.includes('coldtier-late-conflicts') && panel.includes('late.catalog_conflicts'));
  assert.ok(panel.includes("i.scope === 'decision'"), 'karar hatası kapsamı');
  for (const k of ['retryAfter', 'conflict', 'conflictTitle', 'scope.decision', 'withdrawnBy']) {
    const a = get(en, `assurance.coldtier.late.${k}`), b = get(tr, `assurance.coldtier.late.${k}`);
    assert.ok(a && b && a !== b, k);
  }
});

test('L6: karantina indirme bağlantısı ve geri çekme yalnız SIKI yönetici (denetçi görmez): sayfa isAdmin = role === admin, bağlantı isAdmin ve mühürlü karara bağlı', () => {
  assert.ok(page.includes("<ArchiveTab canVerify={role === 'admin'} isAdmin={role === 'admin'} />"));
  assert.ok(tab.includes('<LateRowsPanel st={st} isAdmin={isAdmin}'), 'panel canVerify değil isAdmin alır');
  assert.ok(!tab.includes('isAdmin={canVerify}'));
  assert.match(panel, /if \(isAdmin && x\.sealed\) \{\s*for \(const f of files\)/);
});

test('yeni denetim eylemleri iki dilde etiketli (geri çekme, kimlik taşıma, katalog çakışması)', () => {
  for (const a of ['cold_late_exception_withdrawn', 'cold_late_exception_rekeyed', 'cold_catalog_conflict']) {
    const x = get(auEn, `auditActions.actions.${a}`) ?? get(auEn, `audit.actions.${a}`);
    const flat = JSON.stringify(auEn), flatTr = JSON.stringify(auTr);
    assert.ok(flat.includes(`"${a}"`) && flatTr.includes(`"${a}"`), a);
    void x;
  }
});

test('blok kapsamlı karar satırı "gün" değil "blok" der (lab denetimi: TR "03.12.2026 16:30:00 gününün" yanlıştı)', () => {
  assert.ok(panel.includes("x.scope === 'block' ? 'assurance.coldtier.late.exceptionBlock' : 'assurance.coldtier.late.exception'"));
  const en = read('src/i18n/dictionaries/assurance.en.ts'), tr = read('src/i18n/dictionaries/assurance.tr.ts');
  for (const k of ['exceptionBlock:', 'exceptionBlockOne:']) assert.ok(en.includes(k) && tr.includes(k), k);
  assert.ok(/exceptionBlock: '\{block\} başlangıçlı bloğun \{n\} satırı/.test(tr) && !/exceptionBlock: '[^']*gününün/.test(tr));
});

console.log(`${passed} geçti`);
