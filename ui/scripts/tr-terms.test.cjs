#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Turkish UI terminology standard: no banned forms may remain in the TR dictionaries.
//   - the "test" verb forms are replaced by the standard Turkish "try/probe" term (instead of "test it", "Test", "Try", "Test connection")
//   - the standard dismiss word replaces "Cancel" everywhere (button, state "cancelled", "cancel it"): no "iptal" except REVOKING a key/token/link/record
//     (owner decision Dec 9 2026: no exception for a stopped job). Revoke cases are listed in ALLOW_KEYS / REVOKE_PHRASES with their reason.
//   - "Enabled / Disabled" for on-off state (instead of Active/On/Passive/Off)
//   - the standard term for "Column" (instead of its alternative spellings) and for "Collector" (instead of its variants)
//   - the standard term for "time zone" (the setting is named with the "display time zone" form; see docs/ux/TR_TERMS_2.0.139.md)
//   - one word for "policy" (the majority form; the less used synonym is banned)
// Deliberate exceptions are in ALLOW_KEYS (key path) and ALLOW_PHRASES (phrase) below; before adding a new exception, write down its justification.
// Usage: node scripts/tr-terms.test.cjs            (TR dictionaries only; exit 1 on violation)
//        node scripts/tr-terms.test.cjs --list     (also prints every allowed exception)
'use strict';
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const monorepo = require('./lib/monorepo.cjs');

const DICT = path.join(__dirname, '..', 'src', 'i18n', 'dictionaries');
const LIST = process.argv.includes('--list');

// ---- banned forms: [rule, regex] (searched inside the value, with a Unicode letter boundary)
const L = '\\p{L}';
const RULES = [
  ['test→sına', new RegExp(`(?<![${L}_./\\[-])(test|Test|TEST)(?![_*${L}])|(?<![${L}_./-])(test|Test)(i|in|ini|e|i̇|ler|leri)?(?=[\\s.,;:!?)”"'\\]]|$)|(?<!${L})[Tt]est (et|ed[iı]l|edin|ediliyor|edildi|edilmedi|sonuc|giriş|e-posta|bildirim|sorgu|hatas)`, 'u')],
  ['dene→sına', new RegExp(`(?<!(?:[Tt]ekrar|[Yy]eniden|sonra) )(?<!${L})(Dene|dene)(?!${L})|(?<!${L})Deneme olayı|deneme gönder|Bağlantıyı dene(?!${L})`, 'u')],
  ['İptal→Vazgeç', /[İi]ptal|İPTAL/u],
  ['Aktif/Pasif→Etkin/Devre dışı', new RegExp(`(?<!${L})(Aktif|aktif|AKTİF|Pasif|pasif|PASİF)(?!${L})`, 'u')],
  ['Açık/Kapalı→Etkin/Devre dışı', new RegExp(`^(Açık|açık|Kapalı|kapalı)$|(?<!${L})(Açıkken|açıkken|Kapalıyken|kapalıyken|kapalıysa|Kapalıysa|kapalıdır|kapalıydı)(?!${L})|[Vv]arsayılan:? (kapalı|KAPALI)|= kapalı|\\((kapalı|açık)\\)`, 'u')],
  ['Kolon→Sütun', new RegExp(`(?<!${L})(Kolon|kolon|KOLON)`, 'u')],
  ['zaman dilimi/ekran saat dilimi→saat dilimi', new RegExp(`(?<!${L})([Zz]aman dilim|[Ee]kran saat dilim)`, 'u')],
  ['ilke→politika', new RegExp(`(?<!${L})[İi]lke(?:si|sini|siyle|sinde|ler|leri|yi|nin|ye)?(?!${L})`, 'u')],
  ['Kollektör/Toplayıcı/Collector→Kolektör', new RegExp(`(?<!${L})([Kk]ollektör|KOLLEKTÖR|[Tt]oplayıcı|Collector|collector)`, 'u')],
];

