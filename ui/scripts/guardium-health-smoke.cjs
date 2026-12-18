// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Guardium instant health summary browser smoke test.
 *
 * Against a real control plane + worker + UI (and a live Guardium Central Manager) walks the health screen with headless Chromium:
 *   - Guardium -> Health: decision strip, summary boxes, problems, device and agent tables, events and policy alarms are visible; the overview sub-tab
 *     is selected by default and the telemetry sub-tab opens (when a Central Manager is connected); an agent row opens its detail dialog
 *   - Source Health -> Guardium tab shows the same summary
 *   - "Check now": the request is written, the worker runs a round and the screen sees the new round record (a read-only round)
 *   - TR and EN: no untranslated key / unfilled {placeholder} / "undefined" / "NaN"; no console errors, no 4xx/5xx on /api/ calls
 *   - on a narrow screen (390 px) the page does not overflow horizontally (tables sit in their own scroll container), readable in the dark theme
 * The password is NOT typed into the UI: the session is set up with a token obtained from the API (cookies).
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/guardium-health-smoke.cjs [--skip-refresh]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085), QS_SMOKE_OUT.
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses its own self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-guardium-health-smoke');
const SKIP_REFRESH = process.argv.includes('--skip-refresh');
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

const BAD_TEXT = [
  [/\b(?:guardHealth|assurance|hubs|guardWs)\.[a-z]+\.[A-Za-z_.]+/, 'çevrilmemiş anahtar'],
  [/\{[a-z_]{1,12}\}/, 'doldurulmamış yer tutucu'],
  [/\bundefined\b/, '"undefined" metni'],
  [/\bNaN\b/, '"NaN" metni'],
  [/\[object Object\]/, '[object Object]'],
  [/Invalid Date/, 'Invalid Date'],
];

async function login() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: USER, password: PASS }) });
  if (!res.ok) throw new Error(`API girişi başarısız: HTTP ${res.status}`);
  const body = await res.json();
  const cookies = (res.headers.getSetCookie ? res.headers.getSetCookie() : []).map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  if (!cookies.length) throw new Error('oturum çerezi alınamadı');
  return { cookies, csrf: body.csrf_token || '' };
}

