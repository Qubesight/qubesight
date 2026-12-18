#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Scan of ui/src for hard-coded Turkish or "English-only sentence" text outside the dictionaries.
 *  - Every string/template/JSX text containing Turkish letters or common Turkish words (comments do not count) is a finding; the allow list is written with reasons.
 *  - English sentences without a tr/en pair, in direct JSX text or in user-visible attributes, are the job of i18n-audit.cjs (npm run check:i18n);
 *    this script runs it and expects zero findings.
 * Usage: node scripts/hardcoded-literals.test.cjs [--list] */
const ts = require('typescript');
const fs = require('node:fs');
const path = require('node:path');
const cp = require('node:child_process');

const root = path.resolve(__dirname, '..', 'src');
const TR = /[ğüşıöçĞÜŞİÖÇ]|\b(?:zorunlu|gerekli|geçersiz|bulunamadı|kaydedildi|silindi|hata|yetkiniz|başarısız|bağlantı|sunucu|kullanıcı)\b/;
// File path -> reason (deliberately Turkish: not product text but data, a language selector, or a Turkish parser).
const ALLOW_FILES = {
  'lib/summaryHighlight.ts': 'kısa özet metnindeki durum sözcükleri (sunucu verisi: ton seçimi için eşleştirilir)',
  'components/tickets/evidenceEvents.ts': 'yerleşik rapor adı (sunucu verisi: aktivite aramasının rapor anahtarı)',
  'lib/updaterText.ts': 'İngilizce güncelleme servisi iletilerinin Türkçe çevirisi (çeviri katmanının kendisi)',
  'lib/enText.ts': 'Türkçe API iletilerinin İngilizce karşılık tablosu (çeviri katmanının kendisi)',
  'lib/restoreErrorText.ts': 'Türkçe sunucu iletisini ayrıştıran/çeviren katman',
  'lib/loginErrors.ts': 'sunucu iletisini ayrıştıran/çeviren katman',
  'lib/units.ts': 'Türkçe/İngilizce birim ve büyük harf kuralı sözcük listesi',
  'lib/reportAutoName.ts': 'rapor adı ayrıştırıcı (veri)',
  'lib/reportSearch.ts': 'arama normalleştirici (Türkçe harf eşlemesi)',
  'lib/menuSearch.ts': 'arama normalleştirici (Türkçe harf eşlemesi)',
  'lib/verbFilter.ts': 'Türkçe komut sözcükleri (veri eşlemesi)',
  'lib/fieldOrigin.ts': 'Türkçe API alan adlarının eşlemesi (veri)',
  'lib/dbObject.ts': 'Türkçe nesne türü eşlemesi (veri)',
  'lib/api.ts': 'yalnız tarayıcı konsoluna yazılan geliştirici günlüğü (console.warn); kullanıcıya gösterilmez',
  'lib/aiJob.ts': 'tr/en çifti: pickErr({ error, error_en })',
  'components/reports/InlineCreateReport.tsx': 'rapor kolon kataloğunun yedek metinleri; her kolonun reportsUi.inline.col.<anahtar>.label/desc çevirisi aşağıdaki eşlik denetimiyle iki dilde doğrulanır',
  'components/reports/ReportDeliveries.tsx': 'yerleşik rapor klasörü adı (sunucu verisi; rapor adı anahtarı)',
  'components/dashboards/LatestActivity.tsx': 'yerleşik rapor kataloğunun adı (sunucu verisi; aktivite aramasıyla aynı rapor anahtarı)',
  'app/reports/page.tsx': 'yerleşik rapor adları (sunucu verisi / anahtar); katalog adları rapor tanımıdır, arayüz metni değil',
  'components/dashboards/InventoryActions.tsx': 'yerleşik rapor adları (sunucu verisi / anahtar: REP)',
  'components/dashboards/OptimizationDashboard.tsx': 'yerleşik rapor adı anahtarı (REP.sql)',
  'components/dashboards/shared.tsx': 'pano sunucusunun Türkçe sabit etiketleri -> dashLabel() ile seçili dile çevrilir (anahtar tablosu)',
  'components/dashboards/perfDrill.ts': 'sunucunun boş değer yer tutucusu (veri karşılaştırması)',
  'components/assurance/sensitive/ScanHelp.tsx': 'SNIPPETS_TR: İngilizce SNIPPETS_EN ile eşleşik örnek betikler (dile göre seçilir)',
  'components/assurance/audit/ComplianceTab.tsx': 'dil seçeneği adı "Türkçe" (dil adı, kendi dilinde)',
  'components/automation/AutomationStepper.tsx': 'dil seçeneği adı "Türkçe" (dil adı, kendi dilinde)',
  'components/automation/AlertIntentForm.tsx': 'dil seçeneği adı "Türkçe" (dil adı, kendi dilinde; niyet e-postası kuralı, 2.0.139)',
  'components/guardium/BuffImportCard.tsx': 'yalnız console.error (geliştirici günlüğü)',
  'components/guardium/GuardiumWorkspace.tsx': 'yalnız console.error (geliştirici günlüğü)',
  'components/pipeline/IngestAllowlistView.tsx': 'SEED_NOTES tr/en çifti (kayıtlı metin eşlemesi)',
};
const files = [];
(function walk(d) {
  for (const e of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, e.name);
    if (e.isDirectory()) { if (e.name !== 'dictionaries' && e.name !== 'node_modules') walk(p); }
    else if (/\.(ts|tsx)$/.test(e.name) && !/\.d\.ts$/.test(e.name)) files.push(p);
  }
})(root);