// Rules not applied to the two alert-text files below: the policy-term rule is checked over EVERY Go server string instead (sweep further down).
const DICT_ONLY_RULES = new Set(['ilke→politika']);
// Rules swept over all string literals of the Go server sources (cmd/control-plane, tests excluded): the server already follows them everywhere.
const SERVER_WIDE_RULES = new Set(['ilke→politika', 'İptal→Vazgeç']);
// Go server strings that keep "iptal" because the thing is REVOKED (key, session, record), not a job given up on (owner decision Dec 9: the dismiss word for everything else).
const REVOKE_PHRASES = [
  [/iptal kaydıyla iptal edilemez|iptal kayd[ıi]\S*/u, 'imza anahtarı iptal kaydı (revoke record)'],
  [/ya da iptal edilmiş|anahtar \(%s\) iptal edilmiş|Oturum iptal edilemedi/u, 'anahtar/oturum iptali (revoke)'],
  [/\(imzalayan|iptal listesi/u, 'revoke listesi'],
];
// Files that keep earlier wording on purpose: released texts the upgrade recognises and replaces (they must match byte for byte).
const SERVER_WIDE_SKIP = new Set(['internal/api/assurance_alert_rule_texts.go']);

// ---- deliberate exceptions: key path (without file name, from the dictionary root) -> reason
const ALLOW_KEYS = {
  // The sentence the owner approved for the archive recommendation (Dec 9 2026): the Turkish word for "while down" says the node is not running, it is not a setting state
  'archiveMove.recoWitness': 'düğüm kapalıyken: düğüm çalışmıyor (ayar durumu değil); sahibin onayladığı cümle',
  // Passive: role of a cluster member (active/passive cluster), not an on-off state
  'assurance.sources.statuses.passive': 'pasif küme üyesi',
  'assurance.sources.passiveNoneHint': 'pasif küme üyesi',
  'assurance.sources.clusters.hint': 'etkin/pasif küme terimi',
  'assurance.sources.heartbeat.introHint': 'pasif küme üyesi',
  // Revoke (key/token/link made invalid) and an external system's own cancelled state are not "give up / dismiss": the word stays
  'assistant.mcp.enterpriseNote': 'MCP anahtarı iptali (revoke)',
  'assistant.mcp.revokeTitle': 'MCP anahtarı iptali (revoke)',
  'assistant.mcp.revoke': 'MCP anahtarı iptali (revoke)',
  'assistant.mcp.revoked': 'MCP anahtarı iptali (revoke)',
  'assistant.mcp.revokedDone': 'MCP anahtarı iptali (revoke)',
  'assistant.mcp.revokedGroup': 'MCP anahtarı iptali (revoke)',
  'auditActions.codes.mcp_key_revoked': 'MCP anahtarı iptali (revoke)',
  'actionLink.state.revoked': 'ignore bağlantısının iptali (revoke)',
  'actionLink.stateHelp.revoked': 'ignore bağlantısının iptali (revoke)',
  'patch.channel.err.channel_untrusted': 'imza anahtarı iptali (revoke)',
  'changes.src.approvedHint.servicenow': 'ServiceNow kaydının kendi "iptal edildi" durumu (dış sistem)',
  // Open/Closed: not a state, a different meaning
  'assurance.alerts.open': 'açık (çözülmemiş) alarm',
  'assurance.alerts.st.open': 'açık (çözülmemiş) alarm',
  'personTickets.filter.open': 'açık ticket',
  'personTickets.filter.closed': 'kapalı (kapanmış) ticket',
  'sidebarX.theme.light': 'açık tema',
  'dataPolicy.open': 'açık (maskesiz) veri politikası',
  'sensReview.policy.open': 'açık (maskesiz) veri politikası',
  'assurance.sources.down': 'bileşen çalışmıyor (kapalı)',
  'assurance.continuity.cluster.down': 'küme üyesi çalışmıyor (kapalı)',
  'guardHealth.state.down': 'Guardium birimi çalışmıyor (kapalı)',
  // Passive: Guardium S-TAP/UC running state (Guardium "Inactive"), not an on-off setting
  'guardHealth.reason.inactive': 'S-TAP/UC Guardium durumu (Inactive)',
  'guardHealth.reason.engines_partial': 'S-TAP/UC Guardium durumu',
  'guardHealth.short.inactive': 'S-TAP/UC Guardium durumu (Inactive)',
  'guardHealth.short.engines_partial': 'S-TAP/UC Guardium durumu',
  // Active: field/activity meaning
  'assurance.alerts.fActive': 'etkin alarm süzgeci = açık + onaylı alarmlar',
  'restore.scanOngoingBannerTitle': 'süren arşiv taraması',
  'revModal.latestBadge': 'yürürlükteki politika sürümü',
  'reportsUi.inline.col.current_db_user.label': 'Guardium alanı (current DB user)',
};
// Phrase exceptions: the part of a value containing this phrase is not checked (the phrase masks the banned word).
const ALLOW_PHRASES = [
  [/test_\*/u, 'kullanıcının yazdığı tablo adı örneği'],
  [/test (tablosu|satırları|kaynaklarındaki|ya da seyrek|ve seyrek|sınırı|ortamı)/u, 'test verisi/ortamı (ad), eylem değil'],
  [/\(yalnız test\)/u, 'yalnız test ortamı için seçenek'],
  [/\[TEST\]/u, 'bildirim konusundaki dil bağımsız [TEST] işareti'],
  [/backtest/u, 'özgün terim (backtest)'],
  [/(?:[Tt]ekrar|[Yy]eniden) dene/u, 'yeniden deneme (retry)'],
  [/[Aa]ktif tarama|[Aa]ktif-aktif|[Ee]n aktif|aktif saat|Aktif (DB Kullanıcı|Veritabanı|Veritabanları|Cihazlar|İstemciler)/u, 'etkinlik/alan anlamı'],
  [/oturum açıksa/u, 'açık oturum'],
  [/Log toplayıcı|log toplayıcı/u, 'Vector günlük toplayıcısı (Guardium kolektörü değil)'],
  [/\{collector\}|\/services\/collector/u, 'yer tutucu / Splunk HEC yolu'],
  [/bu zaman diliminde kaydedilmiş/u, 'zaman aralığı (time window) anlamı, saat dilimi değil'],
];

function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, require);
  return m.exports.default || m.exports;
}

