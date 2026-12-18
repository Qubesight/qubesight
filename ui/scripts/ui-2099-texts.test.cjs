// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// UI text fixes:
//  - Settings -> Assistant card (local model) no longer mentions the removed "Reports -> Ask a question" screen.
//  - In the "Create new report" dialog the natural-language option must not appear late and shift the layout: the model status is asked when the page opens.
const fs = require('fs');
const path = require('path');
const assert = require('assert');
const read = (p) => fs.readFileSync(path.join(__dirname, '..', 'src', p), 'utf8');
let pass = 0, fail = 0;
const t = (name, fn) => { try { fn(); pass++; console.log('PASS', name); } catch (e) { fail++; console.log('FAIL', name, '-', e.message); } };

t('Asistan kartı eski Soru sor ekranını anmaz ve Gemma / hazır model adı geçmez (TR/EN)', () => {
  assert.ok(!read('i18n/dictionaries/assistant.tr.ts').includes('Raporlar → Soru sor ekranının'));
  assert.ok(!read('i18n/dictionaries/assistant.en.ts').includes('The language model behind Reports → Ask'));
  assert.ok(read('i18n/dictionaries/assistant.tr.ts').includes('Raporlar → + Yeni'));
  // 2.0.141: the product ships no model; no text may name Gemma or promise a built-in/downloaded one
  for (const f of ['assistant.tr.ts', 'assistant.en.ts', 'sensReview.tr.ts', 'sensReview.en.ts', 'orch.tr.ts', 'orch.en.ts', 'flowsEngine.tr.ts', 'flowsEngine.en.ts', 'edition.tr.ts', 'edition.en.ts']) {
    const d = read(`i18n/dictionaries/${f}`);
    assert.ok(!/Gemma/i.test(d), `${f}: Gemma`);
    assert.ok(!/built-in (local )?model|yerleşik (yerel )?model/i.test(d), `${f}: built-in model`);
  }
  assert.ok(!/Gemma/i.test(read('lib/menuSearch.ts')) && !/Gemma/i.test(read('lib/nav.ts')));
});
t('doğal dil seçeneğinin durumu pencere açılmadan sorulur', () => {
  const src = read('app/reports/page.tsx');
  assert.ok(src.includes('useSemanticReportAvailable(!!onSemanticCreate)'), 'durum sayfa açılınca sorulmalı');
  assert.ok(!src.includes('useSemanticReportAvailable(newChooserOpen'), 'pencere açılınca sormamalı');
});
t('max-* ekran varyantı kullanılmaz (nesne biçimli "fit" ekranı yüzünden Tailwind bunlar için CSS üretmez)', () => {
  const walk = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]);
  const hits = walk(path.join(__dirname, '..', 'src')).filter((f) => /\.(tsx?|jsx?)$/.test(f)).flatMap((f) => {
    const src = fs.readFileSync(f, 'utf8');
    return [...src.matchAll(/(?<![\w-])max-(sm|md|lg|xl|2xl):/g)].map((m) => `${path.relative(path.join(__dirname, '..'), f)}: ${m[0]}`);
  });
  assert.deepStrictEqual(hits, [], 'max-* yerine [@media(max-width:…)]: ya da taban + md: kullanın');
});
t('Soru sor: son 1 yılda sonuç yoksa "Daha eskisine bak" düğmesi ve değiştirilebilir aralık, onayla açık from/to ile yeniden sorar', () => {
  const src = read('components/reports/AssistantAsk.tsx');
  assert.ok(/res\.older_available && !older &&/.test(src), 'öneri düğmesi older_available ile görünmeli');
  for (const id of ['assistant-ask-older', 'assistant-ask-older-range', 'assistant-ask-older-from', 'assistant-ask-older-to', 'assistant-ask-older-run']) {
    assert.ok(src.includes(`data-testid="${id}"`), id);
  }
  assert.ok(src.includes('...(win ? { from: win.from, to: win.to } : {})'), 'onaylanan aralık istekte from/to olarak gitmeli');
  assert.ok(src.includes("setOlderErr(t('assistant.ask.older.invalid'))"), 'ters aralık uyarısı');
  for (const lang of ['tr', 'en']) assert.ok(read(`i18n/dictionaries/assistant.${lang}.ts`).includes('older: {'), lang);
});
console.log(`SUMMARY PASS=${pass} FAIL=${fail}`);
process.exit(fail ? 1 : 0);
