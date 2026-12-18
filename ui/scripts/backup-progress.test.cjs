#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// The progress line of a running ClickHouse backup/restore and the text of a failed one (components/assurance/continuity/backupProgress.ts): counters when known, elapsed time
// against the hard cap, and the "stopped at the deadline, the destination is in state X" outcome rendered from the CODES the server records (error_kind, stop_reason,
// destination, may_still_run) in both languages, never from a stored English sentence. The codes are checked against the Go side so that a new kind cannot go unrendered.
'use strict';
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m._compile(out, file);
  return m.exports;
}
const helper = load(path.join(src, 'components/assurance/continuity/backupProgress.ts'));
const dicts = { tr: load(path.join(src, 'i18n/dictionaries/assurance.tr.ts')).default, en: load(path.join(src, 'i18n/dictionaries/assurance.en.ts')).default };
const get = (d, key) => key.split('.').reduce((o, k) => (o == null ? undefined : o[k]), d);
const tr = (lang) => (key, params) => {
  const v = get(dicts[lang], key);
  assert.strictEqual(typeof v, 'string', `${lang}: missing key ${key}`);
  return v.replace(/\{(\w+)\}/g, (_, k) => (params && k in params ? params[k] : `{${k}}`));
};
const fmt = { bytes: (n) => `${n}B`, num: (n) => String(n), dur: (s) => (s ? `${s}s` : '—') };

// readProgress
assert.strictEqual(helper.readProgress(null), null);
assert.strictEqual(helper.readProgress({}), null);
assert.strictEqual(helper.readProgress({ progress: 'x' }), null);
const p = helper.readProgress({ progress: { status: 'CREATING_BACKUP', files: 12, bytes: 3000, elapsed_s: 600, cap_s: 43200, updated_at: '2026-12-15T01:00:00Z', junk: 1 } });
assert.deepStrictEqual({ ...p }, { status: 'CREATING_BACKUP', files: 12, bytes: 3000, filesRead: 0, bytesRead: 0, elapsedS: 600, capS: 43200, updatedAt: '2026-12-15T01:00:00Z', table: '', tableNo: 0, tablesTotal: 0 });
assert.strictEqual(helper.readProgress({ progress: { files: -4, bytes: 'a' } }).files, 0, 'a negative or non-numeric counter is unknown');

for (const lang of ['en', 'tr']) {
  const t = tr(lang);
  const line = helper.progressLine(p, t, fmt);
  assert.ok(line.includes('12') && line.includes('3000B') && line.includes('600s') && line.includes('43200s'), `${lang}: counters and cap in the line: ${line}`);
  assert.ok(!/\{\w+\}/.test(line), `${lang}: a placeholder is left: ${line}`);
  // an older run (no cap) and a run without counters still give a line
  assert.ok(helper.progressLine({ ...p, capS: 0 }, t, fmt).includes('600s'));
  assert.ok(!helper.progressLine({ ...p, capS: 0 }, t, fmt).includes('43200'));
  const none = helper.progressLine({ status: '', files: 0, bytes: 0, filesRead: 0, bytesRead: 0, elapsedS: 0, capS: 0, updatedAt: '', table: '', tableNo: 0, tablesTotal: 0 }, t, fmt);
  assert.ok(none.length > 0 && !/\{\w+\}/.test(none), `${lang}: no counters yet: ${none}`);
  // restore counters
  const rl = helper.progressLine({ ...p, files: 0, bytes: 0, filesRead: 5, bytesRead: 9 }, t, fmt);
  assert.ok(rl.includes('5') && rl.includes('9B'), `${lang}: restore counters: ${rl}`);
}
// RESTORE of several tables (verification restores, the disaster restore): the table and its place come first, in both languages, from the record the server writes
{
  const rp = helper.readProgress({ progress: { status: 'RESTORING', files_read: 5, bytes_read: 9, elapsed_s: 30, cap_s: 3600, table: 'events', table_no: 3, tables_total: 17 } });
  assert.deepStrictEqual([rp.table, rp.tableNo, rp.tablesTotal], ['events', 3, 17]);
  const en = helper.progressLine(rp, tr('en'), fmt);
  const trl = helper.progressLine(rp, tr('tr'), fmt);
  assert.ok(en.startsWith('table 3/17: events · ') && en.includes('5 files read') && en.includes('9B read'), en);
  assert.ok(trl.startsWith('tablo 3/17: events · ') && trl.includes('5 dosya okundu'), trl);
  const one = helper.readProgress({ progress: { status: 'RESTORING', table: 'events', elapsed_s: 5 } });
  assert.ok(helper.progressLine(one, tr('en'), fmt).startsWith('table events'), 'a table without a place');
  assert.ok(helper.progressLine(one, tr('tr'), fmt).startsWith('tablo events'));
  // the keys the server writes for it (api: chRestoreProgress)
  const goFile2 = path.resolve(__dirname, '..', '..', 'cmd/control-plane/internal/api/assurance_backup_ch_async.go');
  if (fs.existsSync(goFile2)) {
    const go2 = fs.readFileSync(goFile2, 'utf8');
    for (const k of ['table', 'table_no', 'tables_total']) assert.ok(go2.includes(`"${k}"`), `${k} is written by the server`);
  }
  // an older run (no table keys) keeps its line
  assert.ok(!helper.progressLine(helper.readProgress({ progress: { status: 'X', files: 1, elapsed_s: 1 } }), tr('en'), fmt).includes('table'));
}
// the Turkish line is Turkish (not the English template)
assert.notStrictEqual(helper.progressLine(p, tr('tr'), fmt), helper.progressLine(p, tr('en'), fmt));

