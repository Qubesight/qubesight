// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* SSO UI smoke test: login page, Identity and Access -> SSO tab and sign-in with a real browser redirect.
 *
 * Stack: real control-plane binary + local fake OIDC provider (internal/ssotest/cmd/fakeidp) + a second Next dev server. Instead of a password/passkey step the fake provider
 * shows a "pick a user" page; a real identity provider sign-in and Touch ID/passkey are not tested by this script.
 *
 *   1. SSO not set up: the login page button leads to a setup guide, not to raw JSON; a direct authorize address returns to the login page with
 *      a meaningful error (the address bar is cleaned).
 *   2. The admin sees the guide, the copyable redirect address and the role keys in the SSO tab; fills in the settings, tests the connection, saves.
 *      Asks for an explicit choice for plain http (non-localhost); the database scope field accepts commas; the trial sign-in is disabled while there are unsaved changes.
 *   3. In another browser session the SSO button appears with the provider name; clicking goes to the provider, a user is picked, and the app is returned to with an SSO session.
 *   4. A user with no role / who cancels sees a localized, actionable error on the login page.
 *   5. A provider that gives roles as an object (explicit claim name, only from userinfo) is mapped.
 *   6. Admin "trial sign-in": incoming groups, the matching mapping and role are shown; no account/session is opened.
 *   7. SSO accounts appear in the Users tab with the oidc source; their roles cannot be changed by hand.
 *   8. No console errors, no 4xx/5xx API responses, no raw i18n keys and no horizontal overflow (TR/EN, desktop/narrow screen).
 *
 * Usage: QS_SMOKE_USER=admin QS_SMOKE_PASSWORD=... [QS_UI_URL=http://localhost:3100 QS_API_URL=http://127.0.0.1:18090 QS_IDP_URL=http://127.0.0.1:18091]
 *          node scripts/sso-ui-smoke.cjs [--lang=tr|en] [--shots=DIR]
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3100').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'http://127.0.0.1:18090').replace(/\/$/, '');
const IDP = (process.env.QS_IDP_URL || 'http://127.0.0.1:18091').replace(/\/$/, '');
const CLIENT = process.env.QS_IDP_CLIENT || 'qubesight-e2e';
const LANG = (process.argv.find((a) => a.startsWith('--lang=')) || '--lang=tr').split('=')[1];
const SHOTS = (process.argv.find((a) => a.startsWith('--shots=')) || '').split('=')[1] || '';
const T = {
  tr: { helpTitle: 'SSO henüz kurulmamış', btnGeneric: 'SSO ile giriş yap', btnNamed: 'Fake IdP ile giriş yap', noRole: 'rol atanmamış', denied: 'vazgeçildi', managed: 'Bu bir SSO hesabıdır', tab: 'Kurulum rehberi', testOk: 'Discovery belgesi alındı' },
  en: { helpTitle: 'SSO has not been set up yet', btnGeneric: 'Sign in with SSO', btnNamed: 'Sign in with Fake IdP', noRole: 'have no role', denied: 'was cancelled', managed: 'This is an SSO account', tab: 'Setup guide', testOk: 'Discovery document fetched' },
}[LANG];

const step = (m) => console.log(`• ${m}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const problems = [];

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

// Changes the "Group / role claim name" through the admin API (other settings stay as they are).
async function setGroupsClaim(admin, claim) {
  const cur = await api('GET', '/api/v1/assurance/identity/sso', { cookies: admin.cookies });
  assert.equal(cur.status, 200, 'SSO ayarı okunamadı');
  const keys = ['enabled', 'provider_name', 'issuer', 'client_id', 'public_base_url', 'scopes', 'username_claim', 'ca_cert_pem', 'force_reauth', 'allow_insecure_http', 'group_mappings', 'default_role', 'timeout_seconds'];
  const body = Object.fromEntries(keys.map((k) => [k, cur.json[k]]));
  body.groups_claim = claim;
  const r = await api('PUT', '/api/v1/assurance/identity/sso', { cookies: admin.cookies, csrf: admin.csrf, body });
  assert.equal(r.status, 200, `grup alanı güncellenemedi: ${r.status} ${JSON.stringify(r.json).slice(0, 200)}`);
}

async function adminLogin() {
  const r = await api('POST', '/api/v1/auth/login', { body: { username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD } });
  assert.equal(r.status, 200, `yönetici girişi başarısız: ${r.status}`);
  const cookies = r.res.headers.getSetCookie().map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  return { cookies, csrf: r.json.csrf_token };
}

function watch(page, label) {
  page.on('console', (m) => {
    if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push(`[${label}] konsol: ${m.text().slice(0, 200)}`);
  });
  page.on('pageerror', (e) => problems.push(`[${label}] sayfa hatası: ${String(e.message).slice(0, 200)}`));
  page.on('response', (r) => {
    const u = r.url();
    if (r.status() < 400 || !u.startsWith(UI) || !/\/api\//.test(u)) return;
    if (r.status() === 401 && u.endsWith('/api/v1/auth/me')) return; // the shell's session probe on an unauthenticated page open
    if (r.status() === 403 && u.endsWith('/api/v1/assurance/identity/sso') && label === 'sso-giriş') return; // intentional: the analyst must not be able to reach the SSO settings
    problems.push(`[${label}] ${r.status()} ${u.replace(UI, '')}`);
  });
}

async function setLang(page) {
  await page.evaluateOnNewDocument((lang) => {
    try {
      localStorage.setItem('qubesight-locale', lang);
    } catch {
      /* storage unavailable */
    }
  }, LANG);
}

async function injectSession(page, session) {
  for (const c of session.cookies) {
    await page.setCookie({ name: c.name, value: c.value, url: UI, httpOnly: c.name === 'qubesight_session', sameSite: 'Lax' });
  }
}

async function setReactInput(page, selector, value) {
  await page.waitForSelector(selector);
  await page.$eval(
    selector,
    (el, v) => {
      const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    },
    value,
  );
}

// Finds the field by its label text and fills it in a React-compatible way.
async function setLabeledInput(page, re, value) {
  await page.evaluate(
    (src, v) => {
      const l = [...document.querySelectorAll('label')].find((x) => new RegExp(src).test(x.textContent || ''));
      const el = l && l.querySelector('input');
      if (!el) throw new Error(`alan bulunamadı: ${src}`);
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    },
    re.source,
    value,
  );
}

async function textOf(page) {
  return page.evaluate(() => document.body.innerText);
}

async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: path.join(SHOTS, `${name}.png`), fullPage: true });
}

async function noHorizontalOverflow(page, label) {
  const o = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  if (o > 4) problems.push(`[${label}] yatay taşma: ${o}px`);
}

async function noRawKeys(page, label) {
  const txt = await textOf(page);
  const m = txt.match(/\b(?:sso|login|assurance)\.[a-zA-Z]+\.[a-zA-Z.]+\b/);
  if (m) problems.push(`[${label}] ham i18n anahtarı: ${m[0]}`);
}

// Pick the user on the fake provider (buttons carry id="user-N").
async function idpPick(page, id) {
  await page.waitForSelector('#fake-idp', { timeout: 15000 });
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle0', timeout: 30000 }), page.click(id)]);
}

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  try {
    const admin = await adminLogin();

    // Precondition: SSO is off (clean stack).
    const pre = await api('GET', '/api/v1/auth/sso/status');
    assert.equal(pre.status, 200, 'durum ucu herkese açık olmalı');
    assert.equal(pre.json.enabled, false, 'bu duman testi SSO kapalı, temiz bir yığın ister');

    // ---- 1. SSO not set up ----
    step('SSO kurulu değilken giriş sayfası');
    const ctxA = await browser.createBrowserContext();
    const pa = await ctxA.newPage();
    await setLang(pa);
    watch(pa, 'giriş');
    await pa.setViewport({ width: 1280, height: 900 });
    await pa.goto(`${UI}/login`, { waitUntil: 'networkidle0' });
    await pa.waitForSelector('[data-testid=sso-button][data-sso-status=disabled]', { timeout: 20000 });
    assert.equal(await pa.$eval('[data-testid=sso-button]', (e) => e.textContent.trim()), T.btnGeneric);
    assert.equal(await pa.$('[data-testid=sso-help]'), null, 'yönerge tıklanmadan açık olmamalı');
    await pa.click('[data-testid=sso-button]');
    await pa.waitForSelector('[data-testid=sso-help]');
    const helpText = await pa.$eval('[data-testid=sso-help]', (e) => e.innerText);
    assert.ok(helpText.includes(T.helpTitle), `yönerge başlığı: ${helpText}`);
    assert.equal(new URL(pa.url()).pathname, '/login', 'düğme sayfadan ayrılmamalı');
    assert.ok(!/code_verifier|code_challenge|issuer/.test(await textOf(pa)), 'ham SSO verisi gösterilmemeli');
    await noRawKeys(pa, 'giriş (kurulu değil)');
    await shot(pa, `01-login-not-configured-${LANG}`);

    step('doğrudan authorize adresi: anlamlı hata, JSON yok');
    await pa.goto(`${UI}/api/v1/auth/oidc/authorize`, { waitUntil: 'networkidle0' });
    await pa.waitForSelector('[data-testid=sso-error]');
    assert.equal(await pa.$eval('[data-testid=sso-error]', (e) => e.getAttribute('data-code')), 'not_configured');
    assert.ok(!(await textOf(pa)).includes('{"'), 'ham JSON gösterilmemeli');
    await sleep(300);
    assert.ok(!new URL(pa.url()).search.includes('sso_error'), 'hata kodu adres çubuğundan silinmeli');
    await ctxA.close();

    // ---- 2. Admin setup ----
    step('yönetici: SSO sekmesi, rehber, test ve kayıt');
    const ctxB = await browser.createBrowserContext();
    const pb = await ctxB.newPage();
    await setLang(pb);
    watch(pb, 'yönetici');
    await pb.setViewport({ width: 1366, height: 1000 });
    await pb.goto(`${UI}/login`, { waitUntil: 'domcontentloaded' });
    await injectSession(pb, admin);
    await pb.goto(`${UI}/assurance/identity?tab=directory&src=sso`, { waitUntil: 'networkidle0' });
    await pb.waitForSelector('[data-testid=sso-tab][data-loaded="1"]', { timeout: 30000 });
    // The settings form, mappings and setup guide are in the "Configure" dialog (the page has status cards).
    await pb.click('[data-testid=sso-configure]');
    await pb.waitForSelector('[data-testid=sso-config-form]');
    assert.ok((await textOf(pb)).includes(T.tab), 'kurulum rehberi görünmeli');
    assert.equal(await pb.$eval('[data-testid=sso-guide]', (e) => e.getAttribute('data-guide')), 'okta');
    const roleKeys = await pb.$eval('[data-testid=sso-role-keys]', (e) => e.textContent);
    for (const k of ['qubesight-admins', 'qubesight-analysts', 'qubesight-dbas', 'qubesight-auditors']) assert.ok(roleKeys.includes(k), `rol anahtarı ${k}`);
    // on a new setup the public address is this browser's own and the redirect address derives from it
    assert.equal(await pb.$eval('[data-testid=sso-public-url]', (e) => e.value), UI);
    assert.equal(await pb.$eval('[data-testid=sso-redirect-uri]', (e) => e.textContent), `${UI}/api/v1/auth/oidc/callback`);
    assert.equal(await pb.$eval('[data-testid=sso-redirect-uri-guide]', (e) => e.textContent), `${UI}/api/v1/auth/oidc/callback`);
    // http provider: the passkey warning appears only for non-localhost http (here 127.0.0.1 -> no warning)
    await setReactInput(pb, '[data-testid=sso-issuer]', IDP);
    assert.equal(await pb.$('[data-testid=sso-passkey-http-warning]'), null, 'loopback http için passkey uyarısı çıkmamalı');
    await setReactInput(pb, '[data-testid=sso-issuer]', 'http://idp.corp.example');
    await pb.waitForSelector('[data-testid=sso-passkey-http-warning]');
    // plain http outside localhost: an explicit choice is required (the warning shows until chosen); on a loopback address the option never appears
    await pb.waitForSelector('[data-testid=sso-http-optin]');
    await pb.waitForSelector('[data-testid=sso-http-needs-optin]');
    await pb.evaluate(() => document.querySelector('[data-testid=sso-http-optin] button[role=switch]').click());
    await pb.waitForFunction(() => !document.querySelector('[data-testid=sso-http-needs-optin]'));
    await setReactInput(pb, '[data-testid=sso-issuer]', IDP);
    assert.equal(await pb.$('[data-testid=sso-http-optin]'), null, 'loopback http için açık seçim istenmemeli');

    // typing a comma in the database scope field must not corrupt the text
    const setDbs = (v) => pb.evaluate((val) => {
      const el = [...document.querySelectorAll('[data-testid=sso-mappings] input')].find((i) => i.value === '*' || i.value === 'a, ');
      if (!el) throw new Error('DBA eşlemesinin veritabanı alanı bulunamadı');
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, val);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }, v);
    await setDbs('a, ');
    await sleep(150);
    assert.ok(await pb.evaluate(() => [...document.querySelectorAll('[data-testid=sso-mappings] input')].some((i) => i.value === 'a, ')), 'virgül ve boşluk yazarken korunmalı');
    await setDbs('*');
    await sleep(150);

    await setReactInput(pb, 'input[placeholder="Okta"]', 'Fake IdP');
    await setLabeledInput(pb, /Client ID|İstemci kimliği/, CLIENT);
    await shot(pb, `02-sso-tab-filled-${LANG}`);

    // test
    const buttons = async (re) => pb.evaluateHandle((src) => [...document.querySelectorAll('button')].find((b) => new RegExp(src).test(b.textContent || '')), re.source);
    await (await buttons(/Bağlantıyı test et|Test connection/)).click();
    await pb.waitForSelector('[data-testid=sso-test-result]', { timeout: 30000 });
    assert.equal(await pb.$eval('[data-testid=sso-test-result]', (e) => e.getAttribute('data-ok')), '1', `bağlantı testi geçmeli: ${await pb.$eval('[data-testid=sso-test-result]', (e) => e.innerText)}`);
    assert.ok((await pb.$eval('[data-testid=sso-test-result]', (e) => e.innerText)).includes(T.testOk));
    await shot(pb, `03-sso-test-result-${LANG}`);

    // enable + save
    await pb.evaluate(() => {
      const sw = document.querySelector('[data-testid=sso-tab] button[role=switch]');
      if (sw.getAttribute('aria-checked') !== 'true') sw.click();
    });
    await (await buttons(/^\s*(Kaydet|Save)\s*$/)).click();
    let st;
    for (let i = 0; i < 30; i++) {
      st = await api('GET', '/api/v1/auth/sso/status');
      if (st.json.enabled) break;
      await sleep(500);
    }
    assert.equal(st.json.enabled, true, `kayıttan sonra herkese açık durum etkin olmalı. Sayfa: ${(await textOf(pb)).slice(0, 1500)}`);
    assert.equal(st.json.provider_name, 'Fake IdP');
    assert.ok(!JSON.stringify(st.json).includes(IDP), 'herkese açık durum sağlayıcı adresini açığa çıkarmamalı');
    await noRawKeys(pb, 'SSO sekmesi');
    await shot(pb, `04-sso-tab-saved-${LANG}`);

    // The trial sign-in uses the saved settings: disabled while there are unsaved changes, enabled after saving / when the change is reverted
    const probeDisabled = () => pb.evaluate(() => [...document.querySelectorAll('button')].find((x) => /Sınama girişi yap|Run test sign-in/.test(x.textContent || '')).disabled);
    await pb.waitForFunction(() => ![...document.querySelectorAll('button')].find((x) => /Sınama girişi yap|Run test sign-in/.test(x.textContent || '')).disabled, { timeout: 15000 });
    assert.equal(await pb.$('[data-testid=sso-probe-dirty]'), null);
    // If saving succeeds the dialog closes; it is reopened for changes (the draft is kept even if the dialog is closed).
    await pb.click('[data-testid=sso-configure]');
    await pb.waitForSelector('[data-testid=sso-config-form]');
    await setReactInput(pb, 'input[placeholder="Okta"]', 'Fake IdP 2');
    await pb.waitForSelector('[data-testid=sso-probe-dirty]');
    assert.equal(await probeDisabled(), true, 'kaydedilmemiş değişiklik varken deneme girişi kapalı olmalı');
    await setReactInput(pb, 'input[placeholder="Okta"]', 'Fake IdP');
    await pb.waitForFunction(() => !document.querySelector('[data-testid=sso-probe-dirty]'));
    assert.equal(await probeDisabled(), false, 'değişiklik geri alınınca deneme girişi açılmalı');

    // ---- 3. Real browser session: sign in with SSO ----
    step('SSO düğmesi → sağlayıcı → uygulamaya SSO oturumuyla dönüş');
    const ctxC = await browser.createBrowserContext();
    const pc = await ctxC.newPage();
    await setLang(pc);
    watch(pc, 'sso-giriş');
    await pc.setViewport({ width: 1280, height: 900 });
    await pc.goto(`${UI}/login`, { waitUntil: 'networkidle0' });
    await pc.waitForSelector('[data-testid=sso-button][data-sso-status=enabled]', { timeout: 20000 });
    assert.equal(await pc.$eval('[data-testid=sso-button]', (e) => e.textContent.trim()), T.btnNamed);
    assert.ok(await pc.$('[data-testid=sso-hint]'), 'passkey/Touch ID ipucu görünmeli');
    await noRawKeys(pc, 'giriş (SSO etkin)');
    await shot(pc, `05-login-sso-enabled-${LANG}`);
    await Promise.all([pc.waitForNavigation({ waitUntil: 'domcontentloaded' }), pc.click('[data-testid=sso-button]')]);
    assert.ok(pc.url().startsWith(IDP), `sağlayıcıya yönlenmeli: ${pc.url()}`);
    await shot(pc, `06-fake-idp-${LANG}`);
    await idpPick(pc, '#user-1'); // analyst user
    await pc.waitForFunction(() => !location.pathname.startsWith('/api/') && location.origin !== 'null', { timeout: 20000 });
    await sleep(1500);
    assert.equal(new URL(pc.url()).origin, UI, `uygulamaya dönülmeli: ${pc.url()}`);
    assert.ok(!['/login'].includes(new URL(pc.url()).pathname), `oturum açılmış olmalı: ${pc.url()}`);
    const me = await pc.evaluate(async () => (await fetch('/api/v1/auth/me', { credentials: 'include' })).json());
    assert.equal(me.username, 'ali@e2e.example');
    assert.equal(me.role, 'analyst');
    assert.equal(me.auth_method, 'oidc');
    const cookies = await pc.cookies();
    const sess = cookies.find((c) => c.name === 'qubesight_session');
    assert.ok(sess && sess.httpOnly, 'HttpOnly oturum çerezi bekleniyordu');
    assert.ok(!cookies.find((c) => c.name === 'qubesight_sso_flow'), 'bağ çerezi dönüşte silinmeli');
    await shot(pc, `07-signed-in-via-sso-${LANG}`);
    // while signed in, the analyst cannot read the SSO settings
    const denied = await pc.evaluate(async () => (await fetch('/api/v1/assurance/identity/sso', { credentials: 'include' })).status);
    assert.equal(denied, 403, 'analyst SSO ayarına erişememeli');
    await ctxC.close();

    // ---- 4/5. Negative case and a provider that gives roles as an object ----
    for (const [label, selector, code, expectMsg, expectRole] of [
      ['rolü olmayan kullanıcı', '#user-3', 'no_role', T.noRole],
      ['sağlayıcıda iptal', '#deny', 'access_denied', T.denied],
      ['roller nesne olarak (açık alan adı, userinfo)', '#user-2', null, null, 'auditor'],
    ]) {
      step(label);
      if (!code && expectRole) await setGroupsClaim(admin, 'urn:example:roles'); // provider that gives roles as an object: the claim name is entered explicitly
      const ctx = await browser.createBrowserContext();
      const p = await ctx.newPage();
      await setLang(p);
      watch(p, label);
      await p.setViewport({ width: 1280, height: 900 });
      await p.goto(`${UI}/login`, { waitUntil: 'networkidle0' });
      await p.waitForSelector('[data-testid=sso-button][data-sso-status=enabled]');
      await Promise.all([p.waitForNavigation({ waitUntil: 'domcontentloaded' }), p.click('[data-testid=sso-button]')]);
      await idpPick(p, selector);
      if (code) {
        await p.waitForSelector('[data-testid=sso-error]', { timeout: 20000 });
        assert.equal(await p.$eval('[data-testid=sso-error]', (e) => e.getAttribute('data-code')), code);
        assert.ok((await p.$eval('[data-testid=sso-error]', (e) => e.innerText)).includes(expectMsg), `${label}: ileti`);
        assert.equal(new URL(p.url()).pathname, '/login');
        await sleep(300);
        assert.ok(!new URL(p.url()).search.includes('sso_error'), 'hata kodu adres çubuğundan silinmeli');
        assert.ok(!(await p.cookies()).find((c) => c.name === 'qubesight_session'), 'başarısız girişte oturum çerezi olmamalı');
        await noRawKeys(p, label);
        if (code === 'no_role') await shot(p, `08-login-error-no-role-${LANG}`);
      } else {
        await sleep(1500);
        const who = await p.evaluate(async () => (await fetch('/api/v1/auth/me', { credentials: 'include' })).json());
        assert.equal(who.role, expectRole, `${label}: rol`);
        assert.equal(who.username, 'zed@e2e.example');
      }
      await ctx.close();
      if (!code && expectRole) await setGroupsClaim(admin, '');
    }

    // ---- 6. Admin trial sign-in ----
    step('yönetici deneme girişi (oturum/hesap açmaz)');
    const before = (await api('GET', '/api/v1/assurance/users', { cookies: admin.cookies })).json.users.length;
    await pb.goto(`${UI}/assurance/identity?tab=directory&src=sso`, { waitUntil: 'networkidle0' });
    await pb.waitForSelector('[data-testid=sso-tab][data-loaded="1"]');
    await Promise.all([pb.waitForNavigation({ waitUntil: 'domcontentloaded' }), (await buttons(/Sınama girişi yap|Run test sign-in/)).click()]);
    assert.ok(pb.url().startsWith(IDP), `deneme sağlayıcıya yönlenmeli: ${pb.url()}`);
    await idpPick(pb, '#user-1');
    await pb.waitForSelector('[data-testid=sso-probe-result]', { timeout: 30000 });
    assert.equal(await pb.$eval('[data-testid=sso-probe-result]', (e) => e.getAttribute('data-ok')), '1');
    const probeText = await pb.$eval('[data-testid=sso-probe-result]', (e) => e.innerText);
    for (const want of ['ali@e2e.example', 'qubesight-analysts']) assert.ok(probeText.includes(want), `deneme sonucu ${want} içermeli: ${probeText}`);
    await noRawKeys(pb, 'deneme sonucu');
    await shot(pb, `09-sso-probe-result-${LANG}`);
    // trial with a user who has no role: the reason is shown
    await Promise.all([pb.waitForNavigation({ waitUntil: 'domcontentloaded' }), (await buttons(/Sınama girişi yap|Run test sign-in/)).click()]);
    await idpPick(pb, '#user-3');
    await pb.waitForSelector('[data-testid=sso-probe-result][data-ok="0"]', { timeout: 30000 });
    const probeFail = await pb.$eval('[data-testid=sso-probe-result]', (e) => e.innerText);
    assert.ok(probeFail.includes('some-other-team'), `gelen gruplar görünmeli: ${probeFail}`);
    const after = (await api('GET', '/api/v1/assurance/users', { cookies: admin.cookies })).json.users;
    assert.ok(!after.some((u) => u.username === 'nora@e2e.example'), 'deneme girişi hesap açmamalı');
    assert.equal(after.length - before, 0, 'deneme girişi hesap sayısını değiştirmemeli');

    // ---- 7. Users tab ----
    step('SSO hesapları Kullanıcılar sekmesinde');
    await pb.goto(`${UI}/assurance/identity?tab=users`, { waitUntil: 'networkidle0' });
    await pb.waitForFunction(() => document.body.innerText.includes('ali@e2e.example'), { timeout: 30000 });
    assert.ok((await textOf(pb)).includes('oidc'), 'kaynak olarak oidc görünmeli');
    await pb.evaluate(() => {
      const row = [...document.querySelectorAll('tr')].find((r) => r.innerText.includes('ali@e2e.example'));
      row.querySelector('button').click();
    });
    await pb.waitForSelector('[data-testid=sso-managed]', { timeout: 10000 });
    assert.ok((await pb.$eval('[data-testid=sso-managed]', (e) => e.innerText)).includes(T.managed));
    await shot(pb, `10-users-sso-account-${LANG}`);

    // ---- 8. Narrow screen ----
    step('dar ekran');
    await pb.setViewport({ width: 390, height: 844, isMobile: true });
    await pb.goto(`${UI}/assurance/identity?tab=directory&src=sso`, { waitUntil: 'networkidle0' });
    await pb.waitForSelector('[data-testid=sso-tab][data-loaded="1"]');
    await noHorizontalOverflow(pb, 'SSO sekmesi (dar)');
    await shot(pb, `11-sso-tab-mobile-${LANG}`);
    const ctxD = await browser.createBrowserContext();
    const pd = await ctxD.newPage();
    await setLang(pd);
    await pd.setViewport({ width: 390, height: 844, isMobile: true });
    await pd.goto(`${UI}/login`, { waitUntil: 'networkidle0' });
    await pd.waitForSelector('[data-testid=sso-button][data-sso-status=enabled]');
    await noHorizontalOverflow(pd, 'giriş (dar)');
    await shot(pd, `12-login-mobile-${LANG}`);
    await ctxD.close();
    await ctxB.close();
  } finally {
    await browser.close();
  }
  if (problems.length) {
    console.error(`\n${problems.length} sorun:\n - ${problems.join('\n - ')}`);
    process.exit(1);
  }
  console.log(`\nSSO arayüz duman testi geçti (${LANG}).`);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
