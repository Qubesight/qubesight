// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Guardium -> Noise management and the mail action link (/a/<token>) browser smoke test.
 *
 * Headless Chromium against a real control-plane + UI:
 *   - Guardium -> Noise management: readiness list, summary boxes, tables, settings visible (TR and EN, no untranslated key / {placeholder} / undefined / NaN)
 *   - Confirmation page: an invalid link shows "not valid" without the sidebar; a valid link shows a preview WITHOUT MAKING CHANGES (bundle, what will happen,
 *     level and duration choice); "Cancel" changes nothing
 *   - --apply: applies end to end with a synthetic bundle (QS_SMOKE_PROBE, qs-smoke) on a real Guardium CM (button on the confirmation page), sees it in the active ignore
 *     list, undoes it from the UI and verifies it was undone. The feature must be on and a policy selected in settings (the script changes no settings).
 * The password is NEVER typed into the UI: the session is established with a token obtained from the API (cookies).
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/guardium-noise-smoke.cjs [--apply]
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
// The test front gate uses a self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-guardium-noise-smoke');
const APPLY = process.argv.includes('--apply');
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

const PROBE = { db_user: 'QS_SMOKE_PROBE', client_ip: '203.0.113.77', source_program: 'qs-smoke' };

const BAD_TEXT = [
  [/\b(?:noise|actionLink|hubs|assurance)\.[a-zA-Z_]+\.[A-Za-z_.]+/, 'çevrilmemiş anahtar'],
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

async function api(cookies, csrf, method, route, payload) {
  const headers = { Cookie: cookies.map((c) => `${c.name}=${encodeURIComponent(c.value)}`).join('; ') };
  if (payload !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET') headers['X-CSRF-Token'] = csrf;
  const res = await fetch(`${API}${route}`, { method, headers, body: payload !== undefined ? JSON.stringify(payload) : undefined });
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

  // withSession=false: no cookies (like a person opening the mail link who has no QubeSight account).
  async function open(route, { lang = 'tr', width = 1440, height = 1100, withSession = true, waitFor } = {}) {
    const page = await browser.newPage();
    await page.setViewport({ width, height });
    await page.evaluateOnNewDocument((l) => {
      try {
        localStorage.setItem('qubesight-locale', l);
      } catch {
        /* no storage */
      }
    }, lang);
    if (withSession) for (const c of cookies) await page.setCookie({ ...c, url: UI });
    const problems = [];
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() === 'error') {
        const t = m.text();
        if (/favicon|Failed to load resource: the server responded with a status of (401|404)/.test(t) && !/\/api\/(?!v1\/auth\/me)/.test(t)) return;
        problems.push(`konsol: ${t.slice(0, 200)}`);
      }
    });
    page.on('response', (r) => {
      const u = r.url();
      if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me')) problems.push(`HTTP ${r.status()} ${u.replace(UI, '')}`);
    });
    await page.goto(`${UI}${route}`, { waitUntil: 'networkidle2', timeout: 180000 });
    if (waitFor) await page.waitForSelector(waitFor, { timeout: 120000 });
    await new Promise((r) => setTimeout(r, 400));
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

  const shot = (page, name) => page.screenshot({ path: path.join(OUT, `${name}.png`), fullPage: true }).catch(() => {});
  const clickByText = async (page, selector, re) => {
    const handle = await page.evaluateHandle((sel, source) => {
      const rx = new RegExp(source);
      return [...document.querySelectorAll(sel)].find((el) => rx.test(el.textContent || ''));
    }, selector, re.source);
    const el = handle.asElement();
    assert.ok(el, `${selector} içinde ${re} bulunamadı`);
    await el.click();
  };

  try {
    for (const lang of ['tr', 'en']) {
      await step(`Boru Hattı → Gürültü yönetimi (${lang})`, async () => {
        const { page, problems } = await open('/pipeline?tab=noise', { lang, waitFor: '[data-testid="noise-view"]' });
        const checks = await page.$$eval('[data-testid="noise-readiness"] > span', (els) => els.length);
        assert.ok(checks >= 5, `hazırlık listesi en az 5 madde göstermeli: ${checks}`);
        const text = await checkText(page, problems, 'gürültü yönetimi sayfası');
        assert.ok(lang === 'tr' ? /Bekleyen öneri/.test(text) && /Etkin kurallar/.test(text) : /Pending suggestions/.test(text) && /Active rules/.test(text), 'başlıklar seçilen dilde olmalı');
        assert.ok(await page.$('[data-testid="noise-settings"]') || /Ayarlar|Settings/.test(text), 'ayarlar bölümü ulaşılabilir olmalı');
        await shot(page, `noise-${lang}`);
        await page.close();
      });
    }

    await step('Onay sayfası: geçersiz bağlantı (oturumsuz, kenar çubuğu yok)', async () => {
      const fake = `qsa_${'A'.repeat(43)}`;
      const { page, problems } = await open(`/a/${fake}`, { withSession: false, waitFor: '[data-testid="action-state-invalid"]' });
      assert.equal(await page.$('[data-testid="sidebar-nav-guardium"]'), null, 'herkese açık sayfada kenar çubuğu olmamalı');
      assert.ok(!page.url().includes('/login'), 'oturumsuz kişi girişe yönlendirilmemeli');
      const text = await checkText(page, problems, 'geçersiz bağlantı');
      assert.ok(/geçerli değil/.test(text), `geçersiz bağlantı mesajı: ${text.slice(0, 120)}`);
      await shot(page, 'action-invalid');
      await page.close();
    });

    await step('Onay sayfası: geçerli bağlantı değişiklik yapmadan önizleme gösterir', async () => {
      const created = await api(cookies, csrf, 'POST', '/api/v1/guardium/ignore/proposals', { tuple: PROBE });
      assert.equal(created.status, 200, `elle öneri: HTTP ${created.status} ${JSON.stringify(created.body)}`);
      const id = created.body.proposal.id;
      try {
        const settings = (await api(cookies, csrf, 'GET', '/api/v1/guardium/ignore/settings')).body.settings;
        if (!settings.enabled) {
          console.log('      (özellik kapalı: bağlantı üretilemez; önizleme adımı atlandı — ayarlardan özelliği açın)');
          return;
        }
        const link = await api(cookies, csrf, 'POST', `/api/v1/guardium/ignore/proposals/${id}/link`, { action: 'ignore' });
        assert.equal(link.status, 200, `bağlantı üretimi: HTTP ${link.status} ${JSON.stringify(link.body)}`);
        const token = link.body.url.split('/a/')[1];
        for (const lang of ['tr', 'en']) {
          const { page, problems } = await open(`/a/${token}`, { lang, withSession: false, waitFor: '[data-testid="action-ready"]' });
          const text = await checkText(page, problems, `onay sayfası (${lang})`);
          assert.ok(text.includes(PROBE.db_user) && text.includes(PROBE.client_ip) && text.includes(PROBE.source_program), 'demet alanları görünmeli');
          assert.ok(await page.$('[data-testid="action-willdo"]'), 'ne olacağı listesi görünmeli');
          assert.ok(await page.$('[data-testid="action-confirm"]'), 'onay düğmesi görünmeli');
          assert.equal(await page.$eval('[data-testid="action-ttl"]', (el) => el.tagName), 'SELECT');
          await shot(page, `action-ready-${lang}`);
          if (lang === 'en') {
            await page.click('[data-testid="action-cancel"]');
            await page.waitForSelector('[data-testid="action-cancelled"]', { timeout: 10000 });
          }
          await page.close();
        }
        // Opening the page and cancelling must change nothing: the suggestion is still pending, the link is unused.
        const after = await api(cookies, csrf, 'GET', `/api/v1/guardium/ignore/proposals/${id}`);
        assert.equal(after.body.proposal.status, 'pending', 'öneri hâlâ bekleyen olmalı');
        const prev = await fetch(`${API}/api/v1/actions/preview?token=${encodeURIComponent(token)}`).then((r) => r.json());
        assert.equal(prev.state, 'ok', 'bağlantı kullanılmamış olmalı (GET tüketmez)');
      } finally {
        await api(cookies, csrf, 'POST', `/api/v1/guardium/ignore/proposals/${id}/decline`, { snooze_days: 1, note: 'duman testi' });
      }
    });

    if (APPLY) {
      await step('Uçtan uca (gerçek CM): onay sayfasından uygula → etkin listede gör → arayüzden geri al', async () => {
        const settings = (await api(cookies, csrf, 'GET', '/api/v1/guardium/ignore/settings')).body.settings;
        assert.ok(settings.enabled && settings.policy_name, 'ayarlarda özellik açık ve politika seçili olmalı');
        const created = await api(cookies, csrf, 'POST', '/api/v1/guardium/ignore/proposals', { tuple: PROBE });
        assert.equal(created.status, 200, `elle öneri: ${JSON.stringify(created.body)}`);
        const id = created.body.proposal.id;
        const link = await api(cookies, csrf, 'POST', `/api/v1/guardium/ignore/proposals/${id}/link`, { action: 'ignore' });
        assert.equal(link.status, 200, JSON.stringify(link.body));
        const token = link.body.url.split('/a/')[1];
        const { page, problems } = await open(`/a/${token}`, { withSession: false, waitFor: '[data-testid="action-ready"]' });
        await page.select('[data-testid="action-ttl"]', '1');
        await page.click('[data-testid="action-confirm"]');
        await page.waitForSelector('[data-testid="action-done"], [data-testid="action-error"]', { timeout: 180000 });
        const text = await checkText(page, problems, 'uygulama sonucu');
        assert.ok(await page.$('[data-testid="action-done"]'), `uygulanamadı: ${text.slice(0, 300)}`);
        await shot(page, 'action-done');
        await page.close();
        const rules = await api(cookies, csrf, 'GET', '/api/v1/guardium/ignore/rules?status=active');
        const rule = (rules.body.rules || []).find((r) => r.tuple && r.tuple.db_user === PROBE.db_user);
        assert.ok(rule, 'etkin ignore listesinde sentetik demet olmalı');
        assert.ok(rule.expires_at, '1 günlük süre yazılmış olmalı');

        // Undo from the UI.
        const noise = await open('/pipeline?tab=noise&sub=rules', { waitFor: '[data-testid="noise-view"]' });
        const rows = await noise.page.$$('tr');
        let clicked = false;
        for (const row of rows) {
          const t = await row.evaluate((el) => el.textContent || '');
          if (t.includes(PROBE.db_user) && /Geri al|Revert/.test(t)) {
            const btn = await row.$('button');
            if (btn) { await btn.click(); clicked = true; break; }
          }
        }
        assert.ok(clicked, 'etkin ignore satırında "Geri al" düğmesi bulunmalı');
        await noise.page.waitForSelector('[data-testid="noise-revert-modal"]', { timeout: 10000 });
        await clickByText(noise.page, '[role="dialog"] button', /Geri al|Revert/);
        await noise.page.waitForSelector('[data-testid="noise-flash"]', { timeout: 180000 });
        await shot(noise.page, 'noise-after-revert');
        await noise.page.close();
        const after = await api(cookies, csrf, 'GET', '/api/v1/guardium/ignore/rules');
        const done = (after.body.rules || []).find((r) => r.id === rule.id);
        assert.equal(done && done.status, 'reverted', `geri alınmış olmalı: ${JSON.stringify(done && done.status)}`);
      });
    }
  } finally {
    await browser.close();
  }
  if (failures.length) {
    console.error(`\n${failures.length} adım başarısız:\n - ${failures.join('\n - ')}`);
    process.exit(1);
  }
  console.log(`\nTüm adımlar temiz. Ekran görüntüleri: ${OUT}`);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
