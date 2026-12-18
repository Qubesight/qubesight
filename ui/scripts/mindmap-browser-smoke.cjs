// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Dashboards -> Mindmap browser smoke test.
 *
 * Tests the per-person mindmap against a real control plane and UI with headless Chromium: person selection (card and ?user= link), map nodes,
 * session -> operation -> query expansion, detail panel, timeline click, keyboard open, source filter, SQL search, English UI.
 * The password is NOT typed into the UI: the session is set up with a token (cookies) obtained from the API. A console error or a 4xx/5xx API response fails the test.
 *
 * Usage:  QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/mindmap-browser-smoke.cjs [--out=DIR]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085), MM_USER (if not given the person with the most sessions is chosen).
 */
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses a self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const OUT = (process.argv.find((a) => a.startsWith('--out=')) || '').split('=')[1] || path.join(os.tmpdir(), 'qubesight-mindmap-smoke');
if (!process.env.QS_SMOKE_USER || !process.env.QS_SMOKE_PASSWORD) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}
fs.mkdirSync(OUT, { recursive: true });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const results = [];
const check = (name, ok, detail = '') => { results.push({ name, ok }); console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${detail ? ' — ' + detail : ''}`); };

async function apiLogin() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD }) });
  if (!res.ok) throw new Error('giriş başarısız: HTTP ' + res.status);
  const cookies = res.headers.getSetCookie().map((c) => { const [pair] = c.split(';'); const i = pair.indexOf('='); return { name: pair.slice(0, i), value: pair.slice(i + 1) }; });
  return cookies;
}

(async () => {
  const cookies = await apiLogin();
  const cookieHeader = cookies.map((c) => `${c.name}=${c.value}`).join('; ');
  // Pick the person: if not given, the person with queries in the monthly window and the most sessions.
  let user = process.env.MM_USER || '';
  if (!user) {
    const r = await fetch(`${API}/api/v1/analytics/mindmap/users?hours=720&limit=60`, { headers: { Cookie: cookieHeader } });
    const d = await r.json();
    const pick = (d.users || []).filter((u) => u.queries > 0 && u.sessions >= 2).sort((a, b) => b.sessions - a.sessions)[0];
    if (!pick) { console.log('SKIP aylık pencerede mindmap için uygun kullanıcı yok'); process.exit(0); }
    user = pick.user;
  }
  console.log('kişi:', user.length > 3 ? user.slice(0, 3) + '…' : user);

  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--window-size=1500,1100'] });
  const bad = [];
  try {
    const page = await browser.newPage();
    await page.setViewport({ width: 1500, height: 1100 });
    await page.evaluateOnNewDocument(() => { try { localStorage.setItem('qubesight-locale', 'tr'); } catch { /* none */ } });
    page.on('console', (m) => { if (m.type() === 'error') bad.push('konsol: ' + m.text().slice(0, 200)); });
    page.on('pageerror', (e) => bad.push('sayfa hatası: ' + String(e).slice(0, 200)));
    page.on('response', (r) => { if (r.url().includes('/api/') && r.status() >= 400) bad.push(`${r.status()} ${r.url().replace(UI, '').slice(0, 100)}`); });
    for (const c of cookies) await page.setCookie({ ...c, url: UI });

    const sel = (id) => `[data-testid="${id}"]`;
    const count = (s) => page.$$eval(s, (els) => els.length);
    const detailKind = () => page.$eval(sel('mm-detail'), (el) => el.getAttribute('data-detail-kind')).catch(() => '');
    const clickText = (src) => page.evaluate((re) => { const r = new RegExp(re, 'i'); const b = [...document.querySelectorAll('button')].find((x) => r.test((x.textContent || '').trim())); if (b) { b.click(); return true; } return false; }, src);
    const clickNode = async (kind, index = 0) => { const hs = await page.$$(`${sel('mm-canvas')} ${sel('mm-node-' + kind)}`); if (!hs[index]) return false; await domClick(hs[index]); await sleep(1500); return true; };
    // Nodes can fall off-screen on a panned/zoomed canvas (the expand view does not refit): puppeteer finds no clickable point. A real click is tried first, otherwise the same React click event is dispatched from the DOM.
    const domClick = async (h) => { try { await h.click(); } catch { await h.evaluate((e) => e.click()); } };

    // 1) person card
    await page.goto(`${UI}/dashboards?tab=mindmap`, { waitUntil: 'networkidle2', timeout: 90000 });
    await clickText('^Aylık$');
    await sleep(1800);
    await page.waitForSelector(sel('mm-user-search'), { timeout: 30000 });
    check('kişi seçici açılır ve kullanıcı kartları gelir', (await count(sel('mm-user-card'))) > 0);
    await page.type(sel('mm-user-search'), user.slice(0, 4));
    await sleep(1500);
    const cardClicked = await page.evaluate((u) => { const c = [...document.querySelectorAll('[data-testid="mm-user-card"]')].find((e) => (e.textContent || '').includes(u)); if (c) { c.click(); return true; } return false; }, user);
    check('arama kutusuyla kişi bulunup seçilir', cardClicked);
    await page.waitForSelector(`${sel('mm-canvas')} ${sel('mm-node-user')}`, { timeout: 60000 });
    await sleep(1500);
    check('harita kökü ve dört dal çizilir', (await count(sel('mm-node-user'))) === 1 && (await count(sel('mm-node-branch'))) === 4);
    check('oturum düğümleri ve zaman çizelgesi görünür', (await count(sel('mm-node-session'))) >= 1 && (await count(sel('mm-timeline'))) === 1);
    check('ayrıntı paneli kişiyi gösterir', (await detailKind()) === 'user');
    await page.screenshot({ path: path.join(OUT, '1-map.png') });

    // 2) session -> operation -> query
    check('oturum düğümü açılır ve oturum ayrıntısı gelir', (await clickNode('session')) && (await detailKind()) === 'session');
    const hasOps = (await count(sel('mm-node-op'))) > 0;
    check('oturum işlem gruplarını (fiil) gösterir', hasOps);
    if (hasOps) {
      await clickNode('op');
      check('işlem düğümü açılır ve sorgu listesi gelir', (await detailKind()) === 'op' && (await count(sel('mm-events'))) === 1);
      await page.waitForSelector(sel('mm-node-query'), { timeout: 20000 }).catch(() => undefined);
      const q = await clickNode('query');
      check('sorgu düğümü tam SQL ayrıntısını açar', q && (await detailKind()) === 'query' && (await page.$eval(`${sel('mm-detail')} pre`, (el) => (el.textContent || '').length > 0).catch(() => false)));
    }
    await page.screenshot({ path: path.join(OUT, '2-expanded.png') });

    // 3) timeline: the last bar selects another session
    const bars = await page.$$(`${sel('mm-timeline')} button[data-session-id]`);
    if (bars.length >= 2) {
      const targetId = await bars[bars.length - 1].evaluate((b) => b.getAttribute('data-session-id'));
      await bars[bars.length - 1].click();
      await sleep(1500);
      const selectedOk = await page.evaluate((id) => { const d = document.querySelector('[data-testid="mm-detail"]'); return d && d.getAttribute('data-detail-kind') === 'session'; }, targetId);
      check('zaman çizelgesindeki çubuk oturumu haritada seçer', selectedOk);
    } else check('zaman çizelgesinde en az iki oturum çubuğu var', false, `${bars.length}`);

    // 4) keyboard: Enter on the root node toggles expansion (fit the map first: off-screen nodes may not be drawn)
    await page.click('button[title="Haritayı ekrana sığdır"]');
    await sleep(1200);
    const before = await page.$eval(`${sel('mm-canvas')} ${sel('mm-node-user')}`, (el) => el.getAttribute('aria-expanded'));
    await page.focus(`${sel('mm-canvas')} ${sel('mm-node-user')}`);
    await page.keyboard.press('Enter');
    await sleep(1200);
    const after = await page.$eval(`${sel('mm-canvas')} ${sel('mm-node-user')}`, (el) => el.getAttribute('aria-expanded'));
    check('klavye (Enter) düğümü açar/kapatır', before !== after, `${before} → ${after}`);
    await page.keyboard.press('Enter');
    await sleep(1000);

    // 5) source filter
    const branches = await page.$$(`${sel('mm-canvas')} ${sel('mm-node-branch')}`);
    let sourcesBranch = null;
    for (const b of branches) if ((await b.evaluate((e) => e.getAttribute('data-node-id'))) === 'b:sources') sourcesBranch = b;
    if (sourcesBranch) {
      await domClick(sourcesBranch);
      await sleep(1500);
      if (await clickNode('source')) {
        check('kaynak düğümü ayrıntısını gösterir', (await detailKind()) === 'source');
        await page.click(sel('mm-filter-btn'));
        await sleep(3500);
        check('kaynak süzgeci uygulanır (etiket görünür, harita yeniden yüklenir)', (await count(sel('mm-chip'))) === 1 && (await count(sel('mm-node-user'))) === 1);
        await page.click(`${sel('mm-chip')} button`);
        await sleep(3500);
        check('süzgeç kaldırılır', (await count(sel('mm-chip'))) === 0);
      }
    }

    // 6) SQL search works without errors
    await page.type(sel('mm-sql-search'), 'select');
    await sleep(1800);
    await clickNode('session');
    if ((await count(sel('mm-node-op'))) > 0) await clickNode('op');
    check('SQL araması uygulanır', (await count(sel('mm-canvas'))) === 1);

    // 7) switch person
    await clickText('Kişiyi değiştir');
    await sleep(1000);
    check('kişiyi değiştir seçiciye döner', (await count(sel('mm-user-search'))) === 1);

    // 8) direct open via link (?user=) and English
    await page.evaluateOnNewDocument(() => { try { localStorage.setItem('qubesight-locale', 'en'); } catch { /* none */ } });
    await page.goto(`${UI}/dashboards?tab=mindmap&user=${encodeURIComponent(user)}`, { waitUntil: 'networkidle2', timeout: 90000 });
    await clickText('^(Monthly|Aylık)$');
    await page.waitForSelector(`${sel('mm-canvas')} ${sel('mm-node-user')}`, { timeout: 60000 });
    await sleep(1500);
    const text = await page.evaluate(() => document.body.innerText);
    check('?user= bağlantısı doğrudan haritayı açar', (await count(sel('mm-node-user'))) === 1);
    check('İngilizce arayüzde dal ve sekme adları İngilizce', /Sessions/.test(text) && /Mindmap/.test(text) && !/Oturumlar/.test(text));
    await page.screenshot({ path: path.join(OUT, '3-english.png') });
  } finally {
    await browser.close();
  }
  check('konsol hatası ve 4xx/5xx API yanıtı yok', bad.length === 0, bad.slice(0, 4).join(' | '));
  const failed = results.filter((r) => !r.ok).length;
  console.log(`\nMindmap tarayıcı testi: PASS=${results.length - failed} FAIL=${failed}`);
  process.exit(failed ? 1 : 0);
})().catch((e) => { console.error('FAILED', e); process.exit(1); });
