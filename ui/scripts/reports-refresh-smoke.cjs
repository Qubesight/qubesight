// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Reports: "Run" REALLY re-runs the report - real browser + real backend, READ-ONLY (report queries).
 *
 * Contract: the end of a relative time range (1h/24h/...) follows the current time on every press (it must not stay fixed at the first click, truncated to the minute),
 * the 30 s local/server cache must not return the same result instantly, and "Run" stays enabled while running; otherwise pressing again would look like it did nothing.
 *
 *   1. The "Last run" time is visible; the Run button is enabled. There is no separate Refresh button doing the same job (single action).
 *   2. Every press of Run sends a NEW query: the window end moves to the current time (second precision), the start moves by the same amount.
 *   3. While running (query held), Run can be pressed: the pending query is cancelled and a new one is sent.
 *   4. A custom range stays as is: Run goes out again with the same start/end.
 *   5. No console errors, unexpected 4xx/5xx or raw i18n keys.
 *
 * Usage: QS_SMOKE_USER=admin QS_SMOKE_PASSWORD=... [QS_UI_URL=http://localhost:3000] node scripts/reports-refresh-smoke.cjs [--lang=tr|en] [--shots=DIR]
 * Note: report queries run on the backend's real ClickHouse (read-only); the script creates/deletes no records.
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const ts = require('typescript');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const LANG = (process.argv.find((a) => a.startsWith('--lang=')) || '--lang=tr').split('=')[1];
const SHOTS = (process.argv.find((a) => a.startsWith('--shots=')) || '').split('=')[1] || '';

function loadDict(lang) {
  const text = fs.readFileSync(path.join(__dirname, `../src/i18n/dictionaries/reportsPage.${lang}.ts`), 'utf8');
  const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const mod = { exports: {} };
  new Function('module', 'exports', js)(mod, mod.exports);
  return mod.exports.default.reportsPage;
}
const D = loadDict(LANG);
const step = (m) => console.log(`• ${m}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const testid = (id) => `[data-testid=${id}]`;
const problems = [];
const GROUP = `[role=group][aria-label="${D.bar.timeRange}"]`;

const cookiesOf = (res) =>
  res.headers.getSetCookie().map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const login = await fetch(`${UI}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD }) });
  assert.equal(login.status, 200, `giriş başarısız (${login.status})`);
  const cookies = cookiesOf(login);

  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  try {
    const page = await (await browser.createBrowserContext()).newPage();
    await page.evaluateOnNewDocument((lang) => {
      try {
        localStorage.setItem('qubesight-locale', lang);
      } catch {
        /* no storage */
      }
    }, LANG);
    await page.setViewport({ width: 1440, height: 1000 });

    // Record report-execution requests (count requests are separated by count_only); optionally held.
    const execs = [];
    let holdMs = 0;
    await page.setRequestInterception(true);
    page.on('request', (req) => {
      if (req.method() === 'POST' && req.url().endsWith('/api/v1/guardium/reports/execute')) {
        let body = {};
        try {
          body = JSON.parse(req.postData() || '{}');
        } catch {
          /* no body */
        }
        const rec = { at: Date.now(), body, failed: false };
        req.__rec = rec;
        if (!body.count_only) {
          execs.push(rec);
          if (holdMs > 0) {
            setTimeout(() => req.continue().catch(() => {}), holdMs);
            return;
          }
        }
      }
      req.continue().catch(() => {});
    });
    page.on('requestfailed', (req) => {
      if (req.__rec) req.__rec.failed = true;
    });
    page.on('console', (m) => {
      if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push(`konsol: ${m.text().slice(0, 200)}`);
    });
    page.on('pageerror', (e) => problems.push(`sayfa hatası: ${String(e.message).slice(0, 200)}`));
    page.on('response', (r) => {
      const u = r.url();
      if (r.status() < 400 || !u.startsWith(UI) || !/\/api\//.test(u)) return;
      const p = u.replace(UI, '').split('?')[0];
      if (p.endsWith('/reports/execute')) return; // cancelled/pending report responses
      problems.push(`${r.status()} ${p}`);
    });

    // Waits for the first report request that comes AFTER before and satisfies the condition.
    const waitNew = async (before, ok = () => true, what = 'rapor isteği') => {
      const t0 = Date.now();
      for (;;) {
        const hit = execs.slice(before).find((e) => ok(e.body));
        if (hit) return hit;
        if (Date.now() - t0 > 90000) throw new Error(`${what} gelmedi (${execs.length - before} yeni istek var)`);
        await sleep(100);
      }
    };
    // Shared time picker (components/shell/TimeRangePicker): buttons are marked with the shared word key (time-range-1h ...).
    const clickPreset = (key) => page.click(`${GROUP} ${testid(`time-range-${key}`)}`);
    const spanOf = (b) => new Date(b.to_date).getTime() - new Date(b.from_date).getTime();
    const toMs = (b) => new Date(b.to_date).getTime();

    await page.goto(`${UI}/login`, { waitUntil: 'domcontentloaded' });
    for (const c of cookies) await page.setCookie({ name: c.name, value: c.value, url: UI, httpOnly: c.name === 'qubesight_session', sameSite: 'Lax' });
    await page.goto(`${UI}/reports`, { waitUntil: 'domcontentloaded' });
    await page.waitForSelector(testid('report-run'), { timeout: 60000 });

    step('1. sonuç tablosunun altbilgisinde süre ve saat dilimi görünür; Çalıştır etkin; ayrı Yenile düğmesi yok');
    assert.equal(await page.$(testid('report-refresh')), null, 'Çalıştır ile aynı işi yapan ayrı Yenile düğmesi olmamalı');
    assert.equal(await page.$eval(testid('report-run'), (e) => e.disabled), false, 'Çalıştır düğmesi kapalı olmamalı');
    await page.waitForSelector(testid('report-duration'), { timeout: 180000 });
    assert.equal(await page.$(testid('report-kpis')), null, 'sonuç tablosunun üstünde istatistik şeridi olmamalı');
    assert.ok(await page.$(testid('report-time-zone')), 'saat dilimi altbilgide görünmeli');

    // switch to a relative range (1 hour): queries get lighter and the window becomes relative
    let mark = execs.length;
    await clickPreset('1h');
    const base = (await waitNew(mark, (b) => Math.abs(spanOf(b) - 3600e3) < 2000, '1 saatlik pencereli istek')).body;
    await sleep(1500);

    step('2. Çalıştır her basışta YENİ sorgu gönderir; pencere güncel saate kayar (saniye duyarlıklı)');
    await sleep(2200); // let the second change
    mark = execs.length;
    await page.click(testid('report-run'));
    const afterRun = (await waitNew(mark, () => true, 'Çalıştır isteği')).body;
    assert.ok(toMs(afterRun) - toMs(base) >= 2000, `Çalıştır pencerenin bitişini ileri almalı (kayma ${toMs(afterRun) - toMs(base)} ms)`);
    assert.ok(Math.abs(spanOf(afterRun) - 3600e3) < 2000, 'pencere uzunluğu korunmalı (başlangıç da kaymalı)');
    await sleep(2200);
    mark = execs.length;
    await page.click(testid('report-run'));
    const afterRefresh = (await waitNew(mark, () => true, 'ikinci Çalıştır isteği')).body;
    assert.ok(toMs(afterRefresh) - toMs(afterRun) >= 2000, 'ikinci Çalıştır da pencerenin bitişini ileri almalı');
    assert.ok(Math.abs(spanOf(afterRefresh) - 3600e3) < 2000, 'pencere uzunluğu korunmalı');
    const secs = [afterRun, afterRefresh].map((b) => new Date(b.to_date).getUTCSeconds());
    assert.ok(secs.some((s) => s !== 0), `bitiş saniye duyarlıklı olmalı (dakikaya kırpılmamalı): ${secs}`);
    if (SHOTS) {
      fs.mkdirSync(SHOTS, { recursive: true });
      await page.screenshot({ path: path.join(SHOTS, `reports-refresh-${LANG}.png`) });
    }

    step('3. çalışırken Çalıştır\'a basılabilir: bekleyen sorgu iptal edilir, yenisi gider');
    holdMs = 4000;
    mark = execs.length;
    await page.click(testid('report-run'));
    const stuck = await waitNew(mark, () => true, 'bekletilen istek');
    assert.equal(await page.$eval(testid('report-run'), (e) => e.disabled), false, 'sorgu sürerken Çalıştır kapalı olmamalı');
    await sleep(500);
    const mark2 = execs.length;
    await page.click(testid('report-run'));
    await waitNew(mark2, () => true, 'yeniden başlatılan istek');
    holdMs = 0;
    await sleep(6000); // let the held requests be released
    assert.ok(stuck.failed, 'bekleyen ilk rapor isteği iptal edilmiş olmalı');
    await page.waitForFunction(() => document.querySelector('[data-testid=report-run]')?.getAttribute('aria-busy') !== 'true', { timeout: 90000 });

    step('4. özel aralık olduğu gibi kalır: Çalıştır aynı başlangıç/bitişle gider');
    await clickPreset('custom');
    await page.waitForSelector('input[type=datetime-local]', { timeout: 10000 });
    const setLocal = (idx, value) =>
      page.evaluate((i, v) => {
        const el = document.querySelectorAll('input[type=datetime-local]')[i];
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v);
        el.dispatchEvent(new Event('input', { bubbles: true }));
      }, idx, value);
    const day = new Date(Date.now() - 2 * 86400e3);
    const pad = (n) => String(n).padStart(2, '0');
    const ymd = `${day.getFullYear()}-${pad(day.getMonth() + 1)}-${pad(day.getDate())}`;
    await setLocal(0, `${ymd}T10:00`);
    await setLocal(1, `${ymd}T10:30`);
    mark = execs.length;
    await page.evaluate((txt) => {
      [...document.querySelectorAll('button')].find((x) => x.innerText.trim() === txt).click();
    }, D.controls.applyAndRun);
    const customFirst = (await waitNew(mark, (b) => Math.abs(spanOf(b) - 1800e3) < 2000, 'özel aralıklı istek')).body;
    await sleep(1500);
    mark = execs.length;
    await page.click(testid('report-run'));
    const customSecond = (await waitNew(mark, () => true, 'özel aralıkta Çalıştır isteği')).body;
    assert.equal(customSecond.from_date, customFirst.from_date, 'özel aralıkta başlangıç değişmemeli');
    assert.equal(customSecond.to_date, customFirst.to_date, 'özel aralıkta bitiş değişmemeli');

    step('5. konsol hatası / beklenmeyen 4xx-5xx / ham anahtar yok');
    const text = await page.evaluate(() => document.body.innerText);
    const raw = text.match(/\breportsPage\.[a-zA-Z]+\.[a-zA-Z.]+\b/);
    if (raw) problems.push(`ham i18n anahtarı: ${raw[0]}`);
    assert.deepEqual(problems, [], `sorunlar:\n${problems.join('\n')}`);
    console.log(`\nRaporlar yenileme duman testi geçti (${LANG}).`);
  } finally {
    await browser.close();
  }
})().catch((e) => {
  console.error('BAŞARISIZ:', e && e.stack ? e.stack : e);
  process.exit(1);
});
