// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Small defect regressions.
 * A SQL-less failed login row built from alert evidence appears in the ticket evidence with its localized name and the "attempt count" label.
 * The compliance period is written in the UI in the run's time zone, with the same rule as the PDF and email (first day - last day inclusive).
 * For an alert without a database account (report and platform alerts) the alert window does not query the service-mark state (no 400 + console error).
 * Browserless contract test + behavior test of the pure function. Usage: node scripts/fix139-lab3-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n')[0]); }
}
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo
function load(file, deps = {}) {
  const js = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', js)(m, m.exports, (id) => { if (id in deps) return deps[id]; throw new Error(id); });
  return m.exports;
}

serverTest('D3: alertHasDbAccount reads the same evidence keys as the server (alertEvidenceRows)', () => {
  const { alertHasDbAccount, ALERT_ACCOUNT_KEYS } = load('src/components/automation/alertAccount.ts');
  const goSrc = fs.readFileSync(path.join(root, '..', 'cmd/control-plane/internal/api/orchestration_shared.go'), 'utf8');
  const m = goSrc.match(/return evString\(ev, ("user"[^)]*)\)/);
  assert.ok(m, 'server account keys found');
  const serverKeys = [...m[1].matchAll(/"([a-z_]+)"/g)].map((x) => x[1]);
  assert.deepEqual([...ALERT_ACCOUNT_KEYS], serverKeys);
  // Alerts with an account: the button queries.
  assert.equal(alertHasDbAccount({ user: 'app_user', asset: 'DB01', failed_logins: 5 }), true);
  assert.equal(alertHasDbAccount({ users: ['', 'app_user'] }), true);
  assert.equal(alertHasDbAccount({ sample_user: 'scott' }), true);
  assert.equal(alertHasDbAccount({ db_user: 'sa' }), true);
  // Alerts without an account: report alert, platform alert, empty values.
  assert.equal(alertHasDbAccount({ report_id: 12, run_id: 7, rows: 4 }), false);
  assert.equal(alertHasDbAccount({ node: 'node-2', mount: 'clickhouse', used_percent: 63 }), false);
  assert.equal(alertHasDbAccount({ user: '  ', users: [] }), false);
  assert.equal(alertHasDbAccount(null), false);
  assert.equal(alertHasDbAccount(undefined), false);
});