function* walk(obj, prefix) {
  for (const [k, v] of Object.entries(obj)) {
    const p = prefix ? `${prefix}.${k}` : k;
    if (typeof v === 'string') yield [p, v];
    else if (v && typeof v === 'object') yield* walk(v, p);
  }
}

function strip(value) {
  let s = value;
  for (const [re] of ALLOW_PHRASES) s = s.replace(new RegExp(re.source, 'gu'), ' ');
  return s;
}

const violations = [];
const allowed = [];
const files = fs.readdirSync(DICT).filter((f) => f.endsWith('.tr.ts')).sort();
for (const f of files) {
  const dict = load(path.join(DICT, f));
  for (const [key, value] of walk(dict, '')) {
    const checked = strip(value);
    for (const [rule, re] of RULES) {
      if (!re.test(checked)) continue;
      if (ALLOW_KEYS[key]) { allowed.push(`${f} ${key}: ${rule} (${ALLOW_KEYS[key]})`); continue; }
      violations.push(`${f} ${key} [${rule}]: ${value.length > 140 ? value.slice(0, 140) + '…' : value}`);
    }
  }
}
// ---- server texts: Turkish rule/alarm type texts shown in the UI live in the Go source, not in the dictionary.
// Double-quoted strings containing Turkish letters in those files are checked with the same rules (comment lines excluded).
const SERVER_ROOT = path.join(__dirname, '..', '..', 'cmd', 'control-plane');
const SERVER_FILES = [
  'internal/api/assurance_alert_catalog.go',
  'internal/api/assurance_alert_rules.go',
];
const SERVER_ALLOW_PHRASES = [
  [/toplayıcının koptuğu/u, 'genel log toplayıcısı (Guardium kolektörü değil; terim belgesi, sahip sorusu 2)'],
  [/(?:UC|Connector)(?: en az \{min_minutes\} dakikadır)? pasif(?: ya da kısmen pasif)?/u, 'Guardium S-TAP/UC "Inactive" durumu (terim belgesi, sahip sorusu 1)'],
];
let serverStrings = 0;
if (!monorepo.available) monorepo.skip('server-side Turkish alert texts follow the term standard');
for (const rel of monorepo.available ? SERVER_FILES : []) {
  const file = path.join(SERVER_ROOT, rel);
  if (!fs.existsSync(file)) { violations.push(`sunucu dosyası yok: ${rel}`); continue; }
  fs.readFileSync(file, 'utf8').split('\n').forEach((line, i) => {
    if (/^\s*\/\//.test(line)) return;
    for (const m of line.matchAll(/"((?:[^"\\]|\\.)*)"/g)) {
      const value = m[1];
      if (!/[çğıöşüÇĞİÖŞÜ]/u.test(value)) continue; // only Turkish text (the English counterpart is on the same line)
      serverStrings++;
      let checked = strip(value);
      for (const [re] of SERVER_ALLOW_PHRASES) checked = checked.replace(new RegExp(re.source, 'gu'), ' ');
      for (const [rule, re] of RULES) {
        if (DICT_ONLY_RULES.has(rule)) continue;
        if (re.test(checked)) violations.push(`${rel}:${i + 1} [${rule}]: ${value.length > 140 ? value.slice(0, 140) + '…' : value}`);
      }
    }
  });
}
if (monorepo.available && serverStrings === 0) violations.push('sunucu dosyalarında Türkçe dize bulunamadı (betik dosyaları okuyamıyor)');

