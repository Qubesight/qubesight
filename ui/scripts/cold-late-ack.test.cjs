// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Immutable archive: admin acknowledgement of late rows ("complete the archive with these N rows"). Browserless contract tests:
 * confirmation dialog (N rows, days, blocks, mandatory note, warning), admin-only button, API path, bilingual dictionaries, audit action names,
 * the persistent record line ("N late rows locked at time T by X"), the violation closing only through acknowledgement (no way to close without the button).
 * Usage: node scripts/cold-late-ack.test.cjs */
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
const dictKey = (k) => k; // root of the dictionaries is { assurance: {...} }

test('onay iletişim kutusu: N satır, gün, blok, uyarı ve zorunlu not; not boşken onay düğmesi kapalı', () => {
  for (const id of ['coldtier-late-dialog', 'coldtier-late-dialog-rows', 'coldtier-late-dialog-day', 'coldtier-late-dialog-block', 'coldtier-late-dialog-warning', 'coldtier-late-confirm', 'coldtier-late-cancel']) {
    assert.ok(panel.includes(`data-testid="${id}"`) || panel.includes(`testId="${id}"`) || panel.includes(`testId: '${id}'`), id);
  }
  assert.match(panel, /disabled=\{!canClose \|\| !note\.trim\(\)\}/, 'not zorunlu ve yalnız yönetici');
  assert.ok(panel.includes('fmtNum(v.extra)'), 'satır sayısı gösterilir');
  assert.ok(panel.includes('expected_rows: v.extra'), 'istek, iletişim kutusunda gösterilen sayıyı gönderir (sunucu eşleşmesini ister)');
  assert.ok(panel.includes("expected_digest: v.digest ?? ''"), 'istek, gösterilen KÜMENİN özetini gönderir (sunucu sayıyı değil kümeyi sabitler)');
});