test('D3: the alert window renders ServiceMarkButton only when the alert has a database account', () => {
  const tab = read('src/components/assurance/alerts/AlertsTab.tsx');
  const uses = [...tab.matchAll(/<ServiceMarkButton[^>]*source="alert"[^>]*\/>/g)];
  assert.equal(uses.length, 1, 'one alert service-mark button');
  const at = uses[0].index;
  const before = tab.slice(Math.max(0, at - 60), at);
  assert.match(before, /\{alertHasDbAccount\(a\.evidence\) && $/, 'guarded by alertHasDbAccount(a.evidence)');
  assert.ok(tab.includes("import { alertHasDbAccount } from '@/components/automation/alertAccount';"));
  // The ticket window shows it when an account already exists.
  const tk = read('src/components/tickets/TicketDetail.tsx');
  assert.match(tk, /\{tk\.db_user && <span[^>]*><ServiceMarkButton/);
});

const dict = (name, loc) => load(`src/i18n/dictionaries/${name}.${loc}.ts`).default;
const get = (obj, key) => key.split('.').reduce((o, k) => (o == null ? o : o[k]), obj);

test('D4: a failed-login evidence row (no SQL) shows its type and attempt count, not raw codes or "rows"', () => {
  const ev = load('src/components/tickets/evidenceEvents.ts', { './reportRows': { eventTimeISO: () => '' } });
  const row = ev.storedToRow({ time: '2026-12-05T16:14:58Z', server: 'DB01', db_user: 'app_user', client_ip: '192.0.2.39', verb: 'LOGIN_FAILED', object: '', statement: '', rows: 6, source: 'alert:781939' }, 0);
  assert.equal(row.kind, 'snapshot');
  assert.equal(row.rows, 6);
  assert.equal(ev.isAlertEvidenceOnly(row), true);
  const act = ev.storedToRow({ time: '2026-12-05T16:14:58Z', server: 'ora-1', db_user: 'scott', client_ip: '', verb: 'ACTIVITY', object: 'hr.salary', statement: '', rows: 12, source: 'alert:5' }, 1);
  assert.equal(ev.isAlertEvidenceOnly(act), true);
  const sql = ev.storedToRow({ time: '2026-12-05T16:14:58Z', server: 'pg', db_user: 'u', client_ip: '', verb: 'UPDATE', object: 't', statement: 'update t set a=1', rows: 3, source: 'alert:6' }, 2);
  assert.equal(ev.isAlertEvidenceOnly(sql), false);
  assert.equal(ev.isAlertEvidenceOnly({ source: 'alert:7', sql: '', verb: 'ALERT' }), false);
  assert.equal(ev.isAlertEvidenceOnly({ source: 'activity', sql: '', verb: 'SELECT' }), false);
  const tsx = read('src/components/tickets/TicketEvidence.tsx');
  assert.ok(tsx.includes("r.verb === VERB_LOGIN_FAILED ? t('personTickets.ev.loginFailed')"));
  assert.ok(tsx.includes("label={t(r.verb === VERB_LOGIN_FAILED ? 'personTickets.ev.attempts' : isAlertEvidenceOnly(r) ? 'personTickets.ev.alertCount' : 'personTickets.ev.rowsAffected')}"));
  for (const loc of ['en', 'tr']) {
    const d = dict('personTickets', loc);
    for (const k of ['loginFailed', 'attempts', 'alertCount', 'rowsAffected']) {
      const v = get(d, `personTickets.ev.${k}`) ?? get(d, `ev.${k}`);
      assert.ok(typeof v === 'string' && v.length > 0, `${loc} ${k}`);
    }
  }
  assert.equal(get(dict('personTickets', 'tr'), 'personTickets.ev.loginFailed') ?? get(dict('personTickets', 'tr'), 'ev.loginFailed'), 'Başarısız giriş');
});

test('D5: compliance period days are shown in the run time zone, same rule as the PDF and the mail', () => {
  const types = load('src/components/assurance/audit/compliance/types.ts');
  // Example: the send window is [Nov 23 00:00, Nov 30 00:00) in Europe/Istanbul; PDF and email say Nov 23-29.
  const lab = { from: '2026-11-22T21:00:00Z', to: '2026-11-29T21:00:00Z', time_zone: 'Europe/Istanbul' };
  assert.equal(types.periodFirstDay(lab), '2026-11-23');
  assert.equal(types.periodLastDay(lab), '2026-11-29');
  assert.deepEqual(types.periodFromParams(lab), { preset: 'custom', from: '2026-11-23', to: '2026-11-29' });
  // Old run (no time zone): UTC, as before.
  assert.equal(types.periodFirstDay({ from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z' }), '2026-11-01');
  assert.equal(types.periodLastDay({ from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z' }), '2026-11-30');
  // Relative run (end = now) in a time zone: the end's own day; recognized as a preset.
  const rel = { from: '2026-11-05T22:30:00Z', to: '2026-12-05T22:30:00Z', time_zone: 'Europe/Istanbul' };
  assert.equal(types.periodFirstDay(rel), '2026-11-06');
  assert.equal(types.periodLastDay(rel), '2026-12-06');
  assert.deepEqual(types.periodFromParams(rel), { preset: '30', from: '', to: '' });
  // Screens do not cut the UTC zone: History and the result header use the zoned helper.
  const hist = read('src/components/assurance/audit/compliance/History.tsx');
  assert.ok(hist.includes('{fmtDay(periodFirstDay(r.params))} – {fmtDay(periodLastDay(r.params))}'));
  assert.ok(!hist.includes('r.params.from.slice(0, 10)'));
  const tab = read('src/components/assurance/audit/ComplianceTab.tsx');
  assert.ok(!/params\.from\.slice\(0, 10\)/.test(tab), 'no UTC slice of the period start');
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
