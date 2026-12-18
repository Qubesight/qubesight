// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Authentication UI smoke test: forced password change, password policy violation messages, idle warning/logout.
 *
 * Creates a temporary account with the admin API token (skipped if identity-manager separation of duties is enforced); with that account in a headless browser:
 *   1. login -> any page redirects to /change-password,
 *   2. weak password -> localized violation list,
 *   3. valid password -> redirects to the home page,
 *   4. idle: the warning shows when time is advanced; on expiry it lands on /login?reason=idle and the info message is shown.
 * Deletes the temporary account at the end. The password is typed into the UI only for this temporary account (test environment, self-generated value).
 *
 * Usage: QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/auth-ux-smoke.cjs [--lang=tr|en]
 */
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses its own self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const LANG = (process.argv.find((a) => a.startsWith('--lang=')) || '--lang=tr').split('=')[1];
const T = {
  tr: { forced: 'parolanızı değiştirmeniz gerekiyor', violations: 'Parola politikaya uymuyor', minLen: 'en az', idleWarn: 'Oturum kapanmak üzere', idleNotice: 'hareketsizlik nedeniyle' },
  en: { forced: 'change your password before continuing', violations: 'The password does not meet the policy', minLen: 'at least', idleWarn: 'Session about to expire', idleNotice: 'inactivity' },
}[LANG];

async function api(method, path, { cookies, csrf, body } = {}) {
  const headers = { 'Content-Type': 'application/json' };
  if (cookies) headers.Cookie = cookies.map((c) => `${c.name}=${c.value}`).join('; ');
  if (csrf) headers['X-CSRF-Token'] = csrf;
  const res = await fetch(`${API}${path}`, { method, headers, body: body ? JSON.stringify(body) : undefined });
  let json = null;
  try {
    json = await res.json();
  } catch {
    /* no body */
  }
  return { status: res.status, json, res };
}

async function login(username, password) {
  const r = await api('POST', '/api/v1/auth/login', { body: { username, password } });
  assert.equal(r.status, 200, `giriş başarısız (${username}): ${r.status}`);
  const cookies = r.res.headers.getSetCookie().map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  return { cookies, csrf: r.json.csrf_token, body: r.json };
}

const step = (msg) => console.log(`• ${msg}`);

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const admin = await login(process.env.QS_SMOKE_USER, process.env.QS_SMOKE_PASSWORD);
  const tag = crypto.randomBytes(3).toString('hex');
  const username = `zz-smoke-${tag}`;
  const created = await api('POST', '/api/v1/assurance/users', { cookies: admin.cookies, csrf: admin.csrf, body: { username, role: 'analyst', display_name: 'Duman testi' } });
  if (created.status === 403) {
    console.log('ATLANDI: görev ayrılığı zorunlu; yönetici hesap oluşturamıyor (hesap yöneticisi gerekir).');
    return;
  }
  assert.equal(created.status, 201, `hesap oluşturulamadı: ${created.status} ${JSON.stringify(created.json)}`);
  const temp = created.json.temporary_password;
  const userId = created.json.user?.id || created.json.id;
  assert.ok(temp, 'geçici parola dönmedi');
  const strong = `Zq7-Kitap-Defter-${crypto.randomInt(1000, 9999)}`;

  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  try {
    const session = await login(username, temp);
    assert.equal(session.body.must_change_password, true, 'geçici parolayla giriş parola değişikliği istemeli');
    const page = await browser.newPage();
    await page.setViewport({ width: 1280, height: 900 });
    await page.evaluateOnNewDocument((lang) => {
      try {
        localStorage.setItem('qubesight-locale', lang);
      } catch {
        /* storage unavailable */
      }
      // Fake clock that advances time for the idle test (real timers keep running).
      const real = Date.now.bind(Date);
      window.__skew = 0;
      Date.now = () => real() + window.__skew;
    }, LANG);
    for (const c of session.cookies) await page.setCookie({ ...c, url: UI });
    const text = () => page.evaluate(() => document.body.innerText || '');

    step('zorunlu değişiklik: herhangi bir sayfa /change-password’a yönlenir');
    await page.goto(`${UI}/guardium?tab=health`, { waitUntil: 'networkidle2', timeout: 120000 });
    await page.waitForFunction(() => location.pathname === '/change-password', { timeout: 30000, polling: 200 });
    assert.ok((await text()).toLowerCase().includes(T.forced), 'zorunlu değişiklik açıklaması görünmeli');
    assert.equal(await page.evaluate(() => !!document.querySelector('aside')), false, 'zorunlu değişiklikte kenar çubuğu görünmemeli');

    step('zayıf parola: yerelleştirilmiş ihlal listesi');
    const fill = async (cur, next, again) => {
      const inputs = await page.$$('input[type=password]');
      assert.equal(inputs.length, 3);
      for (const [i, v] of [cur, next, again].entries()) {
        await inputs[i].click({ clickCount: 3 });
        await inputs[i].type(v);
      }
    };
    await fill(temp, 'short', 'short');
    await page.click('button[type=submit]');
    await page.waitForFunction((s) => document.body.innerText.includes(s), { timeout: 30000, polling: 200 }, T.violations);
    const body = await text();
    assert.ok(body.toLowerCase().includes(T.minLen), `en az uzunluk ihlali görünmeli: ${body.slice(0, 400)}`);
    assert.equal(new URL(page.url()).pathname, '/change-password', 'reddedilen parola sayfada kalmalı');

    step('geçerli parola: ana sayfaya yönlenir ve kenar çubuğu gelir');
    await page.reload({ waitUntil: 'networkidle2' });
    await fill(temp, strong, strong);
    await page.click('button[type=submit]');
    await page.waitForFunction(() => location.pathname !== '/change-password', { timeout: 60000, polling: 200 });
    await page.waitForSelector('aside', { timeout: 60000 });

    // The dev server may reload the page when it first compiles a route; the fake clock is reset in the new document. So
    // the skew is re-applied on every poll (the reloaded document restarts the counter; once the skew is applied it looks expired again).
    step('boşta kalma: uyarı görünür');
    await page.waitForFunction(
      (s, skew) => {
        window.__skew = skew; // policy idle timeout is 15 min
        return document.body.innerText.includes(s);
      },
      { timeout: 20000, polling: 200 },
      T.idleWarn,
      14.6 * 60 * 1000,
    );

    step('boşta kalma: süre dolunca /login?reason=idle ve bilgi iletisi');
    await page.waitForFunction(
      (skew) => {
        window.__skew = skew;
        return location.pathname === '/login' && location.search.includes('reason=idle');
      },
      { timeout: 25000, polling: 200 },
      16 * 60 * 1000,
    );
    // After a full page navigation, waits can stick to the old document context, so the text is polled manually in the new document.
    let notice = false;
    for (let i = 0; i < 50 && !notice; i++) {
      notice = await page.evaluate((x) => document.body.innerText.toLowerCase().includes(x), T.idleNotice).catch(() => false);
      if (!notice) await new Promise((r) => setTimeout(r, 200));
    }
    assert.ok(notice, `bilgi iletisi görünmedi (adres ${page.url()}): ${(await text()).slice(0, 300)}`);
    console.log('TAMAM: parola değişikliği ve boşta kalma akışları çalışıyor.');
  } finally {
    await browser.close();
    if (userId) {
      const del = await api('DELETE', `/api/v1/assurance/users/${userId}`, { cookies: admin.cookies, csrf: admin.csrf });
      console.log(`geçici hesap silindi (${del.status})`);
    }
  }
})().catch((e) => {
  console.error('BAŞARISIZ:', e.message || e);
  process.exit(1);
});