test('istek POST late/complete; kapsam gün ihlalinde gün, blok ihlalinde blok', () => {
  assert.ok(panel.includes('`${COLD_BASE}/late/complete`') && panel.includes("'POST'"));
  const fn = panel.slice(panel.indexOf('export function completeScope'), panel.indexOf('/** Record mode label'));
  const js = ts.transpileModule(fn, { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', js + '\nmodule.exports = completeScope;')(m, m.exports);
  assert.deepEqual(m.exports({ kind: 'day', block_start: '2026-09-07T00:00:00Z' }), { scope: 'day', day: '20260907', blockStart: '', kind: '' });
  assert.deepEqual(m.exports({ kind: 'fin', block_start: '2026-12-02T14:00:00Z' }), { scope: 'block', day: '', blockStart: '2026-12-02T14:00:00Z', kind: 'fin' });
});

test('düğme yalnız yönetici (admin) ve yalnız tamamlanabilir ihlalde; bekleyen/başarısız istek gösterilir', () => {
  assert.match(page, /<ArchiveTab canVerify=\{role === 'admin'\}/);
  assert.match(tab, /canComplete=\{canVerify\}/);
  // The decision actions sit in the violation row's menu: only a completable violation without a pending request gets them, only for admins.
  assert.match(tab, /if \(v\.completable && !pending\) \{/);
  assert.match(tab, /if \(canComplete\) items\.push\(\{[^\n]*testId: 'coldtier-complete-open'/);
  assert.ok(tab.includes('!canComplete && !pending') && tab.includes('assurance.coldtier.late.adminOnly'));
  assert.ok(tab.includes("v.ack_status === 'requested' || v.ack_status === 'running'") && tab.includes("v.ack_status === 'failed'"));
  assert.ok(types.includes('completable?: boolean') && types.includes('ack_status?:'));
});

test('ihlali istemci tarafında kapatan bir yol yok: ihlal listesi yalnız sunucu durumundan gelir, tek yazma çağrısı late/complete', () => {
  const writes = (panel + tab).match(/apiCall(Raw)?\(\s*'(POST|PUT|DELETE|PATCH)'[^)]*/g) || [];
  const late = writes.filter((w) => w.includes('/late/complete'));
  assert.equal(late.length, 1);
  assert.ok(!/violations[^;\n]*\.filter|setViolations|splice\(/.test(tab), 'ihlal listesi yerelde değiştirilmez');
});

test('kalıcı kayıt satırı: "N geç satır T anında X tarafından kilitlendi", kip etiketi, günler, doğrulama çıktısı için tipler', () => {
  // The record is a table row: N rows, locked at T, by X (grouped by mode and locker).
  assert.ok(panel.includes('fmtNum(r.rows)') && panel.includes('by(r.locked_by)') && panel.includes("t('assurance.coldtier.late.colLocked')"));
  assert.ok(panel.includes('coldtier-late-record') && panel.includes('lateModeKey(r.mode)'));
  assert.ok(types.includes('late_records?: ColdLateRecord[]') && types.includes('late?: ColdLateInfo'));
  assert.ok(types.includes("'auto' | 'acknowledged' | 'earlier_build'"));
});

test('aktarım beklemesi nedeniyle, hatalar ve bekleyenler durumda görünür', () => {
  for (const id of ['coldtier-late-hold', 'coldtier-late-errors', 'coldtier-late-holds', 'coldtier-late-awaiting', 'coldtier-late-pending']) assert.ok(panel.includes(`data-testid="${id}"`) || panel.includes(`testId="${id}"`), id);
  assert.ok(panel.includes('late.hold.reason_en || late.hold.reason') && panel.includes('late.hold.scope_en || late.hold.scope'), 'bekleme nedeni ve kapsamı iki dilde');
  assert.ok(panel.includes('i.message_en || i.message'), 'hata/bekleme iletisi sunucunun iki dilli alanından seçilir (ham karışık metin yok)');
});

test('kullanılan her sözlük anahtarı TR ve EN\'de var, boş değil ve iki dilde aynı değil; yer tutucular eşit', () => {
  const used = new Set();
  for (const src of [panel, tab]) for (const m of src.matchAll(/t\(\s*[`']([^`']*)[`']/g)) used.add(m[1]);
  const keys = [...used].filter((k) => k.startsWith('assurance.coldtier.late'));
  assert.ok(keys.length >= 15, `anahtar sayısı ${keys.length}`);
  // The "...One" keys selected by pluralKey (English "1 row" / "N rows") also exist in both languages.
  for (const base of ['complete', 'awaiting', 'pending', 'total', 'record', 'dialog.title', 'dialog.confirm', 'accept.button', 'accept.title', 'accept.confirm', 'exception', 'exceptionsTotal']) {
    for (const lang of [en, tr]) {
      assert.ok(typeof get(lang, `assurance.coldtier.late.${base}`) === 'string', base);
      assert.ok(typeof get(lang, `assurance.coldtier.late.${base}One`) === 'string', `${base}One`);
    }
  }
  const dyn = ['assurance.coldtier.late.mode.', 'assurance.coldtier.late.scope.', 'assurance.coldtier.late.ack.'];
  const expand = (k) => (k.includes('${') ? [] : [k]);
  const all = new Set(keys.flatMap(expand));
  for (const [pre, subs] of [[dyn[0], ['auto', 'acknowledged', 'earlier_build']], [dyn[1], ['day', 'block']], [dyn[2], ['pending', 'failed', 'expired']]]) subs.forEach((s) => all.add(pre + s));
  for (const k of all) {
    const a = get(en, dictKey(k));
    const b = get(tr, dictKey(k));
    assert.ok(typeof a === 'string' && a.trim(), `EN ${k}`);
    assert.ok(typeof b === 'string' && b.trim(), `TR ${k}`);
    assert.notEqual(a, b, `iki dilde aynı metin: ${k}`);
    const ph = (s) => [...s.matchAll(/\{(\w+)\}/g)].map((x) => x[1]).sort().join(',');
    assert.equal(ph(a), ph(b), `yer tutucular: ${k}`);
  }
  // The confirmation text contains "N rows" and the mandatory note.
  assert.match(get(en, 'assurance.coldtier.late.dialog.title'), /\{n\}/);
  assert.match(get(tr, 'assurance.coldtier.late.record'), /\{n\}.*\{at\}.*\{by\}/);
  assert.match(get(en, 'assurance.coldtier.late.record'), /\{n\}.*\{at\}.*\{by\}/);
});

test('yeni denetim işlem adları TR ve EN\'de okunur', () => {
  const find = (o, key) => {
    if (!o || typeof o !== 'object') return undefined;
    if (typeof o[key] === 'string') return o[key];
    for (const v of Object.values(o)) { const r = find(v, key); if (r) return r; }
    return undefined;
  };
  for (const a of ['cold_late_rows_locked', 'cold_late_completion_requested', 'cold_late_completion_failed', 'cold_violation_cleared']) {
    const e = find(auEn, a);
    const t2 = find(auTr, a);
    assert.ok(e && !/_/.test(e), `EN ${a}`);
    assert.ok(t2 && !/_/.test(t2), `TR ${a}`);
    assert.notEqual(e, t2, a);
  }
});

test('düğme metni çoğulu seçer: 1 satır / N satır (İngilizce "1 row"/"N rows"), Türkçe karşılığı da var', () => {
  const m = /export const pluralKey = [^\n]+/.exec(panel)[0];
  const js = ts.transpileModule(m, { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const mod = { exports: {} };
  new Function('module', 'exports', js + '\nmodule.exports = pluralKey;')(mod, mod.exports);
  assert.equal(mod.exports('k', 1), 'kOne');
  assert.equal(mod.exports('k', 0), 'k');
  assert.equal(mod.exports('k', 2), 'k');
  assert.match(get(en, 'assurance.coldtier.late.completeOne'), /\b1 row\b(?!s)/);
  assert.match(get(en, 'assurance.coldtier.late.complete'), /\{n\} rows/);
  assert.match(get(tr, 'assurance.coldtier.late.completeOne'), /\b1 satır/);
  assert.ok(tab.includes("pluralKey('assurance.coldtier.late.complete', v.extra)"), 'ihlal düğmesi çoğulu seçer');
  assert.ok(panel.includes("pluralKey('assurance.coldtier.late.dialog.confirm', v.extra)") && panel.includes("pluralKey('assurance.coldtier.late.dialog.title', v.extra)"));
});

test('iletişim kutusu OLAY gününü gösterir (alındığı günü değil): blok ihlalinde ihlalin days alanı', () => {
  const fn = panel.slice(panel.indexOf('export function eventDays'), panel.indexOf('/** Sample rows'));
  const js = ts.transpileModule(fn + '\nmodule.exports = { eventDays, completeScope };', { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const mod = { exports: {} };
  const scopeSrc = panel.slice(panel.indexOf('export function completeScope'), panel.indexOf('/** Plural pick'));
  const scopeJs = ts.transpileModule(scopeSrc, { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  new Function('module', 'exports', scopeJs + '\n' + js)(mod, mod.exports);
  const { eventDays } = mod.exports;
  assert.deepEqual(eventDays({ kind: 'blk', block_start: '2026-12-02T14:00:00Z', days: ['20260907'] }), ['20260907']);
  assert.deepEqual(eventDays({ kind: 'day', block_start: '2026-09-07T00:00:00Z' }), ['20260907']);
  assert.deepEqual(eventDays({ kind: 'blk', block_start: '2026-12-02T14:00:00Z' }), ['20261202'], 'olay günü bilinmiyorsa blok günü');
  assert.ok(panel.includes('eventDays(v).map((d) => dayLabel(d))'));
  assert.ok(types.includes('days?: string[]') && types.includes('digest?: string'));
});

test('arşivlenmiş bir satırın yeni sürümü iletişim kutusunda öyle gösterilir', () => {
  assert.ok(panel.includes('s.newer_version') && panel.includes("assurance.coldtier.late.dialog.newerVersion") && panel.includes('coldtier-late-dialog-newer'));
  assert.ok(types.includes('newer_version?: boolean'));
  assert.match(get(en, 'assurance.coldtier.late.dialog.newerVersion'), /newer version of an already archived row/);
});

test('"bu satırlar olmadan mühürle": yalnız yönetici, not + açık onay kutusu zorunlu, API late/accept, gün ve blok kapsamı (acceptable)', () => {
  for (const id of ['coldtier-accept-dialog', 'coldtier-accept-warning', 'coldtier-accept-confirm', 'coldtier-accept-cancel', 'coldtier-accept-sure']) {
    assert.ok(panel.includes(`data-testid="${id}"`) || panel.includes(`testId="${id}"`) || panel.includes(`testId: '${id}'`), id);
  }
  assert.match(panel, /disabled=\{!canClose \|\| !note\.trim\(\) \|\| !sure\}/, 'not ve onay kutusu zorunlu');
  assert.ok(panel.includes('`${COLD_BASE}/late/accept`') && panel.includes('confirm: true') && panel.includes("expected_digest: v.digest ?? ''"));
  assert.match(tab, /if \(canComplete && v\.acceptable\) items\.push\(\{[^\n]*testId: 'coldtier-accept-open'/);
  assert.ok(types.includes('acceptable?: boolean') && types.includes('export interface ColdLateException') && types.includes('accepted_exceptions?: ColdLateException[] | null'));
  assert.ok(panel.includes('coldtier-late-exceptions') && panel.includes("rowTestId=\"coldtier-late-exception\""), 'kabul edilen istisnalar kalıcı kayıt olarak listelenir');
  assert.match(get(en, 'assurance.coldtier.late.accept.warning'), /stays on record permanently/);
  assert.match(get(tr, 'assurance.coldtier.late.accept.warning'), /kalıcı kayıtta durur/);
  // Extra write calls are admin-only paths: complete, accept and withdrawing a pending decision (late/exceptions/{id}/withdraw).
  const writes = (panel + tab).match(/apiCall(Raw)?\(\s*'(POST|PUT|DELETE|PATCH)',\s*`[^`]*`/g) || [];
  assert.deepEqual(writes.map((w) => w.match(/late\/(\w+)/)[1]).sort(), ['accept', 'complete', 'exceptions']);
  assert.ok(writes.filter((w) => w.includes('late/exceptions/')).every((w) => w.includes('/withdraw`')), 'karar uçlarından yalnız withdraw yazılır');
});

test('yeni denetim işlem adları (süresi dolan istek, kabul edilen istisna) TR ve EN\'de okunur', () => {
  const find = (o, key) => {
    if (!o || typeof o !== 'object') return undefined;
    if (typeof o[key] === 'string') return o[key];
    for (const v of Object.values(o)) { const r = find(v, key); if (r) return r; }
    return undefined;
  };
  for (const a of ['cold_late_completion_expired', 'cold_late_rows_accepted_exception']) {
    const e = find(auEn, a);
    const t2 = find(auTr, a);
    assert.ok(e && !/_/.test(e) && t2 && !/_/.test(t2) && e !== t2, a);
  }
});

test('karar kilitli karantinaya gider: kapsam (gün/blok) gönderilir, durum etiketleri iki dilde, indirme bağlantısı yalnız yönetici, "N more" sayacı', () => {
  // The accept request sends the scope of the violation (days or block): a block violation can also be decided.
  assert.ok(/late\/accept`, \{\s*scope: sc\.scope,\s*day: sc\.day,\s*block_start: sc\.blockStart,\s*kind: sc\.kind,/.test(panel), 'kabul isteği kapsamı taşır');
  // Status label: only a sealed decision is valid; pending/rejected/old/superseded decisions have separate labels.
  const fn = panel.slice(panel.indexOf('export const exceptionStateKey'), panel.indexOf('/** Withdraw a pending'));
  const js = ts.transpileModule(fn + '\nmodule.exports = exceptionStateKey;', { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', js)(m, m.exports);
  const key = m.exports;
  assert.equal(key({ state: 'sealed', superseded: false }), 'assurance.coldtier.late.exceptionState.sealed');
  assert.equal(key({ state: 'sealed', superseded: true }), 'assurance.coldtier.late.exceptionState.superseded');
  assert.equal(key({ state: 'pending' }), 'assurance.coldtier.late.exceptionState.pending');
  assert.equal(key({ state: 'refused' }), 'assurance.coldtier.late.exceptionState.refused');
  assert.equal(key({ state: 'withdrawn' }), 'assurance.coldtier.late.exceptionState.withdrawn');
  assert.equal(key({}), 'assurance.coldtier.late.exceptionState.legacy');
  for (const st of ['sealed', 'pending', 'refused', 'legacy', 'superseded', 'withdrawn']) {
    const a = get(en, `assurance.coldtier.late.exceptionState.${st}`);
    const b = get(tr, `assurance.coldtier.late.exceptionState.${st}`);
    assert.ok(typeof a === 'string' && a.trim() && typeof b === 'string' && b.trim() && a !== b, st);
  }
  for (const k of ['exceptionDownload', 'exceptionDownloadPart', 'exceptionsMore', 'exceptionsPending', 'exceptionsPendingOne']) {
    assert.ok(typeof get(en, `assurance.coldtier.late.${k}`) === 'string' && typeof get(tr, `assurance.coldtier.late.${k}`) === 'string', k);
  }
  // The download link is for admins only and only for a locked (valid) decision; path late/exceptions/{id}/rows.
  assert.ok(panel.includes('if (isAdmin && x.sealed) {') && panel.includes('/late/exceptions/${x.id}/rows?part=${f.part}') && panel.includes('coldtier-late-exception-download'));
  assert.ok(tab.includes('<LateRowsPanel st={st} isAdmin={isAdmin}'), 'yönetici bilgisi sayfadan gelir (SIKI isAdmin, canVerify değil)');
  // The remaining decision count (the server's FULL counter) is shown; the pending decision warning is shown.
  assert.ok(panel.includes('coldtier-late-exceptions-more') && panel.includes('late.exceptions_more') && panel.includes('coldtier-late-exceptions-pending'));
  assert.ok(types.includes('exceptions_more?: number') && types.includes('pending_exceptions?: number') && types.includes("state?: 'legacy' | 'pending' | 'sealed' | 'refused' | 'withdrawn'") && types.includes('files?:'));
  assert.match(get(en, 'assurance.coldtier.late.accept.warning'), /locked quarantine/);
  assert.match(get(tr, 'assurance.coldtier.late.accept.warning'), /kilitli karantina/);
  for (const a of ['cold_late_quarantine_sealed', 'cold_late_quarantine_refused', 'cold_late_quarantine_superseded', 'cold_late_quarantine_downloaded']) {
    const find = (o, k) => (o && typeof o === 'object' ? (typeof o[k] === 'string' ? o[k] : Object.values(o).map((v) => find(v, k)).find(Boolean)) : undefined);
    const e = find(auEn, a), t2 = find(auTr, a);
    assert.ok(e && t2 && !/_/.test(e) && !/_/.test(t2) && e !== t2, a);
  }
});

test('earlier-build record note is translated, not the English migration text', () => {
  assert.match(panel, /r\.mode === 'earlier_build' && r\.locked_by === 'earlier build' \? t\('assurance\.coldtier\.late\.earlierNote'\)/);
  assert.ok(get(en, 'assurance.coldtier.late.earlierNote') && get(tr, 'assurance.coldtier.late.earlierNote'));
  assert.notEqual(get(en, 'assurance.coldtier.late.earlierNote'), get(tr, 'assurance.coldtier.late.earlierNote'));
});

console.log(`${passed} geçti`);
