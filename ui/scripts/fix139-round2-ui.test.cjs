// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Login card layout shift, InfoHint behind dialogs, model list position. Browserless contract + pure function test.
 * Usage: node scripts/fix139-round2-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

const read = (rel) => fs.readFileSync(path.resolve(__dirname, '..', rel), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-r2-'));
const load = (rel) => {
  const out = path.join(tmp, path.basename(rel).replace(/\.ts$/, '.js'));
  fs.writeFileSync(out, ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText);
  return require(out);
};

// --- 1. login card ---
const showcase = read('src/components/auth/LoginShowcase.tsx');
const login = read('src/app/login/page.tsx');

test('vitrin: küp next/dynamic (parça gelene dek null) değil, durağan panel yerinde kalır', () => {
  assert.ok(!/from 'next\/dynamic'/.test(showcase), 'next/dynamic geri gelmesin: yüklenirken null çizer, sol panel kaybolur');
  assert.match(showcase, /import\('\.\/LoginCube'\)\.then\(/);
  assert.match(showcase, /setCube\(\(\) => m\.default\)/);
  assert.match(showcase, /if \(Cube\) return <Cube /);
});

test('giriş sayfası: Suspense/useSearchParams yok (ilk çizim gerçek yerleşim), sorgu bağlanınca okunur', () => {
  assert.ok(!/useSearchParams\(|<Suspense|import [^;]*Suspense/.test(login));
  assert.match(login, /new URLSearchParams\(window\.location\.search\)/);
  assert.match(login, /searchParams\.get\('reason'\) === 'idle'/);
  assert.match(login, /safeRedirect\(searchParams\.get\('redirect'\)\)/);
});

test('giriş yolunun yüklenme çerçevesi kök iskeleti değil, giriş yerleşimiyle aynı ölçülerde', () => {
  const lf = read('src/app/login/loading.tsx');
  assert.ok(!/RouteSkeleton/.test(lf));
  assert.match(lf, /lg:w-\[480px\] xl:w-\[540px\] lg:shrink-0/);
  assert.match(login, /lg:w-\[480px\] xl:w-\[540px\] lg:shrink-0/, 'ölçüler giriş sayfasıyla aynı kalmalı');
  assert.match(showcase, /hidden min-h-screen flex-1[^"]*lg:flex/);
  assert.match(lf, /hidden min-h-screen flex-1[^"]*lg:block/);
});

test('slogan ve üç adım ilk çizimde hazır (efektle doldurulmaz)', () => {
  assert.ok(!/setTagline|setSteps/.test(login));
  assert.match(login, /const tagline = translateIn\(locale, 'login\.brand\.tagline'\)/);
});

test('oturumsuz derin bağlantı: yönlendirme sorguyu (?tab=) da taşır', () => {
  const shell = read('src/components/AppShell.tsx');
  assert.match(shell, /encodeURIComponent\(pathname \+ search\)/);
  assert.match(shell, /window\.location\.search/);
});

// --- 2. InfoHint on the top layer ---
const hint = read('src/components/ui/InfoHint.tsx');
test('InfoHint: üst katman (popover=manual + showPopover) ve her diyalogdan yüksek yedek z-index', () => {
  assert.match(hint, /popover: 'manual'/);
  assert.match(hint, /el\.showPopover\(\)/);
  assert.match(hint, /el\.hidePopover\(\)/);
  // Fallback layer: the z-popover token (tailwind.config.ts).
  assert.match(hint.slice(hint.indexOf('data-info-content')), /\bz-popover\b/);
  const z = /\bpopover:\s*"(\d+)"/.exec(fs.readFileSync(path.join(__dirname, '..', 'tailwind.config.ts'), 'utf8'));
  assert.ok(z && Number(z[1]) > 100000, 'yedek z-index turdan (100000) büyük olmalı');
});
test('InfoHint: üst katman efekti ölçüden (reposition) ÖNCE tanımlı', () => {
  assert.ok(hint.indexOf('showPopover') < hint.indexOf('if (open) reposition();'));
});
test('hiçbir yer yerel <datalist> ile model listesi açmıyor (LLM paneli)', () => {
  assert.ok(!/<datalist/.test(read('src/components/threats/LLMProvidersPanel.tsx')));
  assert.match(read('src/components/threats/LLMProvidersPanel.tsx'), /<ComboInput /);
});

// --- 3. list position (pure function) ---
const { computeListPlacement } = load('src/lib/listPlacement.ts');
const vp = { w: 1440, h: 900 };
test('liste alanın altına, alanla aynı genişlikte açılır', () => {
  const r = computeListPlacement({ top: 395, bottom: 427, left: 289, width: 732 }, 900, vp);
  assert.equal(r.side, 'bottom');
  assert.equal(r.left, 289);
  assert.equal(r.width, 732);
  assert.equal(r.top, 427 + 4);
  assert.ok(r.top + r.maxHeight <= vp.h - 8, 'pencere altına taşmaz');
  assert.ok(r.maxHeight <= 280);
});
test('altta yer yoksa yukarı döner ve alanın üstüne yapışık kalır', () => {
  const r = computeListPlacement({ top: 760, bottom: 792, left: 100, width: 400 }, 900, { w: 1440, h: 820 });
  assert.equal(r.side, 'top');
  assert.equal(r.top + r.maxHeight, 760 - 4, 'listenin alt kenarı alanın üst kenarının hemen üstünde');
});
test('kısa liste yukarıda alana yapışık (boşluk bırakmaz)', () => {
  const r = computeListPlacement({ top: 760, bottom: 792, left: 100, width: 400 }, 40, { w: 1440, h: 820 });
  assert.equal(r.side, 'top');
  assert.equal(r.top + r.maxHeight, 760 - 4);
  assert.equal(r.maxHeight, 42);
});
test('dar pencerede yatay taşmaz; çok az yerde bile en az 48 px (içte kayar)', () => {
  const r = computeListPlacement({ top: 100, bottom: 132, left: 1300, width: 500 }, 900, { w: 1440, h: 300 });
  assert.ok(r.left + r.width <= 1440 - 8 && r.left >= 8);
  assert.ok(r.maxHeight >= 48);
});

console.log(`${passed} tests passed`);