// failureLines: every kind x reason x destination renders in both languages, with no placeholder left and a different text per language
const KINDS = ['not_submitted', 'submit', 'failed', 'stopped', 'unconfirmed', 'lost'];
const REASONS = ['deadline', 'cancelled', 'cap', 'other', ''];
const DESTS = ['untouched', 'clean', 'partial_removed', 'partial_left', 'complete', 'unknown'];
for (const kind of KINDS) for (const reason of REASONS) for (const dest of DESTS) {
  const detail = { failed_kind: 'clickhouse_backup', error_kind: kind, stop_reason: reason, destination: dest, waited_s: 125, may_still_run: kind === 'unconfirmed' };
  const en = helper.failureLines(detail, tr('en'), fmt);
  const trk = helper.failureLines(detail, tr('tr'), fmt);
  assert.ok(en.length >= 2 && en.length === trk.length, `${kind}/${reason}/${dest}`);
  en.concat(trk).forEach((l) => assert.ok(l && !/\{\w+\}/.test(l), `a placeholder is left: ${l}`));
  assert.notDeepStrictEqual(en, trk, `${kind}/${reason}/${dest}: the Turkish text equals the English`);
}
const stopped = helper.failureLines({ failed_kind: 'clickhouse_backup', error_kind: 'stopped', stop_reason: 'deadline', destination: 'partial_removed', waited_s: 90 }, tr('en'), fmt);
assert.ok(stopped[0].includes('90s') && /time limit/.test(stopped[0]), stopped[0]);
assert.ok(/partial backup is never used/.test(stopped[1]), stopped[1]);
// nothing recorded (a PostgreSQL run, an older run, unknown codes) renders nothing instead of raw text
assert.deepStrictEqual(helper.failureLines(null, tr('en'), fmt), []);
assert.deepStrictEqual(helper.failureLines({ failed_kind: 'postgres' }, tr('en'), fmt), []);
assert.deepStrictEqual(helper.failureLines({ failed_kind: 'clickhouse_backup', error_kind: 'x', destination: 'y' }, tr('en'), fmt), []);

// The codes the server writes (assurance_backup_ch_async.go) are exactly the ones rendered above.
const goFile = path.resolve(__dirname, '..', '..', 'cmd/control-plane/internal/api/assurance_backup_ch_async.go');
if (fs.existsSync(goFile)) {
  const go = fs.readFileSync(goFile, 'utf8');
  const codes = (fn) => [...go.slice(go.indexOf(`func ${fn}`)).split(/\n}\n/)[0].matchAll(/return "([a-z_]+)"/g)].map((m) => m[1]);
  const kinds = codes('chErrorKindCode').filter((c) => c !== 'unknown');
  assert.deepStrictEqual([...kinds].sort(), [...KINDS].sort(), 'error_kind codes of the Go side');
  const reasons = codes('chStopReasonCode').filter((c) => c !== '');
  assert.deepStrictEqual([...reasons].sort(), REASONS.filter(Boolean).sort(), 'stop_reason codes of the Go side');
  const dests = [...go.matchAll(/destination = "([a-z_]+)"/g)].map((m) => m[1]);
  dests.forEach((d) => assert.ok(DESTS.includes(d), `destination ${d} has no text`));
  for (const k of ['files_read', 'bytes_read', 'cap_s']) assert.ok(go.includes(`"${k}"`), `${k} is written by the server`);
}
console.log('PASS: backup progress line and failure outcome render from codes in TR and EN');