const hits = [];
for (const f of files) {
  const rel = path.relative(root, f).replace(/\\/g, '/');
  if (rel === 'i18n/tr.ts' || rel === 'i18n/en.ts' || ALLOW_FILES[rel]) continue;
  const text = fs.readFileSync(f, 'utf8');
  const sf = ts.createSourceFile(f, text, ts.ScriptTarget.Latest, true, f.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const visit = (n) => {
    let s = null;
    if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) s = n.text;
    else if (ts.isTemplateHead(n) || ts.isTemplateMiddle(n) || ts.isTemplateTail(n)) s = n.text;
    else if (ts.isJsxText(n)) s = n.text;
    if (s && TR.test(s)) {
      const { line } = sf.getLineAndCharacterOfPosition(n.getStart());
      // import paths and class names contain no Turkish letters; a finding is real text.
      hits.push(`${rel}:${line + 1}: ${s.trim().slice(0, 90)}`);
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
}
if (process.argv.includes('--list')) { console.log(hits.join('\n')); console.log(`${hits.length} hits`); process.exit(0); }
let ok = true;
// Companion: every column in the report column catalog must be translated in both languages (even if the fallback text is Turkish the UI reads from the dictionary).
{
  const inl = fs.readFileSync(path.join(root, 'components/reports/InlineCreateReport.tsx'), 'utf8');
  const cat = inl.slice(0, inl.indexOf('export function useColumnLabel'));
  const keys = [...cat.matchAll(/\{ key: "([a-z0-9_]+)", label:/g)].map((m) => m[1]);
  const dictText = (lang) => fs.readdirSync(path.join(root, 'i18n/dictionaries')).filter((f) => f.endsWith(`.${lang}.ts`)).map((f) => fs.readFileSync(path.join(root, 'i18n/dictionaries', f), 'utf8')).join('\n');
  const missing = [];
  for (const lang of ['en', 'tr']) {
    const d = dictText(lang);
    for (const k of keys) if (!new RegExp(`\\b${k}\\b\\s*:\\s*\\{[^}]*label:`).test(d) && !new RegExp(`['"]?${k}['"]?\\s*:\\s*\\{\\s*label`).test(d)) missing.push(`${lang}:${k}`);
  }
  if (keys.length < 60) { ok = false; console.log(`FAIL column catalog parse found only ${keys.length} keys`); }
  else if (missing.length) { ok = false; console.log(`FAIL report columns without a dictionary translation (${missing.length}): ${missing.slice(0, 20).join(', ')}`); }
  else console.log(`PASS all ${keys.length} report columns have an EN and a TR dictionary entry`);
}
if (hits.length) { ok = false; console.log(`FAIL hard-coded Turkish literals (${hits.length}):\n${hits.join('\n')}`); } else console.log('PASS no hard-coded Turkish literal outside the dictionaries');
const r = cp.spawnSync('node', [path.join(__dirname, 'i18n-audit.cjs'), '--fail'], { encoding: 'utf8' });
if (r.status === 0) console.log('PASS i18n-audit (no unwrapped English text)'); else { ok = false; console.log('FAIL i18n-audit\n' + r.stdout.split('\n').slice(-30).join('\n')); }
process.exit(ok ? 0 : 1);