async function api(cookies, csrf, method, route) {
  const headers = { Cookie: cookies.map((c) => `${c.name}=${encodeURIComponent(c.value)}`).join('; ') };
  if (method !== 'GET') headers['X-CSRF-Token'] = csrf;
  const res = await fetch(`${API}${route}`, { method, headers });
  return { status: res.status, body: await res.json().catch(() => null) };
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const { cookies, csrf } = await login();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const failures = [];
  const step = async (name, fn) => {
    const started = Date.now();
    try {
      await fn();
      console.log(`ok   ${name} (${Date.now() - started} ms)`);
    } catch (e) {
      failures.push(`${name}: ${String(e.message || e).split('\n')[0]}`);
      console.log(`FAIL ${name}\n      - ${String(e.message || e).split('\n')[0]}`);
    }
  };

  async function open(route, { lang = 'tr', width = 1440, height = 1100, dark = false } = {}) {
    const page = await browser.newPage();
    await page.setViewport({ width, height });
    await page.evaluateOnNewDocument((l, d) => {
      try {
        localStorage.setItem('qubesight-locale', l);
        localStorage.setItem('qubesight-theme', d ? 'dark' : 'light');
      } catch {
        /* storage unavailable */
      }
    }, lang, dark);
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    const problems = [];
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() === 'error') {
        const t = m.text();
        if (/favicon|Failed to load resource: the server responded with a status of (401|404)/.test(t) && !/\/api\//.test(t)) return;
        problems.push(`konsol: ${t.slice(0, 200)}`);
      }
    });
    page.on('response', (r) => {
      const u = r.url();
      if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me')) problems.push(`HTTP ${r.status()} ${u.replace(UI, '')}`);
    });
    await page.goto(`${UI}${route}`, { waitUntil: 'networkidle2', timeout: 180000 });
    await page.waitForSelector('[data-testid="guardium-health-overview"]', { timeout: 120000 });
    await page.waitForFunction(() => !document.querySelector('[data-testid="guardium-health-overview"] .animate-spin') && !!document.querySelector('[data-testid="guardium-health-verdict"]'), { timeout: 60000 });
    await new Promise((r) => setTimeout(r, 500));
    return { page, problems };
  }

  async function checkText(page, problems, label) {
    const text = await page.evaluate(() => document.body.innerText || '');
    for (const [re, what] of BAD_TEXT) {
      const m = text.match(re);
      if (m) problems.push(`${what}: ${m[0]}`);
    }
    assert.deepEqual([...new Set(problems)], [], `${label}: ${[...new Set(problems)].join(' | ')}`);
    return text;
  }

  try {
    for (const lang of ['tr', 'en']) {
      await step(`Guardium → Sağlık (${lang})`, async () => {
        const { page, problems } = await open('/guardium?tab=health', { lang });
        const verdict = await page.$eval('[data-testid="guardium-health-verdict"]', (el) => el.getAttribute('data-verdict'));
        assert.ok(['ok', 'attention', 'critical'].includes(verdict), `karar şeridi veri göstermeli (unknown değil): ${verdict}`);
        const devices = await page.$$eval('[data-testid="guardium-health-devices"] tbody tr', (rows) => rows.length);
        assert.ok(devices >= 1, 'en az bir cihaz satırı olmalı');
        const agents = await page.$$eval('[data-testid="guardium-health-agents"] tbody tr[data-testid="guardium-health-agent-row"]', (rows) => rows.length);
        assert.ok(agents >= 1, 'en az bir ajan satırı olmalı');
        const strips = await page.$$eval('[data-testid="guardium-health-devices"] tbody tr span[title] span', (cells) => cells.length);
        assert.ok(strips >= 48, 'cihaz durum şeridi 48 hücre taşımalı');
        const text = await checkText(page, problems, 'sağlık sayfası');
        assert.ok(lang === 'tr' ? /Sorunlar/.test(text) : /Issues/.test(text), 'bölüm başlıkları seçilen dilde olmalı');
        // An agent row opens its detail dialog (view only); Escape closes it.
        await page.$eval('[data-testid="guardium-health-agents"] tbody tr[data-testid="guardium-health-agent-row"]', (el) => el.click());
        await page.waitForSelector('[data-testid="guardium-agent-detail"]', { timeout: 5000 });
        await page.keyboard.press('Escape');
        await page.waitForFunction(() => !document.querySelector('[data-testid="guardium-agent-detail"]'), { timeout: 5000 });
        // The overview sub-tab is selected by default; the telemetry sub-tab exists only with a connected Central Manager.
        assert.equal(await page.$eval('[data-testid="guardium-health-sub-overview"]', (el) => el.getAttribute('aria-checked')), 'true');
        const telemetry = await page.$('[data-testid="guardium-health-sub-telemetry"]');
        if (telemetry) {
          await telemetry.click();
          await page.waitForFunction(() => document.querySelector('[data-testid="guardium-health-sub-telemetry"]')?.getAttribute('aria-checked') === 'true', { timeout: 10000 });
          await new Promise((r) => setTimeout(r, 1500));
          await page.screenshot({ path: path.join(OUT, `guardium-health-${lang}-details-open.png`), fullPage: true });
          await page.$eval('[data-testid="guardium-health-sub-overview"]', (el) => el.click());
          await page.waitForSelector('[data-testid="guardium-health-overview"]', { timeout: 10000 });
        }
        await page.screenshot({ path: path.join(OUT, `guardium-health-${lang}.png`), fullPage: true });
        await page.close();
      });
    }

    await step('Kaynak Sağlığı sayfasının Guardium özeti (tr)', async () => {
      // Old Assurance -> Source Health -> Guardium tab: the summary is now at the top of the Data Sources -> Source Health page.
      const { page, problems } = await open('/sources/health');
      const text = await checkText(page, problems, 'kaynak sağlığı');
      assert.ok(/Kaynak Sağlığı/.test(text), 'sayfa başlığı görünmeli');
      // Only the summary is here; the detailed tables are only in the Guardium -> Health tab.
      await page.waitForSelector('[data-testid="guardium-summary"]', { timeout: 30000 });
      assert.equal(await page.$('[data-testid="guardium-health-devices"]'), null, 'ayrıntılı cihaz tablosu Kaynak Sağlığı’nda tekrar edilmemeli');
      const href = await page.$eval('[data-testid="guardium-summary-open"]', (el) => el.getAttribute('href')).catch(() => null);
      assert.equal(href, '/guardium?tab=health', 'özet Guardium → Sağlık’a bağlanmalı');
      await page.screenshot({ path: path.join(OUT, 'sources-guardium-tr.png'), fullPage: false });
      await page.close();
    });

    await step('dar ekran (390 px) ve koyu tema', async () => {
      const { page, problems } = await open('/guardium?tab=health', { width: 390, height: 900, dark: true });
      await checkText(page, problems, 'dar ekran');
      const overflow = await page.evaluate(() => {
        const scroller = [...document.querySelectorAll('*')].find((el) => getComputedStyle(el).overflowY === 'auto' && el.scrollHeight > el.clientHeight && el.clientWidth > 300) || document.scrollingElement;
        return { scrollW: scroller.scrollWidth, clientW: scroller.clientWidth, bodyW: document.body.scrollWidth, winW: window.innerWidth };
      });
      assert.ok(overflow.scrollW <= overflow.clientW + 2, `sayfa yatay taşmamalı: ${JSON.stringify(overflow)}`);
      await page.screenshot({ path: path.join(OUT, 'guardium-health-narrow-dark.png'), fullPage: true });
      await page.close();
    });

    if (!SKIP_REFRESH) {
      await step('Şimdi denetle', async () => {
        const before = await api(cookies, csrf, 'GET', '/api/v1/guardium/health/overview');
        const lastBefore = Date.parse(before.body.runs[0].last_run_at || 0);
        const { page, problems } = await open('/guardium?tab=health');
        const clicked = await page.evaluate(() => {
          const b = [...document.querySelectorAll('button')].find((x) => /Şimdi denetle|Check now/.test(x.textContent || ''));
          if (!b) return false;
          b.click();
          return true;
        });
        assert.ok(clicked, '"Şimdi denetle" düğmesi bulunamadı');
        await page.waitForFunction(() => [...document.querySelectorAll('button')].some((x) => /Şimdi denetle|Check now/.test(x.textContent || '') && x.disabled), { timeout: 10000 });
        // the worker picks it up within ~15 s and the round takes a few s; once the button is enabled again the round has finished.
        await page.waitForFunction(() => [...document.querySelectorAll('button')].some((x) => /Şimdi denetle|Check now/.test(x.textContent || '') && !x.disabled), { timeout: 120000, polling: 1000 });
        const after = await api(cookies, csrf, 'GET', '/api/v1/guardium/health/overview');
        assert.ok(Date.parse(after.body.runs[0].last_run_at) > lastBefore, 'yeni tur kaydı görünmeli');
        assert.equal(after.body.runs[0].last_ok, true, 'tur başarılı olmalı');
        await checkText(page, problems, 'şimdi denetle');
        await page.close();
      });
    }
  } finally {
    await browser.close();
  }
  console.log(failures.length ? `\n${failures.length} adım başarısız. Ekran görüntüleri: ${OUT}` : `\nTüm adımlar temiz. Ekran görüntüleri: ${OUT}`);
  process.exit(failures.length ? 1 : 0);
})().catch((e) => {
  console.error(e);
  process.exit(2);
});
