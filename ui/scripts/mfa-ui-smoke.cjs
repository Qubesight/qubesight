// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Built-in two-step verification (MFA) UI smoke test: real control plane + real browser + the RFC 6238 generator in the script.
 *
 * Stack it runs on: scripts/sso-e2e/up.sh (disposable PostgreSQL/ClickHouse, the REAL control-plane binary, Next dev on :3100). This script runs with the stack's
 * admin password and with disposable test accounts it creates itself; it does not touch any shared server or the dev server on :3000.
 * The authenticator app is replaced by a TOTP generator derived from the on-screen "enter the key manually" text (a real phone app and
 * scanning the QR code with a camera are not tested by this script: for the QR only presence/visibility is checked).
 *
 *   1. Voluntary enrollment (analyst): set up -> password -> QR + manual key -> wrong code rejected -> correct code -> 10 recovery codes (format, shown once,
 *      cannot finish without the "I saved them" confirmation) -> status "On".
 *   2. Login second step: code screen after the password (password field and SSO button disappear), wrong code, submit disabled with a malformed code, go back, correct code.
 *   3. Login with a recovery code (lowercase / without dashes also accepted) -> redirected to the account security page, "you used a recovery code" notice, address bar
 *      cleared; the same code does not work a second time.
 *   4. Management: regenerate recovery codes (old ones invalid), change device (old device's code fails, the new one works), turn off.
 *   5. Admin policy: while the admin's own account has no MFA the requirement cannot be saved (warning + save button disabled); after MFA "required for admins" is saved;
 *      an admin without MFA is held at the enrollment gate on login (narrow shell, navigation redirected back, no skip), and after enrolling returns to the page they wanted;
 *      cannot be turned off while required.
 *   6. Users tab: MFA column; "Reset MFA" (absent on own row) sends the account back to the enrollment gate.
 *   7. Policy off: the account security page informs, no set-up button; the requirement also applies to open sessions and the gate lifts when the policy is reverted.
 *   8. No console errors, no unexpected 4xx/5xx, no raw i18n key and no horizontal overflow (TR/EN, desktop/narrow screen).
 *
 * Usage: QS_SMOKE_USER=admin QS_SMOKE_PASSWORD=... [QS_UI_URL=http://localhost:3100 QS_API_URL=http://127.0.0.1:18090]
 *           node scripts/mfa-ui-smoke.cjs [--lang=tr|en] [--shots=DIR]
 * The script temporarily turns MFA on for the admin account and turns it off at the end; if interrupted, reset the stack for the next run (scripts/sso-e2e/reset.sh).
 */
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const ts = require('typescript');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3100').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'http://127.0.0.1:18090').replace(/\/$/, '');
const LANG = (process.argv.find((a) => a.startsWith('--lang=')) || '--lang=tr').split('=')[1];
const SHOTS = (process.argv.find((a) => a.startsWith('--shots=')) || '').split('=')[1] || '';
const RUN = Date.now().toString(36).slice(-5);

// Texts are read from the dictionary files: when the dictionary changes the script expects the same text.
function loadMfaDict(lang) {
  const text = fs.readFileSync(path.join(__dirname, `../src/i18n/dictionaries/mfa.${lang}.ts`), 'utf8');
  const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const mod = { exports: {} };
  new Function('module', 'exports', js)(mod, mod.exports);
  return mod.exports.default.mfa;
}
const D = loadMfaDict(LANG);

const step = (m) => console.log(`• ${m}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const problems = [];
const allowed = new Set(); // API responses that are EXPECTED to fail at this stage: "401 /api/v1/auth/mfa/verify"

// ---- RFC 6238 (SHA1, 6 hane, 30 sn) ----
function b32decode(s) {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const ch of s.replace(/[\s=]/g, '').toUpperCase()) {
    const v = alphabet.indexOf(ch);
    assert.ok(v >= 0, `geçersiz base32 simgesi: ${ch}`);
    bits += v.toString(2).padStart(5, '0');
  }
  const bytes = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) bytes.push(parseInt(bits.slice(i, i + 8), 2));
  return Buffer.from(bytes);
}
function totpAt(secret, stepNo) {
  const buf = Buffer.alloc(8);
  buf.writeBigUInt64BE(BigInt(stepNo));
  const h = crypto.createHmac('sha1', b32decode(secret)).update(buf).digest();
  const off = h[h.length - 1] & 0xf;
  const bin = ((h[off] & 0x7f) << 24) | (h[off + 1] << 16) | (h[off + 2] << 8) | h[off + 3];
  return String(bin % 1_000_000).padStart(6, '0');
}
// Server rule: of the steps [now-1, now+1] only one STRICTLY GREATER than the LAST ACCEPTED passes (reuse protection).
// Picks the smallest valid step; if none, waits for the next 30 s window.
class Authenticator {
  constructor(secret) {
    this.secret = secret;
    this.last = 0;
  }
  async next() {
    for (;;) {
      const cur = Math.floor(Date.now() / 30000);
      const cand = Math.max(this.last + 1, cur - 1);
      if (cand <= cur + 1) {
        this.last = cand;
        return totpAt(this.secret, cand);
      }
      await sleep(1000);
    }
  }
}

// ---- API ----
async function api(method, p, { cookies, csrf, body } = {}) {
  const headers = { 'Content-Type': 'application/json' };
  if (cookies) headers.Cookie = cookies.map((c) => `${c.name}=${c.value}`).join('; ');
  if (csrf) headers['X-CSRF-Token'] = csrf;
  const res = await fetch(`${API}${p}`, { method, headers, body: body ? JSON.stringify(body) : undefined });
  let json = null;
  try {
    json = await res.json();
  } catch {
    /* no body */
  }
  return { status: res.status, json, res };
}
const cookiesOf = (res) =>
  res.headers.getSetCookie().map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });

async function apiLogin(username, password) {
  const r = await api('POST', '/api/v1/auth/login', { body: { username, password } });
  return { ...r, session: r.status === 200 ? { cookies: cookiesOf(r.res), csrf: r.json.csrf_token } : null };
}
async function adminLogin() {
  const r = await apiLogin(process.env.QS_SMOKE_USER, process.env.QS_SMOKE_PASSWORD);
  assert.equal(r.status, 200, `yönetici girişi başarısız (${r.status}${r.json && r.json.error === 'mfa_required' ? ': yönetici hesabında önceki bir koşudan MFA kalmış; scripts/sso-e2e/reset.sh çalıştırın' : ''})`);
  return r.session;
}

// Disposable test account: created through the admin API, temporary password changed through the API (the forced password change on first login is lifted).
async function makeUser(admin, username, role) {
  const initial = `Tmp-${crypto.randomBytes(9).toString('base64url')}-1aA`;
  const final = `Pw-${crypto.randomBytes(12).toString('base64url')}-9zZ!`;
  const c = await api('POST', '/api/v1/assurance/users', { cookies: admin.cookies, csrf: admin.csrf, body: { username, display_name: `Duman ${username}`, role, password: initial } });
  assert.ok(c.status < 300, `hesap açılamadı (${username}): ${c.status} ${JSON.stringify(c.json).slice(0, 200)}`);
  const l = await apiLogin(username, initial);
  assert.equal(l.status, 200, `ilk giriş: ${l.status}`);
  const ch = await api('POST', '/api/v1/auth/change-password', { cookies: l.session.cookies, csrf: l.session.csrf, body: { current_password: initial, new_password: final } });
  assert.equal(ch.status, 200, `parola değiştirilemedi: ${ch.status} ${JSON.stringify(ch.json).slice(0, 200)}`);
  return { username, password: final, id: (c.json && (c.json.id || (c.json.user && c.json.user.id))) || null };
}

async function setPolicy(admin, body) {
  const r = await api('PUT', '/api/v1/assurance/identity/mfa-policy', { cookies: admin.cookies, csrf: admin.csrf, body });
  assert.equal(r.status, 200, `MFA ilkesi kaydedilemedi: ${r.status} ${JSON.stringify(r.json).slice(0, 200)}`);
  return r.json;
}

// Adds MFA to the admin account through the API (so the admin password is not typed in the browser).
async function enrolViaApi(session, password) {
  const b = await api('POST', '/api/v1/auth/mfa/enroll/begin', { cookies: session.cookies, csrf: session.csrf, body: { password } });
  assert.equal(b.status, 200, `kayıt başlatılamadı: ${b.status} ${JSON.stringify(b.json).slice(0, 200)}`);
  const auth = new Authenticator(b.json.secret);
  const c = await api('POST', '/api/v1/auth/mfa/enroll/confirm', { cookies: session.cookies, csrf: session.csrf, body: { enroll_token: b.json.enroll_token, code: await auth.next() } });
  assert.equal(c.status, 200, `kayıt tamamlanamadı: ${c.status} ${JSON.stringify(c.json).slice(0, 200)}`);
  return { auth, codes: c.json.recovery_codes };
}

// ---- browser helpers ----
function watch(page, label) {
  page.on('console', (m) => {
    if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push(`[${label}] konsol: ${m.text().slice(0, 200)}`);
  });
  page.on('pageerror', (e) => problems.push(`[${label}] sayfa hatası: ${String(e.message).slice(0, 200)}`));
  page.on('response', (r) => {
    const u = r.url();
    if (r.status() < 400 || !u.startsWith(UI) || !/\/api\//.test(u)) return;
    const p = u.replace(UI, '').split('?')[0];
    if (r.status() === 401 && p === '/api/v1/auth/me') return; // the shell's session probe on opening a page without a session
    if (allowed.has(`${r.status()} ${p}`)) return;
    problems.push(`[${label}] ${r.status()} ${p}`);
  });
}
async function setLang(page) {
  await page.evaluateOnNewDocument((lang) => {
    try {
      localStorage.setItem('qubesight-locale', lang);
    } catch {
      /* no storage */
    }
  }, LANG);
}
async function injectSession(page, session) {
  for (const c of session.cookies) await page.setCookie({ name: c.name, value: c.value, url: UI, httpOnly: c.name === 'qubesight_session', sameSite: 'Lax' });
}
async function setReactInput(page, selector, value) {
  await page.waitForSelector(selector, { timeout: 20000 });
  await page.$eval(
    selector,
    (el, v) => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    },
    value,
  );
}
const textOf = (page) => page.evaluate(() => document.body.innerText);
const testid = (id) => `[data-testid=${id}]`;
async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, `${name}-${LANG}.png`), fullPage: true });
}
async function noHorizontalOverflow(page, label) {
  const o = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  if (o > 4) problems.push(`[${label}] yatay taşma: ${o}px`);
}
async function noRawKeys(page, label) {
  const m = (await textOf(page)).match(/\b(?:mfa|login|assurance|sidebarX|sso)\.[a-zA-Z]+\.[a-zA-Z.]+\b/);
  if (m) problems.push(`[${label}] ham i18n anahtarı: ${m[0]}`);
}
async function hygiene(page, label) {
  await noRawKeys(page, label);
  await noHorizontalOverflow(page, label);
}
async function newPage(browser, label, session) {
  const ctx = await browser.createBrowserContext();
  const page = await ctx.newPage();
  await setLang(page);
  watch(page, label);
  await page.setViewport({ width: 1280, height: 900 });
  if (session) {
    await page.goto(`${UI}/login`, { waitUntil: 'domcontentloaded' });
    await injectSession(page, session);
  }
  return { ctx, page };
}

// Types the username/password on the login page and submits (a disposable test account created by the script; the password is not printed).
async function uiLogin(page, username, password) {
  await page.goto(`${UI}/login`, { waitUntil: 'networkidle0' });
  await setReactInput(page, 'form input[type=text]', username);
  await setReactInput(page, 'form input[type=password]', password);
  await page.click('form button[type=submit]');
}
const leftLogin = (page) => page.waitForFunction(() => location.pathname !== '/login', { timeout: 30000 });
const pathOf = (page) => new URL(page.url()).pathname;

async function clickWhenEnabled(page, selector) {
  await page.waitForSelector(`${selector}:not([disabled])`, { timeout: 20000 });
  await page.click(selector);
}
async function readSecret(page) {
  await page.waitForSelector(`${testid('mfa-secret')} code`, { timeout: 20000 });
  const raw = await page.$eval(`${testid('mfa-secret')} code`, (e) => e.textContent || '');
  return raw.replace(/\s+/g, '');
}
async function readCodes(page) {
  await page.waitForSelector(testid('mfa-recovery-codes'), { timeout: 20000 });
  const codes = await page.$$eval(testid('mfa-code-item'), (els) => els.map((e) => (e.textContent || '').trim()));
  assert.equal(codes.length, 10, 'tam 10 kurtarma kodu gösterilmeli');
  for (const c of codes) assert.match(c, /^[A-HJKMNP-TV-Z2-9]{5}-[A-HJKMNP-TV-Z2-9]{5}$/, `kurtarma kodu biçimi: ${c}`);
  assert.equal(new Set(codes).size, 10, 'kurtarma kodları birbirinden farklı olmalı');
  return codes;
}
// Recovery codes screen: cannot be finished without the "I saved them" confirmation.
async function finishCodes(page) {
  assert.equal(await page.$eval(testid('mfa-codes-finish'), (e) => e.disabled), true, 'onay kutusu işaretlenmeden "Bitir" kapalı olmalı');
  await page.click(testid('mfa-codes-saved'));
  await clickWhenEnabled(page, testid('mfa-codes-finish'));
}
// Step 1 of the enrollment wizard: password (+ the current code if the device is being changed) -> QR + key. Returns the secret key.
async function beginEnrol(page, password, code) {
  await setReactInput(page, testid('mfa-begin-password'), password);
  if (code !== undefined) await setReactInput(page, testid('mfa-begin-code'), code);
  await clickWhenEnabled(page, testid('mfa-begin-submit'));
  await page.waitForSelector(`${testid('mfa-enroll')}[data-step=scan]`, { timeout: 20000 });
  return readSecret(page);
}
async function confirmEnrol(page, code) {
  await setReactInput(page, testid('mfa-confirm-code'), code);
  await clickWhenEnabled(page, testid('mfa-confirm'));
}
const accountState = (page) => page.$eval(testid('mfa-state'), (e) => e.getAttribute('data-state'));

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const cleanup = [];
  try {
    const admin = await adminLogin();
    const pol0 = await api('GET', '/api/v1/assurance/identity/mfa-policy', { cookies: admin.cookies });
    assert.equal(pol0.status, 200, 'MFA ilke ucu okunamadı');
    assert.equal(pol0.json.policy.enabled, true, 'bu duman testi MFA ilkesinin açık olduğu temiz bir yığın ister');
    assert.equal(pol0.json.policy.required, 'none', 'bu duman testi zorunluluğun kapalı olduğu temiz bir yığın ister (scripts/sso-e2e/reset.sh)');
    cleanup.push(async () => setPolicy(admin, { enabled: true, required: 'none' }));

    const ayse = await makeUser(admin, `ayse-${RUN}`, 'analyst');
    const ops = await makeUser(admin, `ops-${RUN}`, 'admin');
    step(`test hesapları: ${ayse.username} (analyst), ${ops.username} (admin)`);

    // =========================================================================================================================================
    // 1. Voluntary enrollment
    // =========================================================================================================================================
    step('1. gönüllü kayıt: giriş → Hesap güvenliği → QR/anahtar → kod → kurtarma kodları');
    const A = await newPage(browser, 'ayşe-kayıt');
    await uiLogin(A.page, ayse.username, ayse.password);
    await leftLogin(A.page);
    await A.page.goto(`${UI}/account/security`, { waitUntil: 'networkidle0' });
    await A.page.waitForSelector(testid('mfa-state'), { timeout: 30000 });
    assert.equal(await accountState(A.page), 'off', 'başlangıçta MFA kapalı');
    assert.ok(await A.page.$(testid('nav-account-security')), 'kenar çubuğunda Hesap güvenliği bağlantısı olmalı');
    assert.equal(await A.page.$(testid('mfa-manage')), null, 'MFA yokken yönetim paneli görünmemeli');
    await shot(A.page, '01-security-off');
    await hygiene(A.page, 'güvenlik (kapalı)');

    await A.page.click(testid('mfa-start'));
    await A.page.waitForSelector(testid('mfa-begin'), { timeout: 10000 });
    assert.equal(await A.page.$(testid('mfa-begin-code')), null, 'ilk kurulumda "mevcut kod" alanı olmamalı');
    // wrong password: rejected, the wizard stays on step 1, the session is not dropped
    allowed.add('400 /api/v1/auth/mfa/enroll/begin');
    await setReactInput(A.page, testid('mfa-begin-password'), 'yanlis-parola-1A!');
    await clickWhenEnabled(A.page, testid('mfa-begin-submit'));
    await A.page.waitForSelector(testid('mfa-begin-error'), { timeout: 15000 });
    assert.ok((await A.page.$eval(testid('mfa-begin-error'), (e) => e.innerText)).includes(D.account.errors.invalid_password), 'yanlış parola iletisi');
    assert.equal(pathOf(A.page), '/account/security', 'yanlış parola oturumu düşürmemeli');
    allowed.delete('400 /api/v1/auth/mfa/enroll/begin');
    const secretA = await beginEnrol(A.page, ayse.password);
    assert.match(secretA, /^[A-Z2-7]{32}$/, `gizli anahtar 32 karakter base32 olmalı: ${secretA.length}`);
    assert.ok(await A.page.$(`${testid('mfa-qr')} svg`), 'QR kodu çizilmeli');
    assert.equal(await A.page.$eval(testid('mfa-account'), (e) => e.textContent), ayse.username, 'hesap adı QR/etiket');
    await shot(A.page, '02-enroll-scan');
    await hygiene(A.page, 'kayıt (tarama)');

    // the submit button is enabled only with a 6-digit code (so attempts are not wasted)
    await setReactInput(A.page, testid('mfa-confirm-code'), '12345');
    assert.equal(await A.page.$eval(testid('mfa-confirm'), (e) => e.disabled), true, '5 haneli kodla gönder kapalı olmalı');
    // wrong code: error, stays on the same step
    allowed.add('400 /api/v1/auth/mfa/enroll/confirm');
    await confirmEnrol(A.page, '000000');
    await A.page.waitForSelector(testid('mfa-confirm-error'), { timeout: 15000 });
    assert.ok((await A.page.$eval(testid('mfa-confirm-error'), (e) => e.innerText)).includes(D.account.errors.mfa_invalid_code), 'yanlış kod iletisi');
    assert.equal(await A.page.$eval(testid('mfa-enroll'), (e) => e.getAttribute('data-step')), 'scan');
    allowed.delete('400 /api/v1/auth/mfa/enroll/confirm');

    const authA = new Authenticator(secretA);
    await confirmEnrol(A.page, await authA.next());
    const codesA = await readCodes(A.page);
    await shot(A.page, '03-recovery-codes');
    await hygiene(A.page, 'kurtarma kodları');
    // if an in-app link is clicked with unsaved codes a confirmation is asked; on cancel the page stays and the codes remain (beforeunload only catches closing the page)
    {
      let dialogs = 0;
      const onDialog = (d) => { dialogs += 1; void d.dismiss(); };
      A.page.on('dialog', onDialog);
      const nav = await A.page.$('[data-testid="sidebar-navigation"] a[href^="/"]:not([href="/account/security"])');
      assert.ok(nav, 'kenar çubuğunda gezinme bağlantısı bulunmalı');
      await nav.click();
      await new Promise((r) => setTimeout(r, 1200));
      assert.equal(dialogs, 1, 'kayıtsız kodlarla uygulama içi gezinmede onay sorulmalı');
      assert.equal(pathOf(A.page), '/account/security', 'vazgeçilince sayfada kalınmalı');
      assert.ok(await A.page.$(testid('mfa-recovery-codes')), 'vazgeçilince kodlar yerinde kalmalı');
      A.page.off('dialog', onDialog);
    }
    await finishCodes(A.page);
    await A.page.waitForSelector(testid('mfa-flash'), { timeout: 20000 });
    await A.page.waitForSelector(`${testid('mfa-state')}[data-state=on]`, { timeout: 20000 });
    assert.equal(await A.page.$eval(testid('mfa-recovery-left'), (e) => e.textContent), '10');
    assert.ok(await A.page.$(testid('mfa-manage')), 'MFA açıkken yönetim paneli görünmeli');
    assert.equal(await A.page.$(testid('mfa-recovery-low')), null, '10 kod varken "azaldı" uyarısı çıkmamalı');
    await shot(A.page, '04-security-on');
    await hygiene(A.page, 'güvenlik (açık)');
    // recovery codes are not shown again: after a page refresh only the count remains
    await A.page.reload({ waitUntil: 'networkidle0' });
    await A.page.waitForSelector(`${testid('mfa-state')}[data-state=on]`, { timeout: 20000 });
    assert.equal(await A.page.$(testid('mfa-recovery-codes')), null, 'kurtarma kodları yenilemede tekrar gösterilmemeli');
    await A.ctx.close();

    // =========================================================================================================================================
    // 2. Login second step
    // =========================================================================================================================================
    step('2. giriş ikinci adımı: kod ekranı, yanlış kod, geri dön, doğru kod');
    const B = await newPage(browser, 'ayşe-giriş');
    allowed.add('401 /api/v1/auth/login');
    await uiLogin(B.page, ayse.username, ayse.password);
    await B.page.waitForSelector(testid('mfa-step'), { timeout: 30000 });
    assert.equal(await B.page.$('form input[type=password]'), null, 'ikinci adımda parola alanı kalkmalı');
    assert.equal(await B.page.$(testid('sso-button')), null, 'ikinci adımda SSO düğmesi gösterilmemeli');
    assert.equal(pathOf(B.page), '/login', 'ikinci adımda oturum açılmamış olmalı (yönlenme yok)');
    const meBefore = await B.page.evaluate(async () => (await fetch('/api/v1/auth/me', { credentials: 'include' })).status);
    assert.equal(meBefore, 401, 'kod girilmeden oturum olmamalı');
    assert.equal(await B.page.$eval(testid('mfa-code'), (e) => e.getAttribute('autocomplete')), 'one-time-code');
    assert.equal(await B.page.$eval(testid('mfa-submit'), (e) => e.disabled), true, 'boş kodla gönder kapalı');
    await setReactInput(B.page, testid('mfa-code'), '12345');
    assert.equal(await B.page.$eval(testid('mfa-submit'), (e) => e.disabled), true, '5 haneli kodla gönder kapalı');
    await shot(B.page, '05-login-mfa-step');
    await hygiene(B.page, 'giriş (2. adım)');

    allowed.add('401 /api/v1/auth/mfa/verify');
    await setReactInput(B.page, testid('mfa-code'), '000000');
    await clickWhenEnabled(B.page, testid('mfa-submit'));
    await B.page.waitForSelector(testid('mfa-error'), { timeout: 15000 });
    assert.ok((await B.page.$eval(testid('mfa-error'), (e) => e.innerText)).includes(D.login.errors.invalid), 'yanlış kod iletisi');
    assert.equal(await B.page.$eval(testid('mfa-code'), (e) => e.value), '', 'yanlış kodun ardından alan boşalmalı');
    allowed.delete('401 /api/v1/auth/mfa/verify');
    // go back: password step, password field empty
    await B.page.click(testid('mfa-back'));
    await B.page.waitForSelector('form input[type=password]', { timeout: 10000 });
    assert.equal(await B.page.$eval('form input[type=password]', (e) => e.value), '', 'geri dönünce parola boş olmalı');
    assert.equal(await B.page.$(testid('mfa-step')), null);
    // enter again and complete with the correct code
    await setReactInput(B.page, 'form input[type=password]', ayse.password);
    await B.page.click('form button[type=submit]');
    await B.page.waitForSelector(testid('mfa-step'), { timeout: 30000 });
    await setReactInput(B.page, testid('mfa-code'), await authA.next());
    await clickWhenEnabled(B.page, testid('mfa-submit'));
    await leftLogin(B.page);
    assert.equal(pathOf(B.page), '/', 'doğru kodla ana sayfaya gidilmeli');
    const meAfter = await B.page.evaluate(async () => (await fetch('/api/v1/auth/me', { credentials: 'include' })).json());
    assert.equal(meAfter.username, ayse.username);
    const sess = (await B.page.cookies()).find((c) => c.name === 'qubesight_session');
    assert.ok(sess && sess.httpOnly, 'HttpOnly oturum çerezi bekleniyordu');
    allowed.delete('401 /api/v1/auth/login');
    await B.ctx.close();

    // =========================================================================================================================================
    // 3. Login with a recovery code
    // =========================================================================================================================================
    step('3. kurtarma koduyla giriş: bildirim, adres çubuğu temizliği, tek kullanım');
    const C = await newPage(browser, 'ayşe-kurtarma');
    allowed.add('401 /api/v1/auth/login');
    await uiLogin(C.page, ayse.username, ayse.password);
    await C.page.waitForSelector(testid('mfa-step'), { timeout: 30000 });
    await C.page.click(testid('mfa-use-recovery'));
    await C.page.waitForSelector(`${testid('mfa-step')}[data-mode=recovery]`, { timeout: 10000 });
    assert.equal(await C.page.$eval(testid('mfa-submit'), (e) => e.disabled), true, 'boş kurtarma koduyla gönder kapalı');
    await shot(C.page, '06-login-recovery');
    const usedCode = codesA[0];
    await setReactInput(C.page, testid('mfa-code'), usedCode.toLowerCase().replace('-', '')); // lowercase and without dashes also accepted
    await clickWhenEnabled(C.page, testid('mfa-submit'));
    await C.page.waitForFunction(() => location.pathname === '/account/security', { timeout: 30000 });
    await C.page.waitForSelector(testid('mfa-recovery-notice'), { timeout: 20000 });
    assert.ok((await C.page.$eval(testid('mfa-recovery-notice'), (e) => e.innerText)).includes('9'), 'kalan kurtarma kodu sayısı (9) bildirimde yazmalı');
    await C.page.waitForSelector(`${testid('mfa-state')}[data-state=on]`, { timeout: 20000 });
    assert.equal(await C.page.$eval(testid('mfa-recovery-left'), (e) => e.textContent), '9');
    await sleep(300);
    assert.ok(!new URL(C.page.url()).search.includes('notice'), 'bildirim parametreleri adres çubuğundan silinmeli');
    await shot(C.page, '07-security-after-recovery-login');
    await hygiene(C.page, 'kurtarma sonrası');
    allowed.delete('401 /api/v1/auth/login');
    // the same code does not work a second time
    const l1 = await apiLogin(ayse.username, ayse.password);
    assert.equal(l1.status, 401);
    assert.equal(l1.json.error, 'mfa_required');
    const reuse = await api('POST', '/api/v1/auth/mfa/verify', { body: { mfa_token: l1.json.mfa_token, code: usedCode } });
    assert.equal(reuse.status, 401, 'kullanılmış kurtarma kodu geçmemeli');
    assert.equal(reuse.json.error, 'mfa_invalid_code');

    // =========================================================================================================================================
    // 4. Management: regenerate codes, change device, turn off
    // =========================================================================================================================================
    step('4a. kurtarma kodlarını yenile (eski kodlar geçersiz)');
    const P = C.page;
    await P.click(testid('mfa-regenerate'));
    await P.waitForSelector(testid('mfa-regen'), { timeout: 10000 });
    assert.equal(await P.$eval(testid('mfa-regen-submit'), (e) => e.disabled), true, 'parola ve kod olmadan gönder kapalı');
    allowed.add('400 /api/v1/auth/mfa/recovery-codes');
    await setReactInput(P, testid('mfa-regen-password'), ayse.password);
    await setReactInput(P, testid('mfa-regen-code'), '000000');
    await clickWhenEnabled(P, testid('mfa-regen-submit'));
    await P.waitForSelector(testid('mfa-regen-error'), { timeout: 15000 });
    assert.ok((await P.$eval(testid('mfa-regen-error'), (e) => e.innerText)).includes(D.account.errors.mfa_invalid_code));
    allowed.delete('400 /api/v1/auth/mfa/recovery-codes');
    await setReactInput(P, testid('mfa-regen-code'), codesA[1]);
    await clickWhenEnabled(P, testid('mfa-regen-submit'));
    const codesA2 = await readCodes(P);
    assert.ok(codesA2.every((c) => !codesA.includes(c)), 'yeni kodlar eskilerden farklı olmalı');
    await finishCodes(P);
    await P.waitForFunction(() => document.querySelector('[data-testid=mfa-recovery-left]') && document.querySelector('[data-testid=mfa-recovery-left]').textContent === '10', { timeout: 20000 });
    const l2 = await apiLogin(ayse.username, ayse.password);
    const old = await api('POST', '/api/v1/auth/mfa/verify', { body: { mfa_token: l2.json.mfa_token, code: codesA[2] } });
    assert.equal(old.status, 401, 'yenilemeden önceki kurtarma kodu geçmemeli');

    step('4b. cihazı değiştir (eski cihazın kodu geçmez, yenisi geçer)');
    await P.click(testid('mfa-replace'));
    await P.waitForSelector(`${testid('mfa-enroll')}[data-replacing=true]`, { timeout: 10000 });
    assert.ok(await P.$(testid('mfa-begin-code')), 'cihaz değiştirirken mevcut kod istenmeli');
    assert.equal(await P.$eval(testid('mfa-begin-submit'), (e) => e.disabled), true);
    const secretA2 = await beginEnrol(P, ayse.password, await authA.next());
    assert.notEqual(secretA2, secretA, 'yeni gizli anahtar eskisinden farklı olmalı');
    const authA2 = new Authenticator(secretA2);
    await confirmEnrol(P, await authA2.next());
    const codesA3 = await readCodes(P);
    assert.ok((await textOf(P)).includes(D.account.enroll.replacedTitle), 'cihaz değişimi başlığı');
    await finishCodes(P);
    await P.waitForSelector(testid('mfa-flash'), { timeout: 20000 });
    await P.waitForSelector(`${testid('mfa-state')}[data-state=on]`, { timeout: 20000 });
    // the old device's code no longer works; the new one does
    const l3 = await apiLogin(ayse.username, ayse.password);
    const oldDevice = await api('POST', '/api/v1/auth/mfa/verify', { body: { mfa_token: l3.json.mfa_token, code: await authA.next() } });
    assert.equal(oldDevice.status, 401, 'eski cihazın kodu geçmemeli');
    const l4 = await apiLogin(ayse.username, ayse.password);
    const newDevice = await api('POST', '/api/v1/auth/mfa/verify', { body: { mfa_token: l4.json.mfa_token, code: await authA2.next() } });
    assert.equal(newDevice.status, 200, `yeni cihazın kodu geçmeli: ${newDevice.status} ${JSON.stringify(newDevice.json).slice(0, 160)}`);
    await hygiene(P, 'cihaz değişimi sonrası');

    step('4c. MFA\'yı kapat');
    await P.click(testid('mfa-disable'));
    await P.waitForSelector(testid('mfa-dis'), { timeout: 10000 });
    await setReactInput(P, testid('mfa-dis-password'), ayse.password);
    await setReactInput(P, testid('mfa-dis-code'), codesA3[0]); // the new device's recovery code
    await clickWhenEnabled(P, testid('mfa-dis-submit'));
    await P.waitForSelector(`${testid('mfa-state')}[data-state=off]`, { timeout: 20000 });
    assert.ok((await P.$eval(testid('mfa-flash'), (e) => e.innerText)).includes(D.account.manage.disabledDone));
    const l5 = await apiLogin(ayse.username, ayse.password);
    assert.equal(l5.status, 200, 'MFA kapatılınca giriş yalnız parolayla olmalı');
    await C.ctx.close();

    // =========================================================================================================================================
    // 5. Admin policy + enrollment gate
    // =========================================================================================================================================
    step('5a. yönetici: kendinde MFA yokken zorunluluk kaydedilemez');
    const M = await newPage(browser, 'yönetici', admin);
    await M.page.setViewport({ width: 1366, height: 1000 });
    await M.page.goto(`${UI}/assurance/identity?tab=mfa`, { waitUntil: 'networkidle0' });
    await M.page.waitForSelector(testid('mfa-tab'), { timeout: 30000 });
    assert.equal(await M.page.$eval(`${testid('mfa-required-none')}`, (e) => e.getAttribute('aria-checked') === 'true'), true, 'varsayılan: zorunlu değil');
    assert.equal(await M.page.$eval(testid('mfa-policy-save'), (e) => e.disabled), true, 'değişiklik yokken kaydet kapalı');
    await M.page.click(testid('mfa-required-admins'));
    await M.page.waitForSelector(testid('mfa-lockout-hint'), { timeout: 10000 });
    assert.equal(await M.page.$eval(testid('mfa-policy-save'), (e) => e.disabled), true, 'kendini kilitleyecek ilke kaydedilemez');
    await shot(M.page, '08-policy-lockout-hint');
    await hygiene(M.page, 'MFA sekmesi (uyarı)');
    // the server also rejects (a direct call that bypasses the UI)
    const rejected = await api('PUT', '/api/v1/assurance/identity/mfa-policy', { cookies: admin.cookies, csrf: admin.csrf, body: { enabled: true, required: 'admins' } });
    assert.equal(rejected.status, 409, 'sunucu kendini kilitleyen ilkeyi reddetmeli');

    step('5b. yönetici MFA\'yı etkinleştirir; zorunluluk kaydedilir');
    const adminMfa = await enrolViaApi(admin, process.env.QS_SMOKE_PASSWORD);
    cleanup.push(async () => {
      const d = await api('POST', '/api/v1/auth/mfa/disable', { cookies: admin.cookies, csrf: admin.csrf, body: { password: process.env.QS_SMOKE_PASSWORD, code: await adminMfa.auth.next() } });
      if (d.status !== 200) console.log(`  (uyarı) yönetici MFA kapatılamadı: ${d.status} — scripts/sso-e2e/reset.sh çalıştırın`);
    });
    await M.page.goto(`${UI}/assurance/identity?tab=mfa`, { waitUntil: 'networkidle0' });
    await M.page.waitForSelector(testid('mfa-tab'), { timeout: 30000 });
    await M.page.click(testid('mfa-required-admins'));
    assert.equal(await M.page.$(testid('mfa-lockout-hint')), null, 'kendinde MFA varken uyarı çıkmamalı');
    // the admin account without MFA is in the pending list; because the policy is not SAVED yet it shows "optional"
    const pendingBefore = await M.page.$eval(testid('mfa-pending'), (e) => e.innerText);
    assert.ok(pendingBefore.includes(ops.username), 'MFA\'sız yönetici bekleyenler listesinde olmalı');
    assert.ok(pendingBefore.includes(D.tab.optional) && !pendingBefore.includes(D.tab.willBePrompted), 'ilke kaydedilmeden hesap "isteğe bağlı" görünmeli');
    await clickWhenEnabled(M.page, testid('mfa-policy-save'));
    for (let i = 0; i < 20; i++) {
      const g = await api('GET', '/api/v1/assurance/identity/mfa-policy', { cookies: admin.cookies });
      if (g.json.policy.required === 'admins') break;
      await sleep(300);
    }
    const pol1 = await api('GET', '/api/v1/assurance/identity/mfa-policy', { cookies: admin.cookies });
    assert.equal(pol1.json.policy.required, 'admins', 'ilke kaydedilmeli');
    assert.equal(pol1.json.self_enrolled, true);
    await M.page.reload({ waitUntil: 'networkidle0' });
    await M.page.waitForSelector(testid('mfa-tab'), { timeout: 30000 });
    assert.equal(await M.page.$eval(testid('mfa-required-admins'), (e) => e.getAttribute('aria-checked') === 'true'), true, 'kaydedilen düzey yenilemede de seçili olmalı');
    // once the policy is saved the admin without MFA is marked "redirected to setup on the next request"
    const pendingAfter = await M.page.$eval(testid('mfa-pending'), (e) => e.innerText);
    assert.ok(pendingAfter.includes(ops.username) && pendingAfter.includes(D.tab.willBePrompted), 'zorunlu hesap "kuruluma yönlendirilir" olarak işaretli olmalı');
    await shot(M.page, '09-policy-admins-saved');
    await hygiene(M.page, 'MFA sekmesi (kayıtlı)');

    step('5c. MFA\'sı olmayan yönetici girişte kayıt kapısına takılır');
    const G = await newPage(browser, 'kapı');
    await uiLogin(G.page, ops.username, ops.password);
    await G.page.waitForFunction(() => location.pathname === '/account/security', { timeout: 30000 });
    await G.page.waitForSelector(testid('mfa-required-banner'), { timeout: 20000 });
    assert.equal(new URL(G.page.url()).searchParams.get('required'), '1');
    assert.equal(await G.page.$(testid('nav-account-security')), null, 'kayıt kapısında kenar çubuğu olmamalı (dar kabuk)');
    assert.ok(await G.page.$(testid('mfa-logout')), 'kapıda çıkış düğmesi olmalı');
    await G.page.waitForSelector(`${testid('mfa-enroll')}[data-step=password]`, { timeout: 20000 });
    assert.equal(await G.page.$(testid('mfa-begin-cancel')), null, 'zorunlu kayıtta "vazgeç" olmamalı');
    assert.equal(await G.page.$(testid('mfa-start')), null, 'sihirbaz kendiliğinden açıldığı için "kur" düğmesi olmamalı');
    await shot(G.page, '10-enrollment-gate');
    await hygiene(G.page, 'kayıt kapısı');
    // an attempt to navigate to another page is redirected back and the target is remembered
    await G.page.goto(`${UI}/assurance/identity`, { waitUntil: 'domcontentloaded' });
    await G.page.waitForFunction(() => location.pathname === '/account/security' && location.search.includes('redirect='), { timeout: 30000 });
    assert.equal(new URL(G.page.url()).searchParams.get('redirect'), '/assurance/identity');
    // complete enrollment -> return to the requested page
    await G.page.waitForSelector(`${testid('mfa-enroll')}[data-step=password]`, { timeout: 20000 });
    const secretOps = await beginEnrol(G.page, ops.password);
    const authOps = new Authenticator(secretOps);
    await confirmEnrol(G.page, await authOps.next());
    await readCodes(G.page);
    assert.equal(pathOf(G.page), '/account/security', 'kurtarma kodları görünürken sayfadan ayrılınmamalı (kapı henüz kalkmadı)');
    await finishCodes(G.page);
    await G.page.waitForFunction(() => location.pathname === '/assurance/identity', { timeout: 30000 });
    await G.page.waitForSelector(testid('nav-account-security'), { timeout: 30000 });
    // cannot be turned off while required
    await G.page.goto(`${UI}/account/security`, { waitUntil: 'networkidle0' });
    await G.page.waitForSelector(testid('mfa-required-note'), { timeout: 20000 });
    assert.equal(await G.page.$eval(testid('mfa-disable'), (e) => e.disabled), true, 'zorunluyken "kapat" kapalı olmalı');
    assert.ok((await G.page.$eval(testid('mfa-disable-hint'), (e) => e.innerText)).includes(D.account.manage.disableBlocked));
    await shot(G.page, '11-security-required');
    // the server also rejects
    const forced = await api('POST', '/api/v1/auth/mfa/disable', { cookies: (await G.page.cookies()).map((c) => ({ name: c.name, value: c.value })), csrf: await G.page.evaluate(() => { try { return localStorage.getItem('qubesight_csrf'); } catch { return null; } }), body: { password: ops.password, code: await authOps.next() } });
    assert.equal(forced.status, 409, `zorunluyken sunucu kapatmayı reddetmeli: ${forced.status}`);
    assert.equal(forced.json.error, 'mfa_required_for_account');

    // =========================================================================================================================================
    // 6. Users tab
    // =========================================================================================================================================
    step('6. Kullanıcılar sekmesi: MFA sütunu ve "MFA\'yı sıfırla"');
    M.page.on('dialog', (d) => void d.accept());
    await M.page.goto(`${UI}/assurance/identity?tab=users`, { waitUntil: 'networkidle0' });
    await M.page.waitForSelector(testid(`mfa-pill-${ops.username}`), { timeout: 30000 });
    assert.equal(await M.page.$eval(testid(`mfa-pill-${ops.username}`), (e) => e.getAttribute('data-mfa')), 'on');
    assert.equal(await M.page.$eval(testid(`mfa-pill-${ayse.username}`), (e) => e.getAttribute('data-mfa')), 'off', 'ilke "yöneticiler" iken analyst için zorunlu değil');
    // Row actions live in each row's overflow menu: open the menu, look for the item, close it again (Escape).
    const resetItem = async (u) => {
      await M.page.click(testid(`user-actions-${u}-menu`));
      const el = await M.page.$(testid(`mfa-reset-${u}`));
      if (!el) await M.page.keyboard.press('Escape');
      return el;
    };
    assert.equal(await resetItem(process.env.QS_SMOKE_USER), null, 'kendi satırında "MFA\'yı sıfırla" olmamalı');
    assert.equal(await resetItem(ayse.username), null, 'MFA\'sı olmayan hesapta sıfırlama düğmesi olmamalı');
    assert.ok(await resetItem(ops.username), 'MFA\'sı olan başka hesapta sıfırlama düğmesi olmalı');
    await shot(M.page, '12-users-mfa-column');
    await hygiene(M.page, 'Kullanıcılar sekmesi');
    await M.page.click(testid(`mfa-reset-${ops.username}`));
    // in-app confirmation dialog
    await M.page.waitForSelector(testid('confirm-ok'), { timeout: 10000 });
    await M.page.click(testid('confirm-ok'));
    await M.page.waitForFunction((id) => document.querySelector(`[data-testid="${id}"]`)?.getAttribute('data-mfa') === 'missing', { timeout: 20000 }, `mfa-pill-${ops.username}`);
    // the reset account's session is closed: no session on the next request
    await G.page.goto(`${UI}/account/security`, { waitUntil: 'domcontentloaded' });
    await G.page.waitForFunction(() => location.pathname === '/login', { timeout: 30000 });
    // log in again: the policy is required, so the enrollment gate again
    await uiLogin(G.page, ops.username, ops.password);
    await G.page.waitForFunction(() => location.pathname === '/account/security', { timeout: 30000 });
    await G.page.waitForSelector(testid('mfa-required-banner'), { timeout: 20000 });
    await G.ctx.close();

    // =========================================================================================================================================
    // 7. Policy off / "required for everyone" also applies to open sessions
    // =========================================================================================================================================
    step('7a. ilke kapalıyken hesap güvenliği sayfası bilgilendirir');
    await setPolicy(admin, { enabled: false, required: 'none' });
    const A2 = await newPage(browser, 'ayşe-ilke-kapalı');
    await uiLogin(A2.page, ayse.username, ayse.password);
    await leftLogin(A2.page);
    await A2.page.goto(`${UI}/account/security`, { waitUntil: 'networkidle0' });
    await A2.page.waitForSelector(testid('mfa-policy-off'), { timeout: 30000 });
    assert.equal(await A2.page.$(testid('mfa-start')), null, 'ilke kapalıyken "kur" düğmesi olmamalı');
    await shot(A2.page, '13-policy-off');
    await hygiene(A2.page, 'ilke kapalı');

    step('7b. "herkes için zorunlu": açık oturum bir sonraki istekte kapıya takılır, ilke geri alınınca kapı kalkar');
    await setPolicy(admin, { enabled: true, required: 'all' }); // the admin has MFA: can be saved
    await A2.page.goto(`${UI}/`, { waitUntil: 'domcontentloaded' });
    await A2.page.waitForFunction(() => location.pathname === '/account/security' && location.search.includes('required=1'), { timeout: 30000 });
    await A2.page.waitForSelector(testid('mfa-required-banner'), { timeout: 20000 });
    assert.equal(await A2.page.$(testid('nav-account-security')), null, 'kapıda dar kabuk');
    await setPolicy(admin, { enabled: true, required: 'none' });
    await A2.page.goto(`${UI}/account/security`, { waitUntil: 'networkidle0' });
    await A2.page.waitForSelector(testid('nav-account-security'), { timeout: 30000 });
    assert.equal(await A2.page.$(testid('mfa-required-banner')), null, 'ilke geri alınınca kapı kalkmalı');
    await A2.ctx.close();
    await M.ctx.close();

    // =========================================================================================================================================
    // 8. Narrow screen
    // =========================================================================================================================================
    step('8. dar ekran (390 px): giriş ikinci adımı ve hesap güvenliği');
    const N = await newPage(browser, 'dar-ekran');
    await N.page.setViewport({ width: 390, height: 844 });
    // add MFA again to the test account (API) so the second step can be seen
    const ls = await apiLogin(ayse.username, ayse.password);
    const ayseMfa = await enrolViaApi(ls.session, ayse.password);
    allowed.add('401 /api/v1/auth/login');
    await uiLogin(N.page, ayse.username, ayse.password);
    await N.page.waitForSelector(testid('mfa-step'), { timeout: 30000 });
    allowed.delete('401 /api/v1/auth/login');
    await shot(N.page, '14-narrow-login-mfa');
    await hygiene(N.page, 'dar: giriş 2. adım');
    await setReactInput(N.page, testid('mfa-code'), await ayseMfa.auth.next());
    await clickWhenEnabled(N.page, testid('mfa-submit'));
    await leftLogin(N.page);
    await N.page.goto(`${UI}/account/security`, { waitUntil: 'networkidle0' });
    await N.page.waitForSelector(`${testid('mfa-state')}[data-state=on]`, { timeout: 30000 });
    await shot(N.page, '15-narrow-security');
    await hygiene(N.page, 'dar: hesap güvenliği');
    await N.page.click(testid('mfa-replace'));
    await N.page.waitForSelector(testid('mfa-begin'), { timeout: 10000 });
    await shot(N.page, '16-narrow-enroll-password');
    await hygiene(N.page, 'dar: kayıt (parola)');
    await N.ctx.close();
  } finally {
    for (const fn of cleanup.reverse()) {
      try {
        await fn();
      } catch (e) {
        console.log(`  (temizlik uyarısı) ${e.message}`);
      }
    }
    await browser.close();
  }

  if (problems.length) {
    console.error(`\nSORUNLAR (${problems.length}):`);
    for (const p of [...new Set(problems)]) console.error(`  - ${p}`);
    process.exit(1);
  }
  console.log(`\nMFA arayüz duman testi geçti (${LANG}).`);
})().catch((e) => {
  console.error(`\nBAŞARISIZ: ${e && e.stack ? e.stack : e}`);
  process.exit(1);
});
