// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI smoke test for the ingest policy "write directly" (DIRECT) rule: real control plane + real browser.
 *
 * Stack it runs on: scripts/sso-e2e/up.sh (disposable PostgreSQL/ClickHouse, the REAL control-plane binary, Next dev on :3100). Runs with the admin account of the stack;
 * does not touch any shared server or the dev server on :3000. Deletes the disposable policy it created at the end.
 *
 *   1. Pipeline -> Ingest Policy -> New Policy -> the rule "write Guardium traffic directly (add to top)" is added to the START of the list (action WRITE DIRECT, criterion Product = Guardium),
 *      the explanation note is visible, the button closes once the rule is added.
 *   2. The rule order is changed with the arrow buttons (down/up) and the DIRECT rule is moved to the top again.
 *   3. After saving it appears as the first rule in the list with the WRITE DIRECT badge; the API returns the same order and action (DIRECT, order 1; an unknown action falls back to LOG).
 *   4. No console errors, no unexpected 4xx/5xx, no raw i18n key and no horizontal overflow (TR/EN).
 *
 * Usage: QS_SMOKE_USER=admin QS_SMOKE_PASSWORD=... [QS_UI_URL=http://localhost:3100 QS_API_URL=http://127.0.0.1:18090] node scripts/ingest-ui-smoke.cjs [--lang=tr|en] [--shots=DIR]
 */
const assert = require('node:assert/strict');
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
const NAME = `Duman direkt ${RUN}`;

function loadDict(lang) {
  const text = fs.readFileSync(path.join(__dirname, `../src/i18n/dictionaries/ingestPol.${lang}.ts`), 'utf8');
  const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const mod = { exports: {} };
  new Function('module', 'exports', js)(mod, mod.exports);
  return mod.exports.default.ingestPol;
}
const D = loadDict(LANG);
const step = (m) => console.log(`• ${m}`);
const problems = [];
const testid = (id) => `[data-testid=${id}]`;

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

function watch(page) {
  page.on('console', (m) => {
    if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push(`konsol: ${m.text().slice(0, 200)}`);
  });
  page.on('pageerror', (e) => problems.push(`sayfa hatası: ${String(e.message).slice(0, 200)}`));
  page.on('response', (r) => {
    const u = r.url();
    if (r.status() < 400 || !u.startsWith(UI) || !/\/api\//.test(u)) return;
    const p = u.replace(UI, '').split('?')[0];
    // no worker runs in the e2e stack (dummy): the stats endpoint may return 4xx/5xx; the Guardium sync list may also be empty
    if (p === '/api/v1/worker/policy-stats' || p === '/api/v1/ingest/policies/guardium') return;
    problems.push(`${r.status()} ${p}`);
  });
}

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const login = await api('POST', '/api/v1/auth/login', { body: { username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD } });
  assert.equal(login.status, 200, `yönetici girişi başarısız (${login.status})`);
  const session = { cookies: cookiesOf(login.res), csrf: login.json.csrf_token };

  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  let createdId = null;
  try {
    const ctx = await browser.createBrowserContext();
    const page = await ctx.newPage();
    await page.evaluateOnNewDocument((lang) => {
      try {
        localStorage.setItem('qubesight-locale', lang);
      } catch {
        /* no storage */
      }
    }, LANG);
    watch(page);
    await page.setViewport({ width: 1280, height: 900 });
    await page.goto(`${UI}/login`, { waitUntil: 'domcontentloaded' });
    for (const c of session.cookies) await page.setCookie({ name: c.name, value: c.value, url: UI, httpOnly: c.name === 'qubesight_session', sameSite: 'Lax' });

    step('1. İnjest Politikası → Yeni Politika → hazır "Guardium direkt yaz" kuralı en üste eklenir');
    await page.goto(`${UI}/pipeline?tab=ingest`, { waitUntil: 'networkidle0' });
    await page.waitForFunction((txt) => document.body.innerText.includes(txt), { timeout: 30000 }, D.actions.newPolicy);
    await page.evaluate((txt) => {
      const b = [...document.querySelectorAll('button')].find((x) => x.innerText.includes(txt));
      b.click();
    }, D.actions.newPolicy);
    await page.waitForSelector(testid('ingest-add-direct-guardium'), { timeout: 20000 });
    assert.equal((await page.$$(testid('ingest-rule-action-select'))).length, 1, 'yeni politikada tek (boş) kural olmalı');
    await page.click(testid('ingest-add-direct-guardium'));
    await page.waitForFunction(() => document.querySelectorAll('[data-testid=ingest-rule-action-select]').length === 2, { timeout: 10000 });
    const actions = () => page.$$eval(testid('ingest-rule-action-select'), (els) => els.map((e) => e.value));
    assert.deepEqual(await actions(), ['DIRECT', 'LOG'], 'DİREKT YAZ kuralı listenin başında, boş kural ikinci olmalı');
    assert.ok(await page.$(testid('ingest-direct-note')), 'DİREKT YAZ açıklama notu görünmeli');
    // The note lives in an InfoHint (portal on <body>, always in the DOM): read textContent, not innerText.
    assert.ok((await page.evaluate(() => document.body.textContent || '')).includes(D.editor.directNote.slice(0, 20)), 'not metni sözlükten gelmeli (InfoHint içinde)');
    assert.equal(await page.$eval(testid('ingest-add-direct-guardium'), (e) => e.disabled), true, 'kural bir kez eklenince düğme kapanmalı');
    const crit = await page.evaluate(() => {
      const modal = document.querySelector('[data-testid=ingest-rule-action-select]').closest('div.p-3');
      const sels = [...modal.querySelectorAll('select')].map((s) => s.value);
      const inp = modal.querySelector('input.font-mono');
      return { sels, value: inp ? inp.value : null };
    });
    assert.deepEqual(crit.sels.slice(0, 3), ['DIRECT', 'product', 'eq'], 'ilk kural: DİREKT YAZ, Ürün, =');
    assert.equal(crit.value, 'Guardium', 'ilk kuralın değeri Guardium');
    if (SHOTS) {
      fs.mkdirSync(SHOTS, { recursive: true });
      await page.screenshot({ path: path.join(SHOTS, `ingest-editor-${LANG}.png`), fullPage: true });
    }

    step('2. ok düğmeleriyle sıra değişir; DİREKT YAZ kuralı yine en üste alınır');
    await page.click(testid('ingest-rule-down')); // the down arrow of the first rule (first matching button)
    assert.deepEqual(await actions(), ['LOG', 'DIRECT'], 'aşağı oku sırayı değiştirmeli');
    const ups = await page.$$(testid('ingest-rule-up'));
    assert.equal(await ups[0].evaluate((e) => e.disabled), true, 'en üstteki kuralın yukarı oku kapalı olmalı');
    await ups[1].click();
    assert.deepEqual(await actions(), ['DIRECT', 'LOG'], 'yukarı oku DİREKT YAZ kuralını başa almalı');

    step('3. kaydet (pasif): listede DİREKT YAZ rozetiyle birinci kural; API aynı sırayı döndürür');
    await page.type('input[placeholder="' + D.editor.namePlaceholder + '"]', NAME);
    await page.evaluate((txt) => {
      const b = [...document.querySelectorAll('button')].find((x) => x.innerText.includes(txt));
      b.click();
    }, D.editor.savePassive);
    await page.waitForFunction((name) => document.body.innerText.includes(name), { timeout: 30000 }, NAME);
    await page.waitForSelector(`${testid('ingest-rule-action')}[data-action=DIRECT]`, { timeout: 20000 });
    const badges = await page.$$eval(testid('ingest-rule-action'), (els) => els.map((e) => e.getAttribute('data-action')));
    assert.ok(badges.includes('DIRECT'), `listede DİREKT YAZ rozeti olmalı: ${badges}`);
    assert.equal(await page.$eval(`${testid('ingest-rule-action')}[data-action=DIRECT]`, (e) => e.innerText.trim()), D.rules.direct);
    const listed = await api('GET', '/api/v1/ingest/policies', { cookies: session.cookies });
    assert.equal(listed.status, 200);
    const mine = listed.json.policies.find((p) => p.name === NAME);
    assert.ok(mine, 'politika API listesinde olmalı');
    createdId = mine.id;
    assert.equal(mine.rules[0].action, 'DIRECT', 'API: birinci kural DIRECT');
    assert.equal(mine.rules[0].order, 1);
    assert.deepEqual(mine.rules[0].criteria.map((c) => `${c.field} ${c.operator} ${c.value}`), ['product eq Guardium']);
    assert.equal(mine.enabled, false, 'pasif kaydedildi');
    // an unknown action falls back to LOG
    const weird = await api('POST', '/api/v1/ingest/policies', { cookies: session.cookies, csrf: session.csrf, body: { id: createdId, name: NAME, enabled: false, rules: [{ description: 'x', action: 'weird', criteria: [] }, { description: 'y', action: 'direct', criteria: [] }] } });
    assert.equal(weird.status, 200, `yeniden kayıt: ${weird.status}`);
    const again = (await api('GET', '/api/v1/ingest/policies', { cookies: session.cookies })).json.policies.find((p) => p.id === createdId);
    assert.deepEqual(again.rules.map((r) => r.action), ['LOG', 'DIRECT'], 'bilinmeyen eylem LOG, küçük harfli direct DIRECT olur');

    step('4. konsol hatası / 4xx-5xx / ham anahtar / yatay taşma yok');
    const text = await page.evaluate(() => document.body.innerText);
    const raw = text.match(/\bingestPol\.[a-zA-Z]+\.[a-zA-Z.]+\b/);
    if (raw) problems.push(`ham i18n anahtarı: ${raw[0]}`);
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    if (overflow > 4) problems.push(`yatay taşma: ${overflow}px`);
    assert.deepEqual(problems, [], `sorunlar:\n${problems.join('\n')}`);
    console.log(`\nİnjest politikası arayüz duman testi geçti (${LANG}).`);
  } finally {
    if (createdId) await api('DELETE', `/api/v1/ingest/policies?id=${encodeURIComponent(createdId)}`, { cookies: session.cookies, csrf: session.csrf });
    await browser.close();
  }
})().catch((e) => {
  console.error('BAŞARISIZ:', e && e.stack ? e.stack : e);
  process.exit(1);
});
