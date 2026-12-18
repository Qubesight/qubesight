#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/*
 * Browser test of the "Add cluster node" wizard (Enterprise: ha_cluster). Runs against a real SSH server:
 * opens Backup and Disaster Recovery -> Cluster tab, reads the host key with the wizard, confirms the fingerprint, enters a SINGLE-USE test password,
 * waits for the result (preflight), sees the node in the list and deletes it with "also remove the key". Takes a screenshot at every step.
 *
 * Test environment only: the password must belong to a disposable server created for the test (not a real server password).
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... QS_SSH_ADDR=127.0.0.1 QS_SSH_PORT=22222 QS_SSH_PASSWORD_FILE=... node scripts/cluster-wizard-smoke.cjs
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default QS_UI_URL), QS_SMOKE_OUT.
 */
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || UI).replace(/\/$/, '');
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-cluster-wizard');
const LANG = (process.argv.find((a) => a.startsWith('--lang=')) || '--lang=tr').slice(7);
const { QS_SMOKE_USER: USER, QS_SMOKE_PASSWORD: PASS, QS_SSH_ADDR: SSH_ADDR, QS_SSH_PORT: SSH_PORT = '22', QS_SSH_PASSWORD_FILE: SSH_PW_FILE } = process.env;
if (!USER || !PASS || !SSH_ADDR || !SSH_PW_FILE) {
  console.error('QS_SMOKE_USER, QS_SMOKE_PASSWORD, QS_SSH_ADDR ve QS_SSH_PASSWORD_FILE gerekli.');
  process.exit(2);
}
const SSH_PW = fs.readFileSync(SSH_PW_FILE, 'utf8').trim();
const NODE = `smoke-${Date.now().toString(36)}`;

async function login() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: USER, password: PASS }) });
  if (!res.ok) throw new Error(`API girişi başarısız: HTTP ${res.status}`);
  return (res.headers.getSetCookie ? res.headers.getSetCookie() : []).map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
}

const sel = (id) => `[data-testid="${id}"]`;

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const cookies = await login();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const problems = [];
  let step = 0;
  let page;
  const shot = async (page, name) => page.screenshot({ path: path.join(OUT, `${String(++step).padStart(2, '0')}-${name}.png`), fullPage: true });
  try {
    page = await browser.newPage();
    await page.setViewport({ width: 1440, height: 1000 });
    await page.evaluateOnNewDocument((lang) => {
      try {
        localStorage.setItem('qubesight-locale', lang);
      } catch {
        /* storage unavailable */
      }
    }, LANG);
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('response', (r) => {
      const u = r.url();
      if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me')) problems.push(`HTTP ${r.status()} ${u.replace(UI, '')}`);
    });
    page.on('dialog', (d) => d.dismiss());

    await page.goto(`${UI}/system?tab=cluster`, { waitUntil: 'networkidle2', timeout: 120000 });
    await page.waitForSelector(sel('cluster-add-node'), { timeout: 60000 });
    await shot(page, 'cluster-tab');

    await page.click(sel('cluster-add-node'));
    await page.type(sel('cluster-f-name'), NODE);
    await page.type(sel('cluster-f-address'), SSH_ADDR);
    await page.click(sel('cluster-f-port'));
    await page.$eval(sel('cluster-f-port'), (el) => el.setSelectionRange(0, el.value.length));
    await page.keyboard.press('Backspace');
    await page.type(sel('cluster-f-port'), SSH_PORT);
    await shot(page, 'wizard-target');
    await page.click(sel('cluster-read-hostkey'));
    await page.waitForSelector(sel('cluster-fp-confirm'), { timeout: 30000 });
    const enrollDisabled = await page.$eval(sel('cluster-enroll'), (b) => b.disabled);
    if (!enrollDisabled) problems.push('parmak izi onaylanmadan "Bağlan" etkin');
    await shot(page, 'wizard-hostkey');
    await page.click(sel('cluster-fp-confirm'));
    await page.type(sel('cluster-f-password'), SSH_PW);
    await page.click(sel('cluster-enroll'));
    await page.waitForFunction(() => !document.querySelector('[data-testid="cluster-enroll"]'), { timeout: 120000 });
    await shot(page, 'wizard-result');
    const resultText = await page.$eval('[role="dialog"]', (d) => d.innerText);
    if (!resultText.includes(NODE)) problems.push('sonuç adımında düğüm adı yok');

    // Close -> must appear in the list -> delete, also removing the key.
    await page.keyboard.press('Escape');
    await page.waitForFunction((n) => document.body.innerText.includes(n), { timeout: 30000 }, NODE);
    await shot(page, 'node-listed');
    const removed = await page.evaluate((n) => {
      const row = [...document.querySelectorAll('tr')].find((tr) => tr.innerText.includes(n));
      const btn = row && [...row.querySelectorAll('button')].pop(); // last button of the row: Remove
      if (!btn) return false;
      btn.click();
      return true;
    }, NODE);
    if (!removed) problems.push('satırda kaldır düğmesi bulunamadı');
    await page.waitForSelector('[role="dialog"] input[type="checkbox"]', { timeout: 10000 });
    const revokeChecked = await page.$eval('[role="dialog"] input[type="checkbox"]', (c) => c.checked);
    if (!revokeChecked) problems.push('"anahtarı da kaldır" varsayılan olarak işaretli değil');
    await shot(page, 'remove-confirm');
    await page.evaluate(() => [...document.querySelectorAll('[role="dialog"] button')].pop().click());
    await page.waitForFunction((n) => !document.body.innerText.includes(n), { timeout: 30000 }, NODE);
    await shot(page, 'node-removed');
  } catch (e) {
    problems.push(`adım ${step + 1}: ${e.message}`);
    if (page) await shot(page, 'failure').catch(() => {});
  } finally {
    await browser.close();
  }
  console.log(`Ekran görüntüleri: ${OUT}`);
  if (problems.length) {
    console.log('SORUNLAR:\n- ' + problems.join('\n- '));
    process.exit(1);
  }
  console.log(`Tamam: ${NODE} eklendi, listelendi, anahtarı geri alınarak silindi.`);
})();
