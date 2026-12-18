// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Report "..." menu (Zamanla / Alarmla / Duzenle) and the old-name deep link, clicked in a real headless browser (2.0.140, item 25).
 *
 * Why a stub: the three actions only exist for a role that may schedule (reports:export), alert (admin) and edit templates (admin); the lab test
 * roles (qs-impact-*) see none of them and signing in as the lab admin is not allowed. So this script serves a minimal fake control-plane API
 * (admin session, all capabilities, a small report catalogue with `aliases`, canned session-report rows) and clicks the real production UI.
 * The UI is a production build whose rewrite target points at the stub:
 *
 *   cd ui && NEXT_DIST_DIR=.next-r140 BACKEND_URL=http://127.0.0.1:18141 npx next build
 *   node .next-r140/standalone/server.js        (PORT=3141 HOSTNAME=127.0.0.1; copy .next-r140/static and public next to it like the Dockerfile does)
 *   node scripts/report-menu-actions-smoke.cjs                (starts the stub on 127.0.0.1:18141)
 *
 * Against a real backend instead (an account that has the three actions): QS_API_URL=<url> QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... (then no stub is started;
 * the old-name link step is skipped because it needs the merged catalogue).
 *
 * Checks: (1) /reports?open=<old merged name> opens the surviving report and the execute call carries the surviving name; session rows show the State
 * badges and the (i) hint; (2) the "..." menu lists Zamanla, Alarmla, Duzenle for this role; (3) Zamanla opens the delivery editor prefilled with the report;
 * (4) Alarmla opens the alert dialog; (5) Duzenle opens the report editor; (6) a role without the permissions sees none of the three (stub role switch).
 */
const assert = require('node:assert/strict');
const http = require('node:http');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://127.0.0.1:3141').replace(/\/$/, '');
const STUB_PORT = Number(process.env.QS_STUB_PORT || 18141);
const OLD = 'Oturum ve Bağlantılar';
const SURVIVOR = 'Tüm Oturumlar (Kaynak ve Süre)';
const step = (m) => console.log(`• ${m}`);

// ---- fake control-plane --------------------------------------------------------------------------------------------------------------------
const caps = {};
for (const id of ['analytics', 'policies', 'audit_logs', 'reports', 'topology', 'identity', 'alerts', 'backup', 'scheduled_reports', 'ai_tickets']) caps[id] = true;
let role = 'admin';
const seen = { execute: [] };
const headers = ['Session ID', 'Session Start', 'Session End', 'Duration', 'State', 'Login Succeeded', 'DB User Name', 'OS User', 'Client IP', 'Client Host Name', 'Server IP', 'Server Host Name', 'Database Name', 'Service Name', 'Source Program'];
const row = (sid, s, e, d, st, ok, u) => Object.fromEntries(headers.map((h, i) => [h, [sid, s, e, d, st, ok, u, '', '203.0.113.9', 'ws1', '198.51.100.1', 'srvA', 'crm', '', 'app'][i]]));
const rows = [
  row('11', '2026-12-09 10:00:00', '2026-12-09 10:10:00', '0:10:00', 'closed', 'TRUE', 'ali'),
  row('12', '2026-12-09 10:20:00', '', '1:30:00', 'open', 'TRUE', 'veli'),
  row('0', '2026-12-09 10:30:00', '', '', 'failed', 'FALSE', 'zed'),
];
const catalog = {
  reports: [
    { report_name: SURVIVOR, description: 'Oturum başına tek satır', category: 'Denetim · Kimlik Doğrulama ve Erişim', is_qubesight: true, builtin: true, columns: ['session_id'], summary: 'sessions', time_range: '7d', sort_column: 'sql_timestamp', sort_order: 'DESC', saved_params: [] },
    { report_name: 'Tüm Aktivite (Özet)', description: 'Tüm olaylar', category: '', is_qubesight: true, builtin: true, columns: ['time', 'db_user', 'verb'], time_range: '7d', sort_column: 'time', sort_order: 'DESC', saved_params: [] },
  ],
  total_found: 2, qubesight_count: 2, other_count: 0,
  aliases: process.env.QS_STUB_NOALIAS ? {} : { [OLD]: SURVIVOR }, // QS_STUB_NOALIAS=1: negative control, the old-name link must then NOT open anything
};
function json(res, code, body) { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)); }
function startStub() {
  const user = () => (role === 'admin'
    ? { id: 'u1', username: 'stub-admin', role: 'admin', permissions: [], display_name: 'Stub Admin' }
    : { id: 'u2', username: 'stub-analyst', role: 'analyst', permissions: [], display_name: 'Stub Analyst' });
  const srv = http.createServer((req, res) => {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      const url = req.url.split('?')[0];
      if (url === '/api/v1/auth/me') return json(res, 200, user());
      if (url === '/api/v1/system/capabilities') return json(res, 200, { schema_version: 1, edition: 'enterprise', capabilities: caps, modules: [], has_guardium_live: false, has_guardium_archive: false, has_guardium: false, filebeat_enabled: true, eventhub_enabled: false, kinesis_enabled: false, timestamp: Date.now() });
      if (url === '/api/v1/system/reports/catalog') return json(res, 200, catalog);
      if (url === '/api/v1/guardium/reports/execute') {
        let req2 = {}; try { req2 = JSON.parse(body); } catch { /* ignore */ }
        seen.execute.push(req2);
        if (req2.count_only) return json(res, 200, { status: 'success', total_count: rows.length, total_count_exact: true });
        return json(res, 200, { status: 'success', report_name: req2.report_name, columns: headers, data: rows, total_count: rows.length, total_count_exact: true, has_more: false, index_from: 1, fetch_size: 100, from_date: req2.from_date, to_date: req2.to_date,
          source: { live_days: 7, archive_days: 0, archive_read: false, archive_pending: false, partial: false, live_from: '' } });
      }
      if (/alerts|deliveries/.test(url)) return json(res, 200, { alerts: [], deliveries: [], items: [], total: 0 });
      return json(res, 200, {});
    });
  });
  return new Promise((resolve) => srv.listen(STUB_PORT, '127.0.0.1', () => resolve(srv)));
}