// String literals (double-quoted and raw) of a Go source, comments skipped; yields [line, value].
function* goStrings(src) {
  let i = 0, line = 1;
  while (i < src.length) {
    const c = src[i];
    if (c === '\n') { line++; i++; continue; }
    if (c === '/' && src[i + 1] === '/') { while (i < src.length && src[i] !== '\n') i++; continue; }
    if (c === '/' && src[i + 1] === '*') { const e = src.indexOf('*/', i + 2); const end = e < 0 ? src.length : e + 2; line += (src.slice(i, end).match(/\n/g) || []).length; i = end; continue; }
    if (c === "'") { i++; while (i < src.length && src[i] !== "'") { if (src[i] === '\\') i++; i++; } i++; continue; }
    if (c === '"' || c === '`') {
      const start = line; let j = i + 1, v = '';
      while (j < src.length && src[j] !== c) {
        if (c === '"' && src[j] === '\\') { v += src[j] + src[j + 1]; j += 2; continue; }
        if (src[j] === '\n') line++;
        v += src[j]; j++;
      }
      yield [start, v];
      i = j + 1; continue;
    }
    i++;
  }
}
let serverWideFiles = 0;
if (monorepo.available) {
  (function sweep(dir) {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) { if (e.name !== 'vendor' && e.name !== 'testdata' && !e.name.startsWith('.')) sweep(p); continue; }
      if (!e.name.endsWith('.go') || e.name.endsWith('_test.go') || SERVER_WIDE_SKIP.has(path.relative(SERVER_ROOT, p))) continue;
      serverWideFiles++;
      for (const [ln, value] of goStrings(fs.readFileSync(p, 'utf8'))) {
        for (const [rule, re] of RULES) {
          let v = value;
          if (rule === 'İptal→Vazgeç') for (const [pr] of REVOKE_PHRASES) v = v.replace(new RegExp(pr.source, 'gu'), ' ');
          if (SERVER_WIDE_RULES.has(rule) && re.test(v)) violations.push(`${path.relative(SERVER_ROOT, p)}:${ln} [${rule}]: ${value.length > 140 ? value.slice(0, 140) + '…' : value}`);
        }
      }
    }
  })(SERVER_ROOT);
  if (serverWideFiles < 100) violations.push(`sunucu taraması yalnız ${serverWideFiles} Go dosyası buldu`);
}

// ---- other user-visible Turkish texts outside the dictionaries (updater message map, web installer): same rule, line by line.
for (const rel of ['ui/src/lib/updaterText.ts', 'scripts/installer/web/i18n.js']) {
  const file = path.join(__dirname, '..', '..', rel);
  if (!fs.existsSync(file)) { if (monorepo.available) violations.push(`dosya yok: ${rel}`); continue; }
  fs.readFileSync(file, 'utf8').split('\n').forEach((line, i) => {
    if (/^\s*\/\//.test(line)) return;
    let v = line;
    for (const [pr] of REVOKE_PHRASES) v = v.replace(new RegExp(pr.source, 'gu'), ' ');
    v = v.replace(/anahtarı iptal edilmiş\./u, ' ').replace(/İptal kaydı okunamadı/u, ' ');
    if (/[İi]ptal|İPTAL/u.test(v)) violations.push(`${rel}:${i + 1} [İptal→Vazgeç]: ${line.trim().slice(0, 140)}`);
  });
}

if (LIST) for (const a of allowed) console.log('ALLOW', a);
// Every ALLOW_KEYS entry must still point to an existing key (no stale exceptions remain).
const allKeys = new Set();
for (const f of files) for (const [k] of walk(load(path.join(DICT, f)), '')) allKeys.add(k);
const stale = Object.keys(ALLOW_KEYS).filter((k) => !allKeys.has(k));
for (const k of stale) violations.push(`ALLOW_KEYS bayat: ${k} sözlükte yok`);
if (violations.length) {
  console.error(`FAIL tr-terms: ${violations.length} ihlal`);
  for (const v of violations) console.error('  ' + v);
  process.exit(1);
}
console.log(`PASS tr-terms: ${files.length} TR sözlüğü + ${SERVER_FILES.length} sunucu dosyası (${serverStrings} Türkçe dize) + ${serverWideFiles} Go dosyasında ${[...SERVER_WIDE_RULES].join(', ')}, yasaklı biçim yok (${allowed.length} bilinçli istisna)`);
