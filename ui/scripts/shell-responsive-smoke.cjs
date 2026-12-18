// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Browser smoke test for the responsiveness of the app shell (phone / tablet / desktop).
 *
 * With headless Chromium against the real UI: on a narrow screen (390 px) the sidebar is an off-screen drawer instead of narrowing the page; the menu button
 * in the top bar opens it; focus stays in the drawer (Tab cycles), Esc / the dimmed area / tapping a link closes it and focus returns to the menu button; the page does not
 * scroll horizontally and uses the full width. The menu search is in the top bar (behind the magnifier icon on a phone). On a wide screen (1280 px) the sidebar starts open (pinned, 248 px);
 * the top bar's menu button folds it to the 56 px icon rail, hovering the rail opens it over the page, and the choice is stored per browser.
 * When the window is enlarged an open drawer closes. TR and EN labels are checked. The password is NOT typed into the UI: the session is set up with a token (cookies) obtained from the API.
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/shell-responsive-smoke.cjs [--lang=tr|en]
 *
 * Where it runs (it needs a real signed-in session, so it is not part of `npm test`):
 *   - Lab (test environment): QS_UI_URL=https://<lab ui> QS_API_URL=https://<lab api> with the lab test account from the credential file (never the lab admin).
 *   - Local: a control-plane WITH its worker (the sidebar reads /guardium/restore/envs; without a worker the menu shows "modules could not be loaded"
 *     and the steps that need the full menu fail), `next build` + `next start` with BACKEND_URL pointing at the control-plane, and a disposable user
 *     from BOOTSTRAP_ADMIN_USER/PASSWORD (docs/testing/2.0.140/small-fixes-fullpass.md lists the exact commands).
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085), QS_SMOKE_OUT (screenshots).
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
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-shell-smoke');
const arg = (name, def) => (process.argv.find((a) => a.startsWith(`--${name}=`)) || '').split('=')[1] || def;
const LANG = arg('lang', 'tr');
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}
const LABELS = {
  tr: { open: 'Menüyü aç', close: 'Menüyü kapat', nav: 'Ana gezinme' },
  en: { open: 'Open menu', close: 'Close menu', nav: 'Main navigation' },
}[LANG];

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

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const cookies = await login();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const problems = [];
  const steps = [];
  let page;
  const sel = (id) => `[data-testid="${id}"]`;
  const SIDEBAR = 'aside#app-sidebar';
  const shot = (name) => page.screenshot({ path: path.join(OUT, `${LANG}-shell-${name}.png`) });
  const step = async (name, fn) => {
    const started = Date.now();
    try {
      await fn();
      steps.push(name);
      console.log(`ok   ${name} (${Date.now() - started} ms)`);
    } catch (e) {
      // Include the expected/actual values in equality assertions (the first line only says "Expected values to be strictly equal:").
      const detail = e && 'actual' in e ? ` (gerçek=${JSON.stringify(e.actual)}, beklenen=${JSON.stringify(e.expected)}${e.generatedMessage ? '' : `, ${e.message}`})` : '';
      problems.push(`${name}: ${String(e.message || e).split('\n')[0]}${detail}`);
      console.log(`FAIL ${name}: ${String(e.message || e).split('\n')[0]}${detail}`);
      try { await shot(`fail-${steps.length}-${problems.length}`); } catch { /* screenshot unavailable */ }
    }
  };
  // Instant state of the sidebar (position, visibility, focus).
  const facts = () =>
    page.evaluate(() => {
      const aside = document.querySelector('aside#app-sidebar');
      const r = aside.getBoundingClientRect();
      const cs = getComputedStyle(aside);
      const top = document.querySelector('[data-testid="app-header"]');
      const content = document.querySelector('[data-testid="app-content"]');
      const doc = document.documentElement;
      return {
        x: Math.round(r.x),
        w: Math.round(r.width),
        visibility: cs.visibility,
        role: aside.getAttribute('role'),
        modal: aside.getAttribute('aria-modal'),
        label: aside.getAttribute('aria-label'),
        drawer: aside.getAttribute('data-drawer'),
        focusInside: aside.contains(document.activeElement),
        activeTestId: document.activeElement && document.activeElement.getAttribute('data-testid'),
        topbar: top ? getComputedStyle(top).display !== 'none' : false,
        contentW: content ? Math.round(content.getBoundingClientRect().width) : 0,
        overflowX: doc.scrollWidth > doc.clientWidth + 1,
        bodyOverflow: document.body.style.overflow,
        overlay: !!document.querySelector('[data-testid="mobile-nav-overlay"]'),
        expanded: (document.querySelector('[data-testid="mobile-nav-toggle"]') || {}).getAttribute ? document.querySelector('[data-testid="mobile-nav-toggle"]').getAttribute('aria-expanded') : null,
        viewport: window.innerWidth,
      };
    });
  const waitShell = async () => {
    // The shell first draws a loading frame (an inert placeholder <aside> and a status line) while the session is verified; the real sidebar is the
    // aside with id app-sidebar. Waiting for any <aside> returned during the loading frame on a slower session check (the lab), and every later step read
    // the placeholder: "drawer must start closed (actual null)".
    await page.waitForSelector(SIDEBAR, { timeout: 120000 });
    await page.waitForFunction(() => !document.querySelector('[data-testid="capability-loading"]') && !document.querySelector('[data-testid="sidebar-capability-loading"]'), { timeout: 120000 });
    await sleep(400);
  };
  // Wait for the end state, not for a time: the drawer slides for 200 ms and a fixed sleep read the position while it was still moving (R9-4: "Esc closes the
  // drawer" failed 1 of 4 runs with the drawer half way out). Two animation frames let the transition start, then the check is the FINAL state: the expected
  // data-drawer value, the drawer fully out (closed) or at x = 0 (open), and no running transition or animation inside the drawer or on its overlay.
  // The cap scales with QS_SMOKE_ANIM_RATE (a slide at 20% speed takes five times as long) and the final state includes the computed visibility the next
  // assertions read: the drawer's visibility is a transition of its own that ends after the transform (R10-5: at 20% speed "visible" was read
  // right after the slide, 5 of 7 runs on the lab and also locally).
  const RATE = Number(process.env.QS_SMOKE_ANIM_RATE) > 0 ? Number(process.env.QS_SMOKE_ANIM_RATE) : 1;
  const settle = async (expected) => {
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    await page.waitForFunction((exp) => {
      const a = document.querySelector('aside#app-sidebar');
      if (!a) return false;
      if (exp && a.getAttribute('data-drawer') !== exp) return false;
      const r = a.getBoundingClientRect();
      if (exp === 'closed' && r.x + r.width > 0) return false;
      if (exp === 'open' && Math.round(r.x) !== 0) return false;
      const vis = getComputedStyle(a).visibility;
      if (exp === 'closed' && vis !== 'hidden') return false;
      if (exp === 'open' && vis !== 'visible') return false;
      const overlay = document.querySelector('[data-testid="mobile-nav-overlay"]');
      return !document.getAnimations().some((an) => {
        const t = an.effect && an.effect.target;
        return an.playState !== 'finished' && an.playState !== 'idle' && t && (a.contains(t) || (overlay && overlay.contains(t)) || t === overlay);
      });
    }, { timeout: Math.round(8000 / RATE), polling: 'raf' }, expected);
  };

  try {
    page = await browser.newPage();
    await page.evaluateOnNewDocument((lang) => {
      try { localStorage.setItem('qubesight-locale', lang); localStorage.setItem('qubesight-theme', 'dark'); localStorage.removeItem('qubesight-nav-pinned'); } catch { /* no storage */ }
    }, LANG);
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    // The morning briefing greeting appears on every open in a fresh browser profile and takes Esc itself (in the capture phase); so it does not
    // randomly break the shell test, the briefing returns "none" for the duration of this test.
    await page.setRequestInterception(true);
    page.on('request', (req) => {
      if (new URL(req.url()).pathname === '/api/v1/analysis/briefing') {
        void req.respond({ status: 200, contentType: 'application/json', body: JSON.stringify({ status: 'none' }) });
      } else {
        void req.continue();
      }
    });
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() !== 'error') return;
      const t = m.text();
      if (/favicon|Failed to load resource/.test(t) && !/\/api\//.test(t)) return;
      problems.push(`konsol: ${t.slice(0, 200)}`);
    });

    await page.setViewport({ width: 390, height: 844, deviceScaleFactor: 2, isMobile: true, hasTouch: true });

    await step('telefon: kenar çubuğu ekran dışı, üst çubuk görünür, sayfa tam genişlikte ve yatay kaymıyor', async () => {
      await page.goto(`${UI}/settings?tab=license`, { waitUntil: 'domcontentloaded', timeout: 120000 });
      await waitShell();
      // QS_SMOKE_ANIM_RATE=0.2 plays every CSS transition at 20% speed (the drawer slides for 1 s instead of 200 ms): a check that reads the drawer after a
      // fixed sleep fails, a check that waits for the final state passes. It is how the "Esc closes the drawer" wait was proved (R9-4); unset = normal speed.
      if (process.env.QS_SMOKE_ANIM_RATE) {
        const cdp = await page.createCDPSession();
        await cdp.send('Animation.enable');
        await cdp.send('Animation.setPlaybackRate', { playbackRate: Number(process.env.QS_SMOKE_ANIM_RATE) });
      }
      const f = await facts();
      assert.equal(f.drawer, 'closed', 'çekmece kapalı başlamalı');
      assert.ok(f.x + f.w <= 0, `kenar çubuğu ekran dışında olmalı (x=${f.x}, w=${f.w})`);
      assert.equal(f.visibility, 'hidden', 'kapalı çekmece görünmez olmalı (odak/erişilebilirlik ağacından çıkar)');
      assert.equal(f.topbar, true, 'üst çubuk görünmeli');
      assert.ok(f.contentW >= f.viewport - 1, `sayfa alanı tam genişlikte olmalı (${f.contentW}/${f.viewport})`);
      assert.equal(f.overflowX, false, 'sayfa yatay kaymamalı');
      const btn = await page.$eval(sel('mobile-nav-toggle'), (el) => ({ label: el.getAttribute('aria-label'), expanded: el.getAttribute('aria-expanded'), controls: el.getAttribute('aria-controls') }));
      assert.equal(btn.label, LABELS.open);
      assert.equal(btn.expanded, 'false');
      assert.equal(btn.controls, 'app-sidebar');
      assert.equal(await page.$eval(SIDEBAR, (el) => el.id), 'app-sidebar');
      await shot('1-closed');
    });

    await step('menü düğmesi çekmeceyi açar: kayarak gelir, karartma, iletişim kutusu rolü, odak içeride, arka plan kaymaz', async () => {
      await page.click(sel('mobile-nav-toggle'));
      await settle('open');
      const f = await facts();
      assert.equal(f.drawer, 'open');
      assert.equal(f.x, 0, 'çekmece sol kenara oturmalı');
      assert.ok(f.w <= 390 * 0.85 + 1 && f.w >= 250, `çekmece genişliği makul olmalı (${f.w})`);
      assert.equal(f.visibility, 'visible');
      assert.equal(f.role, 'dialog');
      assert.equal(f.modal, 'true');
      assert.equal(f.label, LABELS.nav);
      assert.equal(f.overlay, true, 'karartılmış alan olmalı');
      assert.equal(f.focusInside, true, 'odak çekmecenin içine alınmalı');
      assert.equal(f.activeTestId, 'mobile-nav-close', 'ilk odak kapatma düğmesinde olmalı');
      assert.equal(f.bodyOverflow, 'hidden', 'arka plan kaymamalı');
      assert.equal(f.expanded, 'true');
      const closeLabel = await page.$eval(sel('mobile-nav-close'), (el) => el.getAttribute('aria-label'));
      assert.equal(closeLabel, LABELS.close);
      // All menu items must be touchable and accessible.
      const links = await page.$$eval('#app-sidebar nav a[href]', (els) => els.map((e) => ({ href: e.getAttribute('href'), h: Math.round(e.getBoundingClientRect().height), vis: e.getClientRects().length > 0 })));
      assert.ok(links.length >= 3, `menü bağlantıları görünmeli (${links.length})`);
      assert.ok(links.every((l) => l.vis && l.h >= 28), 'her bağlantı görünür ve dokunmaya uygun yükseklikte olmalı (satır 28 px: kısa ekranda h-7)');
      await shot('2-open');
    });

    await step('odak tuzağı: Tab ve Shift+Tab çekmecenin dışına çıkmaz', async () => {
      for (let i = 0; i < 40; i++) {
        await page.keyboard.press('Tab');
        const inside = await page.evaluate(() => document.querySelector('#app-sidebar').contains(document.activeElement));
        assert.equal(inside, true, `Tab ${i + 1}. basışta odak çekmecenin dışına çıktı`);
      }
      for (let i = 0; i < 40; i++) {
        await page.keyboard.down('Shift');
        await page.keyboard.press('Tab');
        await page.keyboard.up('Shift');
        const inside = await page.evaluate(() => document.querySelector('#app-sidebar').contains(document.activeElement));
        assert.equal(inside, true, `Shift+Tab ${i + 1}. basışta odak çekmecenin dışına çıktı`);
      }
    });

    await step('Esc çekmeceyi kapatır, odak menü düğmesine döner, arka plan yeniden kayar', async () => {
      await page.keyboard.press('Escape');
      await settle('closed');
      const f = await facts();
      assert.equal(f.drawer, 'closed');
      assert.ok(f.x + f.w <= 0);
      assert.equal(f.visibility, 'hidden');
      assert.equal(f.overlay, false);
      assert.equal(f.bodyOverflow, '', 'sayfa kaydırma kilidi kalkmalı');
      assert.equal(f.activeTestId, 'mobile-nav-toggle', 'odak menü düğmesine dönmeli');
      assert.equal(f.expanded, 'false');
    });

    await step('karartılmış alana dokunmak çekmeceyi kapatır', async () => {
      await page.click(sel('mobile-nav-toggle'));
      await settle('open');
      assert.equal((await facts()).drawer, 'open');
      await page.mouse.click(375, 420); // the dimmed area to the right of the drawer (288 px)
      await settle('closed');
      const f = await facts();
      assert.equal(f.drawer, 'closed');
      assert.equal(f.overlay, false);
    });

    await step('bir menü bağlantısına dokunmak sayfaya gider ve çekmeceyi kapatır', async () => {
      await page.click(sel('mobile-nav-toggle'));
      await settle('open');
      const target = await page.$eval('#app-sidebar nav a[href="/reports"]', (el) => el.getAttribute('href')).catch(() => null);
      assert.equal(target, '/reports', 'Raporlar bağlantısı menüde olmalı');
      await page.click('#app-sidebar nav a[href="/reports"]');
      await page.waitForFunction(() => location.pathname === '/reports', { timeout: 60000 });
      await settle('closed');
      const f = await facts();
      assert.equal(f.drawer, 'closed', 'gezinme sonrası çekmece kapalı olmalı');
      assert.equal(f.overlay, false);
      assert.equal(f.overflowX, false, 'rapor sayfası yatay kaymamalı');
      await shot('3-after-navigation');
    });

    await step('menü araması telefonda üst çubuktan çalışır: sekme sonucu bulunur, Enter açar, çekmece kapalı kalır', async () => {
      // Since the shell redesign the search lives in the header (on a phone behind the magnifier icon), not in the drawer.
      await page.click(sel('header-search-open'));
      await settle();
      await page.click(sel('menu-search'));
      await page.type(sel('menu-search'), LANG === 'tr' ? 'lisans' : 'license');
      await page.waitForSelector(sel('menu-search-result'), { timeout: 5000 });
      const first = await page.$eval(sel('menu-search-result'), (el) => el.getAttribute('data-href'));
      assert.equal(first, '/settings?tab=license', 'ilk sonuç Ayarlar › Lisans olmalı');
      const crumb = await page.$eval(sel('menu-search-result'), (el) => el.textContent || '');
      assert.ok(crumb.includes('›'), `sonuç "Grup › Sayfa › Sekme" göstermeli (${crumb})`);
      await shot('3b-menu-search');
      await page.keyboard.press('Enter');
      await page.waitForFunction(() => location.pathname === '/settings' && location.search.includes('tab=license'), { timeout: 60000 });
      await settle();
      const f = await facts();
      assert.equal(f.drawer, 'closed', 'arama sonrası çekmece kapalı olmalı');
      assert.equal(await page.$eval(sel('menu-search'), (el) => el.value), '', 'arama temizlenmeli');
    });

    await step('tablet genişliği (820 px) hâlâ çekmecedir; sayfa tam genişliği kullanır', async () => {
      await page.setViewport({ width: 820, height: 1180, deviceScaleFactor: 1, isMobile: true, hasTouch: true });
      await settle();
      const f = await facts();
      assert.equal(f.drawer, 'closed');
      assert.equal(f.topbar, true);
      assert.ok(f.contentW >= 819, `sayfa tam genişlikte olmalı (${f.contentW})`);
      assert.equal(f.overflowX, false);
    });

    await step('pencere masaüstü genişliğine büyüyünce açık çekmece kapanır ve kenar çubuğu sabitlenir', async () => {
      await page.setViewport({ width: 390, height: 844, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
      await settle();
      await page.click(sel('mobile-nav-toggle'));
      await settle('open');
      assert.equal((await facts()).drawer, 'open');
      await page.setViewport({ width: 1280, height: 800, deviceScaleFactor: 1, isMobile: false, hasTouch: false });
      await waitShell(); // when isMobile changes the browser reloads the page (session check on the dev server ~1-2 s)
      const f = await facts();
      assert.equal(f.drawer, null, 'masaüstünde çekmece durumu olmamalı');
      assert.equal(f.x, 0);
      // Since the shell redesign the desktop menu starts open (pinned, 248 px); the header button folds it to the 56 px icon rail.
      assert.equal(f.w, 248, 'masaüstünde menü varsayılan olarak açık (sabit, 248 px) olmalı');
      assert.equal(f.visibility, 'visible');
      assert.equal(f.role, null, 'masaüstünde iletişim kutusu rolü olmamalı');
      assert.equal(f.topbar, true, 'masaüstünde de üst çubuk görünmeli (menü düğmesi, arama ve hesap menüsü orada)');
      assert.equal(f.overlay, false);
      assert.equal(f.bodyOverflow, '');
      assert.equal(f.overflowX, false);
      await shot('4-desktop');
    });

    await step('masaüstü: "/" arama kutusuna odaklanır, ↓ ile sonuç seçilir, Esc aramayı temizler', async () => {
      await page.evaluate(() => document.activeElement && document.activeElement.blur && document.activeElement.blur());
      await page.keyboard.press('/');
      assert.equal(await page.evaluate(() => document.activeElement && document.activeElement.getAttribute('data-testid')), 'menu-search', '"/" kutuya odaklanmalı');
      await page.keyboard.type('küme');
      await page.waitForSelector(sel('menu-search-result'), { timeout: 5000 });
      const n = await page.$$eval(sel('menu-search-result'), (els) => els.length);
      assert.ok(n >= 1, 'küme için en az bir sonuç (Sistem ve Küme) olmalı');
      if (n > 1) {
        await page.keyboard.press('ArrowDown');
        const sel2 = await page.$$eval('[role="option"]', (els) => els.findIndex((e) => e.getAttribute('aria-selected') === 'true'));
        assert.equal(sel2, 1, '↓ ikinci sonucu seçmeli');
      }
      await page.keyboard.press('Escape');
      assert.equal(await page.$eval(sel('menu-search'), (el) => el.value), '', 'Esc aramayı temizlemeli');
      assert.equal(await page.$(sel('menu-search-results')), null, 'arama temizlenince menü geri gelmeli');
    });

    await step('masaüstü: üst çubuk düğmesi menüyü simge rayına (56 px) katlar, fare üzerine gelince etiketli (248 px) açılır, tercih saklanır', async () => {
      await page.click(sel('sidebar-pin'));
      await settle();
      assert.equal(await page.evaluate(() => localStorage.getItem('qubesight-nav-pinned')), '0');
      await page.mouse.move(900, 400);
      await new Promise((r) => setTimeout(r, 600));
      let f = await facts();
      assert.equal(f.w, 56, 'katlanmış menü simge rayı (56 px) olmalı');
      await page.hover(SIDEBAR);
      await new Promise((r) => setTimeout(r, 600));
      f = await facts();
      assert.equal(f.w, 248, 'ray üzerine gelince 248 px açılmalı');
      await page.click(sel('sidebar-pin'));
      await settle();
      assert.equal(await page.evaluate(() => localStorage.getItem('qubesight-nav-pinned')), '1');
      await page.mouse.move(900, 400);
      await new Promise((r) => setTimeout(r, 600));
      f = await facts();
      assert.equal(f.w, 248, 'yeniden sabitlenen menü fare çekilince de 248 px kalmalı');
      await shot('5-desktop-pinned');
      // Fold it again: the drawer below must still show the full menu (the folded preference is not carried to the drawer).
      await page.click(sel('sidebar-pin'));
      await settle();
      // When dropping to a narrow screen the drawer must always show the full menu (the collapsed preference is not carried to the drawer).
      await page.setViewport({ width: 390, height: 844, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
      await waitShell(); // when isMobile changes the browser reloads the page (session check on the dev server ~1-2 s)
      await page.click(sel('mobile-nav-toggle'));
      await settle('open');
      f = await facts();
      assert.equal(f.drawer, 'open');
      assert.ok(f.w >= 250, `çekmece tam genişlikte olmalı (${f.w})`);
      const labels = await page.$$eval('#app-sidebar nav a[href]', (els) => els.map((e) => (e.textContent || '').trim()).filter(Boolean));
      assert.ok(labels.length >= 3, 'çekmecede menü adları görünmeli (daraltılmış simge görünümü değil)');
      await page.keyboard.press('Escape');
      await settle('closed');
      await page.evaluate(() => localStorage.removeItem('qubesight-nav-pinned'));
    });
  } finally {
    await browser.close();
  }

  const failed = problems.length > 0;
  console.log(`\n${steps.length} adım geçti${failed ? `, ${problems.length} sorun:` : '.'}`);
  if (failed) {
    for (const p of problems) console.log(` - ${p}`);
    process.exit(1);
  }
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
