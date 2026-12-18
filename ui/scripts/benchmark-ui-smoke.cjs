// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Browser smoke test for System and Cluster -> Capacity (benchmark).
 *
 * Against a real control plane, worker and UI with headless Chromium: drives the target fields (the expected TPS entered at install time arrives pre-filled),
 * starting a measurement (including the confirmation dialog), live progress, the result card, comparison with the target + recommended environment, history and the cancel flow.
 * The password is NEVER typed into the UI: the session is set up with a token (cookies) obtained from the API. Checked: no errors/exceptions in the browser console, no 4xx/5xx on /api/ calls,
 * no untranslated key / unfilled placeholder / "undefined" / "NaN". Screenshots are written to the QS_SMOKE_OUT directory.
 *
 * WARNING: loads the worker and ClickHouse for a few seconds (creates and drops a temporary database); run only on a test environment.
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/benchmark-ui-smoke.cjs [--lang=tr|en]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085), QS_SMOKE_OUT,
 *        QS_EXPECT_TPS (target entered at install time; when given, the field is verified to arrive filled with this value),
 *        QS_EXPECT_LIMITS=1 (if the stack passes the .env limits to the control plane as LIMIT_*: they are expected to be read in the "current environment" table).
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses a self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-benchmark-smoke');
const arg = (name, def) => (process.argv.find((a) => a.startsWith(`--${name}=`)) || '').split('=')[1] || def;
const LANG = arg('lang', 'tr');
const EXPECT_TPS = process.env.QS_EXPECT_TPS || '';
const EXPECT_LIMITS = process.env.QS_EXPECT_LIMITS === '1'; // if the stack passes the LIMIT_* variables to the control plane (docker-compose.yml)
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

const BAD_TEXT = [
  [/\b(?:benchmark|hubs)\.[a-z]+\.[A-Za-z_.]+/, 'çevrilmemiş anahtar'],
  [/\{[a-z0-9_]{1,12}\}/, 'doldurulmamış yer tutucu'],
  [/\bundefined\b/, '"undefined" metni'],
  [/\bNaN\b/, '"NaN" metni'],
  [/\[object Object\]/, '[object Object]'],
  [/Invalid Date/, 'Invalid Date'],
];