// ---- the browser ---------------------------------------------------------------------------------------------------------------------------
async function visible(page, sel, ms = 15000) { await page.waitForSelector(sel, { visible: true, timeout: ms }); }
async function openReports(browser, query) {
  const page = await browser.newPage();
  await page.setViewport({ width: 1440, height: 900 });
  page.on('pageerror', (e) => console.log(`  [pageerror] ${e.message}`));
  await page.goto(`${UI}/reports${query}`, { waitUntil: 'networkidle2', timeout: 60000 });
  return page;
}

(async () => {
  const useStub = !process.env.QS_API_URL;
  const stub = useStub ? await startStub() : null;
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox'] });
  let failed = 0;
  const check = async (name, fn) => { try { await fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n  ${e.message}`); } };
  try {
    // (1) old name deep link
    let page = await openReports(browser, `?tab=catalog&open=${encodeURIComponent(OLD)}`);
    if (useStub) {
      await check('old-name deep link opens the surviving report', async () => {
        await visible(page, '[data-testid=report-more-menu]');
        await page.waitForSelector('[data-testid=report-run]');
        await new Promise((r) => setTimeout(r, 1500));
        const names = seen.execute.map((x) => x.report_name);
        assert.ok(names.includes(SURVIVOR), `execute calls: ${JSON.stringify(names)}`);
        assert.ok(!names.includes(OLD), 'the old name must not be executed');
      });
      await check('session rows: one row per session with State badges and the (i) hint', async () => {
        await visible(page, '[data-testid=session-state-closed]');
        for (const s of ['closed', 'open', 'failed']) assert.ok(await page.$(`[data-testid=session-state-${s}]`), `badge ${s}`);
        assert.ok(await page.$('[data-testid=report-sessions-info]'), 'sessions (i) hint');
        if (process.env.QS_SHOT_DIR) await page.screenshot({ path: `${process.env.QS_SHOT_DIR}/sessions-report-stub.png` });
      });
    }
    // (2) menu entries for the permitted role
    await check('the "..." menu lists Zamanla, Alarmla and Duzenle', async () => {
      await visible(page, '[data-testid=report-more-menu]');
      await page.click('[data-testid=report-more-menu]');
      await visible(page, '[data-testid=row-action-report-schedule]');
      for (const id of ['row-action-report-schedule', 'row-action-report-alert', 'report-more-edit']) assert.ok(await page.$(`[data-testid=${id}]`), id);
    });
    // (3) Zamanla
    await check('Zamanla opens the delivery editor with the report prefilled', async () => {
      await page.click('[data-testid=row-action-report-schedule]');
      await visible(page, '[data-testid=delivery-editor]');
      const val = await page.$eval('[data-testid=delivery-report]', (el) => el.value ?? el.textContent);
      assert.ok(String(val).includes('Tüm Oturumlar') || String(val).includes('All Sessions'), `delivery report field: ${val}`);
    });
    await page.close();
    // (4) Alarmla
    page = await openReports(browser, `?tab=catalog&open=${encodeURIComponent(SURVIVOR)}`);
    await check('Alarmla opens the alert dialog', async () => {
      await visible(page, '[data-testid=report-more-menu]');
      await page.click('[data-testid=report-more-menu]');
      await visible(page, '[data-testid=row-action-report-alert]');
      await page.click('[data-testid=row-action-report-alert]');
      await visible(page, '[data-testid=report-alert-dialog]');
      if (process.env.QS_SHOT_DIR) await page.screenshot({ path: `${process.env.QS_SHOT_DIR}/alert-dialog-stub.png` });
    });
    await page.close();
    // (5) Duzenle
    page = await openReports(browser, `?tab=catalog&open=${encodeURIComponent(SURVIVOR)}`);
    await check('Duzenle opens the report editor', async () => {
      await visible(page, '[data-testid=report-more-menu]');
      await page.click('[data-testid=report-more-menu]');
      await visible(page, '[data-testid=report-more-edit]');
      await page.click('[data-testid=report-more-edit]');
      await visible(page, '[data-testid=report-editor-name]');
    });
    await page.close();
    // (6) a role without the permissions
    if (useStub) {
      role = 'analyst';
      page = await openReports(browser, `?tab=catalog&open=${encodeURIComponent(SURVIVOR)}`);
      await check('an analyst without the permissions sees none of the three actions', async () => {
        await page.waitForSelector('[data-testid=report-run]', { visible: true, timeout: 15000 });
        const menu = await page.$('[data-testid=report-more-menu]');
        if (menu) {
          await page.click('[data-testid=report-more-menu]');
          await new Promise((r) => setTimeout(r, 300));
        }
        for (const id of ['row-action-report-schedule', 'row-action-report-alert', 'report-more-edit']) assert.ok(!(await page.$(`[data-testid=${id}]`)), `${id} must be hidden`);
      });
      await page.close();
    }
  } finally {
    await browser.close();
    if (stub) stub.close();
  }
  console.log(failed ? `${failed} FAILED` : 'all passed');
  process.exitCode = failed ? 1 : 0;
})();