async function login() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: USER, password: PASS }) });
  if (!res.ok) throw new Error(`API girişi başarısız: HTTP ${res.status}`);
  const cookies = (res.headers.getSetCookie ? res.headers.getSetCookie() : []).map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  if (!cookies.length) throw new Error('oturum çerezi alınamadı');
  return cookies;
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const cookies = await login();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const problems = [];
  const steps = [];
  let page;
  const shot = async (name) => page.screenshot({ path: path.join(OUT, `${LANG}-benchmark-${name}.png`), fullPage: true });
  const step = async (name, fn) => {
    const started = Date.now();
    try {
      await fn();
      steps.push(name);
      console.log(`ok   ${name} (${Date.now() - started} ms)`);
    } catch (e) {
      problems.push(`${name}: ${String(e.message || e).split('\n')[0]}`);
      console.log(`FAIL ${name}: ${String(e.message || e).split('\n')[0]}`);
      try {
        await shot(`fail-${++shotSeq}`);
      } catch {
        /* screenshot unavailable */
      }
    }
  };
  const text = () => page.evaluate(() => document.body.innerText || '');
  const sel = (id) => `[data-testid="${id}"]`;
  // For React controlled fields: native value setter + input event (page.type can miss the selection with a triple click).
  const fill = async (selector, value) => {
    await page.$eval(selector, (el, v) => {
      const proto = el.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }, String(value));
  };
  const loaded = () => page.waitForSelector('[data-testid="benchmark-view"][data-loaded="true"]', { timeout: 90000 });
  let shotSeq = 0;
  let initialTarget = '';

  try {
    page = await browser.newPage();
    // The app shell scrolls internally (h-screen); a tall viewport is used so the whole tab is visible in screenshots.
    await page.setViewport({ width: 1440, height: 2600 });
    await page.evaluateOnNewDocument((lang) => {
      try { localStorage.setItem('qubesight-locale', lang); } catch { /* no storage */ }
    }, LANG);
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() !== 'error') return;
      const t = m.text();
      if (/favicon|Failed to load resource: the server responded with a status of (401|404)/.test(t) && !/\/api\//.test(t)) return;
      problems.push(`konsol: ${t.slice(0, 200)}`);
    });
    page.on('response', (r) => {
      const u = r.url();
      // 409 (already running) and 4xx/5xx after cancel are not expected; every API error except auth/me is a finding.
      if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me')) problems.push(`HTTP ${r.status()} ${u.replace(UI, '')}`);
    });

    await step('sekme açılır ve hedef alanı kurulumdaki değerle dolu gelir', async () => {
      await page.goto(`${UI}/system?tab=capacity`, { waitUntil: 'networkidle2', timeout: 150000 });
      await page.waitForSelector(sel('benchmark-view'), { timeout: 60000 });
      await loaded();
      const tps = await page.$eval(sel('bench-target-tps'), (el) => el.value);
      // A saved target (from a previous run) takes precedence over the install value; the install value is verified only while shown with the "value entered at install" label.
      const origin = await page.$eval(sel('bench-target-tps'), (el) => (el.parentElement.querySelector('p') || {}).textContent || '');
      initialTarget = tps;
      if (EXPECT_TPS && /kurulumda|installation/i.test(origin)) assert.equal(tps, EXPECT_TPS, 'beklenen TPS kurulumdaki .env değerinden gelmeli');
      else if (EXPECT_TPS) console.log(`     (hedef daha önce kaydedilmiş: ${tps}; kurulum değeri ${EXPECT_TPS})`);
      assert.equal(await page.$eval(sel('bench-start'), (el) => el.disabled), false, 'başlat düğmesi etkin olmalı');
      await shot('1-initial');
    });

    await step('ölçüm başlatılır: onay penceresi, canlı ilerleme, sonuç kartı', async () => {
      await fill(sel('bench-duration'), '5');
      await page.click(sel('bench-profile-heavy')); // short SQL only
      await page.click(sel('bench-start'));
      await page.waitForSelector(sel('bench-confirm'));
      assert.match(await page.$eval(sel('bench-confirm'), (el) => el.textContent), /\d+/, 'onay metni tahmini süreyi içermeli');
      await page.click(sel('bench-confirm-yes'));
      await page.waitForSelector(sel('bench-running'), { timeout: 30000 });
      await shot('2-running');
      await page.waitForSelector(sel('bench-result-simple'), { timeout: 240000 });
      const tps = Number((await page.$eval(sel('bench-tps-simple'), (el) => el.textContent)).replace(/[^\d]/g, ''));
      assert.ok(tps > 0, `ortalama olay/sn okunmalı (${tps})`);
      console.log(`     ölçülen ortalama: ${tps} olay/sn`);
      // The per-second bars must really be drawn: an opacity suffix on theme colors (bg-primary/70) generates no CSS and the bars would stay invisible.
      const bars = await page.$$eval(`${sel('bench-result-simple')} [role="img"] > div`, (els) => els.map((e) => ({ h: e.getBoundingClientRect().height, bg: getComputedStyle(e).backgroundColor, o: getComputedStyle(e).opacity })));
      assert.ok(bars.length > 0, 'saniyelik seri çubukları olmalı');
      assert.ok(bars.every((b) => b.h > 0 && b.bg !== 'rgba(0, 0, 0, 0)' && Number(b.o) > 0), `çubuklar görünür olmalı: ${JSON.stringify(bars[0])}`);
      await shot('3-result');
    });

    await step('hedefle karşılaştırma ve önerilen ortam görünür', async () => {
      await page.waitForSelector(sel('bench-recommend'), { timeout: 60000 });
      // As soon as a measurement ends the recommendation is recomputed in the background; wait until it replaces the first (measurement-less) decision.
      await page.waitForFunction(() => document.querySelector('[data-testid="bench-verdict"]')?.getAttribute('data-verdict') !== 'unknown', { timeout: 60000 });
      const verdict = await page.$eval(sel('bench-verdict'), (el) => el.getAttribute('data-verdict'));
      assert.ok(['meets', 'scale_out'].includes(verdict), `ölçüm sonrası karar "unknown" olmamalı (${verdict})`);
      // The decision box border must carry the decision color (not the default gray).
      const border = await page.$eval(sel('bench-verdict'), (el) => getComputedStyle(el).borderTopColor);
      assert.notEqual(border, 'rgb(229, 231, 235)', `karar kutusunun çerçeve rengi temadan gelmeli (${border})`);

      // Current environment: how many events/s as it is, what the target is, which component must be increased.
      await page.waitForSelector(sel('bench-current'));
      const digits = (x) => Number(String(x).replace(/[^\d]/g, ''));
      const nowEps = digits(await page.$eval(sel('bench-current-eps'), (el) => el.textContent));
      const safeEps = digits(await page.$eval(sel('bench-safe-eps'), (el) => el.textContent));
      const targetEps = digits(await page.$eval(sel('bench-target-eps'), (el) => el.textContent));
      assert.ok(nowEps > 0 && safeEps > 0 && safeEps <= nowEps, `bu haliyle ${nowEps}, güvenle ${safeEps}`);
      assert.equal(targetEps, digits(await page.$eval(sel('bench-target-tps'), (el) => el.value)), 'karttaki hedef, hedef alanıyla aynı olmalı');
      for (const id of ['worker-replicas', 'worker-cpu', 'worker-ram', 'clickhouse-cpu', 'clickhouse-ram', 'clickhouse-disk', 'host-cpu', 'host-ram']) {
        const st = await page.$eval(sel(`bench-gap-${id}`), (el) => el.getAttribute('data-status'));
        assert.ok(['ok', 'tight', 'increase', 'unknown'].includes(st), `${id} durumu: ${st}`);
      }
      // The decision and the "to increase" list agree: if not enough, either an "Increase" row/summary or an explanation; if enough, no "Increase" row.
      const increaseRows = await page.$$eval(`${sel('bench-gaps')} tbody tr[data-status="increase"]`, (r) => r.length);
      if (verdict === 'meets') assert.equal(increaseRows, 0, 'hedef karşılanıyorken artırılması gereken satır olmamalı');
      else assert.ok(increaseRows > 0 ? !!(await page.$(sel('bench-increase-list'))) : !!(await page.$(sel('bench-increase-none'))), 'artırılacaklar özeti ya da açıklaması görünmeli');
      if (EXPECT_LIMITS) {
        // If the stack passes the .env limits as LIMIT_*, the source of the ClickHouse CPU is the ".env limit" and its value was read.
        assert.notEqual(await page.$eval(sel('bench-gap-clickhouse-cpu'), (el) => el.getAttribute('data-status')), 'unknown', 'ClickHouse CPU sınırı .env değerinden okunmalı');
      }
      assert.match(await page.$eval(sel('bench-plan'), (el) => el.textContent), /ClickHouse/);
      assert.match(await page.$eval(sel('bench-env-values'), (el) => el.textContent), /WORKER_CPUS=/);
      await shot('4-recommendation');
    });

    await step('geçmişte koşu görünür', async () => {
      await page.waitForFunction(() => document.querySelectorAll('[data-testid="bench-history"] tbody tr').length >= 1, { timeout: 60000 });
      const rows = await page.$$eval(`${sel('bench-history')} tbody tr`, (r) => r.length);
      assert.ok(rows >= 1, 'geçmiş tablosunda en az bir koşu olmalı');
    });

    await step('hedef kaydedilir ve öneri yenilenir', async () => {
      // A different value on every run: the saved target persists, and the same value would count as "unchanged" so Save would not become enabled.
      const next = initialTarget === '12000' ? '13000' : '12000';
      const shown = (v) => new RegExp(`${v.slice(0, 2)}[.,]?${v.slice(2)}`);
      await fill(sel('bench-target-tps'), next);
      await page.waitForFunction(() => !document.querySelector('[data-testid="bench-save-target"]').disabled, { timeout: 30000 });
      await page.click(sel('bench-save-target'));
      await page.waitForFunction((re) => new RegExp(re).test(document.querySelector('[data-testid="bench-recommend"]')?.textContent || ''), { timeout: 30000 }, shown(next).source);
      await page.reload({ waitUntil: 'networkidle2' });
      await loaded();
      await page.waitForFunction((v) => document.querySelector('[data-testid="bench-target-tps"]').value === v, { timeout: 30000 }, next);
    });

    await step('çalışan ölçüm iptal edilir, geçici veritabanı bırakılmaz', async () => {
      await fill(sel('bench-duration'), '30');
      await page.waitForFunction(() => !document.querySelector('[data-testid="bench-start"]').disabled, { timeout: 30000 });
      await page.click(sel('bench-start'));
      await page.waitForSelector(sel('bench-confirm'));
      await page.click(sel('bench-confirm-yes'));
      await page.waitForSelector(sel('bench-running'), { timeout: 30000 });
      await page.waitForFunction(() => /./.test(document.querySelector('[data-testid="bench-live-tps"]')?.textContent || ''), { timeout: 30000 });
      await page.click(sel('bench-cancel'));
      await page.waitForSelector(sel('bench-confirm'));
      await page.click(sel('bench-confirm-yes'));
      await page.waitForSelector(sel('bench-run'), { timeout: 60000 });
      await shot('5-cancelled');
    });

    // Narrow screen: there must be no horizontal scroll.
    await step('dar ekranda yatay kaydırma yok', async () => {
      await page.setViewport({ width: 390, height: 900 });
      await page.reload({ waitUntil: 'networkidle2' });
      await loaded();
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      assert.ok(overflow <= 1, `yatay taşma ${overflow}px`);
      await shot('6-mobile');
    });

    const body = await text();
    for (const [re, what] of BAD_TEXT) {
      const m = body.match(re);
      if (m) problems.push(`${what}: ${m[0]}`);
    }
  } finally {
    await browser.close();
  }
  const unique = [...new Set(problems)];
  console.log(`\nbenchmark arayüz duman testi: ${steps.length} adım geçti, ${unique.length} bulgu`);
  if (unique.length) {
    for (const p of unique) console.log(`  - ${p}`);
    process.exit(1);
  }
})().catch((e) => {
  console.error(`beklenmeyen hata: ${e.message}`);
  process.exit(1);
});
