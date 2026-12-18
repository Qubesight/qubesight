// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Browser smoke test for the mutating actions of legacy pages (which use bare fetch()).
 *
 * Why: the server rejects cookie-authenticated POST/PUT/DELETE without the X-CSRF-Token header with 403 csrf_invalid. These pages (Pipeline, Flow Sources,
 * Guardium) do not add the header themselves, so lib/csrf.ts adds it in one place; a missing header would make save/delete/key actions fail silently.
 * This test exercises those actions end to end against a real control plane and UI, and deletes everything it creates:
 *   F1 Ingest policy (passive): create -> delete                 F2 Event Hub integration: create -> test -> delete
 *   F3 Kinesis integration: create -> delete                     F4 QubeSight group: create -> delete
 *   F5 Guardium "Refresh now" (re-check)                         F6 Filebeat key: turn off -> on (returns to the original value)
 * Safety: delete requests only allow the ids of records the test created itself (request interceptor); a request to any other record is aborted and
 * the test fails. The password is never typed into the UI; the session is set up with an API token.
 *
 * Usage: QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/legacy-actions-smoke.cjs
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085).
 */
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses its own self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const tag = crypto.randomBytes(3).toString('hex');

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const login = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD }) });
  assert.equal(login.status, 200, `API girişi başarısız: ${login.status}`);
  const loginBody = await login.json();
  const setCookies = login.headers.getSetCookie();
  const cookies = setCookies.map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  const apiHeaders = { Cookie: setCookies.map((c) => c.split(';')[0]).join('; '), 'X-CSRF-Token': loginBody.csrf_token, 'Content-Type': 'application/json' };
  const api = async (method, path) => {
    const r = await fetch(API + path, { method, headers: apiHeaders });
    const t = await r.text();
    try { return { status: r.status, json: JSON.parse(t) }; } catch { return { status: r.status, json: t }; }
  };

  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const page = await browser.newPage();
  await page.setViewport({ width: 1440, height: 1000 });
  await page.evaluateOnNewDocument(() => localStorage.setItem('qubesight-locale', 'tr'));
  for (const c of cookies) await page.setCookie({ ...c, url: UI });
  page.on('dialog', (d) => d.accept().catch(() => undefined)); // delete confirmations

  const problems = [];
  const muts = [];
  const allowedDeletes = new Set(); // ids of the records created by the test only
  const violations = [];
  page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message).split('\n')[0]}`));
  page.on('console', (m) => {
    if (m.type() === 'error' && !/favicon|Failed to load resource.*(401|404)/.test(m.text())) problems.push(`konsol: ${m.text().slice(0, 150)}`);
  });
  await page.setRequestInterception(true);
  page.on('request', (req) => {
    if (req.method() === 'DELETE' && req.url().includes('/api/')) {
      const ok = [...allowedDeletes].some((id) => req.url().includes(encodeURIComponent(id)) || req.url().includes(id));
      if (!ok) {
        violations.push(`${req.method()} ${req.url().replace(UI, '')}`);
        req.abort().catch(() => undefined);
        return;
      }
    }
    req.continue().catch(() => undefined);
  });
  page.on('response', (r) => {
    const q = r.request();
    if (q.method() !== 'GET' && r.url().includes('/api/')) muts.push({ m: q.method(), u: r.url().replace(UI, ''), s: r.status(), csrf: !!q.headers()['x-csrf-token'] });
  });

  const text = () => page.evaluate(() => document.body.innerText || '');
  const waitText = async (needle, ms = 20000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if ((await text().catch(() => '')).includes(needle)) return;
      await sleep(250);
    }
    throw new Error(`"${needle}" görünmedi`);
  };
  const go = async (url) => {
    await page.goto(UI + url, { waitUntil: 'networkidle2', timeout: 90000 });
    await page.waitForFunction(() => !document.querySelector('.animate-spin'), { timeout: 30000 }).catch(() => undefined);
    await sleep(600);
  };
  const clickText = (label, scope) => page.evaluate((l, sc) => {
    const root = (sc && document.querySelector(sc)) || document;
    const b = Array.from(root.querySelectorAll('button')).find((x) => (x.textContent || '').trim().includes(l));
    if (!b) return false;
    b.click();
    return true;
  }, label, scope || null);
  // Text box: fields without a type attribute also count as 'text'; writes use the native setter + input event.
  const setField = (index, value) => page.evaluate((i, v) => {
    const root = document.querySelector('.fixed.inset-0') || document;
    const el = Array.from(root.querySelectorAll('input')).filter((e) => e.type === 'text')[i];
    if (!el) throw new Error(`metin alanı yok: ${i}`);
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v);
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }, index, value);
  // Climbs up from the element whose title equals the given name exactly (not a notification text) and clicks the first matching button.
  const clickNear = (name, re) => page.evaluate((n, src) => {
    const rx = new RegExp(src, 'i');
    const leaf = Array.from(document.querySelectorAll('*')).find((e) => e.children.length === 0 && (e.textContent || '').trim() === n);
    for (let el = leaf, i = 0; el && i < 10; i += 1, el = el.parentElement) {
      const btn = Array.from(el.querySelectorAll('button')).find((b) => rx.test(`${b.title || ''} ${b.getAttribute('aria-label') || ''} ${(b.textContent || '').trim()}`));
      if (btn) { btn.click(); return true; }
    }
    return false;
  }, name, re.source);
  const clickNearWait = async (name, re, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (await clickNear(name, re)) return true;
      await sleep(300);
    }
    return false;
  };
  // Row actions live in the shared RowActions overflow menu (testId `<prefix>-menu`); items are `row-action-<id>`, rendered in a portal.
  const clickRowAction = async (menuTestId, actionId, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      const opened = await page.evaluate((m) => {
        const b = document.querySelector(`[data-testid="${m}"]`);
        if (!b) return false;
        b.click();
        return true;
      }, `${menuTestId}-menu`);
      if (opened) {
        await sleep(200);
        const hit = await page.evaluate((id) => {
          const item = document.querySelector(`[data-testid="row-action-${id}"]`);
          if (!item || item.getAttribute('aria-disabled') === 'true' || item.disabled) return false;
          item.click();
          return true;
        }, actionId);
        if (hit) return true;
      }
      await sleep(300);
    }
    return false;
  };
  const untilGone = async (probe, what) => {
    for (let i = 0; i < 25; i += 1) {
      if (!(await probe())) return;
      await sleep(300);
    }
    throw new Error(`${what} silinmedi`);
  };
  // In-app confirm dialog (components/ui/ConfirmModal): delete and close confirmations are asked with this instead of the browser's confirm().
  const confirmApp = async (ms = 8000) => {
    const ok = await page.waitForSelector('[data-testid=confirm-modal-ok]', { timeout: ms }).catch(() => null);
    if (!ok) return false;
    await ok.click();
    await page.waitForFunction(() => !document.querySelector('[data-testid=confirm-modal]'), { timeout: 8000 }).catch(() => undefined);
    return true;
  };
  const waitModalClosed = () => page.waitForFunction(() => !document.querySelector('.fixed.inset-0'), { timeout: 15000 });
  const lastMut = (re) => [...muts].reverse().find((x) => re.test(`${x.m} ${x.u}`));

  const results = [];
  const flow = async (name, fn) => {
    const before = muts.length;
    try {
      await fn();
      results.push([name, true, muts.slice(before).map((x) => `${x.m} ${x.u.split('?')[0]} ${x.s}${x.csrf ? '' : ' (CSRF YOK)'}`).join(' · ')]);
    } catch (e) {
      results.push([name, false, `${e.message} | ${muts.slice(before).map((x) => `${x.m} ${x.u.split('?')[0]} ${x.s}`).join(' · ')}`]);
    }
  };

  // F1 - ingest policy (passive, so it does not affect pipeline behavior)
  const polName = `zz-ui-ingest-${tag}`;
  await flow('F1 alım politikası (pasif) oluştur/sil', async () => {
    await go('/pipeline?tab=ingest');
    assert.ok(await clickText('Yeni politika'), 'Yeni politika düğmesi yok');
    await sleep(500);
    await setField(0, polName);
    assert.ok(await clickText('Kaydet (devre dışı)'), 'Kaydet (devre dışı) yok');
    await waitModalClosed();
    const mine = ((await api('GET', '/api/v1/ingest/policies')).json.policies || []).find((p) => p.name === polName);
    assert.ok(mine, 'API listesinde yok');
    assert.equal(mine.enabled, false, 'pasif kaydedilmeli');
    allowedDeletes.add(mine.id);
    // Delete sits in the policy card's row menu ("..."): open the menu next to the name, then pick the delete item.
    assert.ok(await clickNearWait(polName, /işlemler|actions/), 'politika işlem menüsü bulunamadı');
    await page.waitForSelector('[data-testid=row-action-delete]', { timeout: 5000 });
    await page.click('[data-testid=row-action-delete]');
    assert.ok(await confirmApp(), 'silme onay penceresi açılmadı');
    await untilGone(async () => ((await api('GET', '/api/v1/ingest/policies')).json.policies || []).some((p) => p.name === polName), 'politika');
  });

  // F2 - Event Hub (closed local port; only the save/test/delete UI is tested)
  const ehName = `zz-eh-${tag}`;
  await flow('F2 Event Hub entegrasyonu oluştur/test/sil', async () => {
    await go('/stream-sources?tab=eventhub');
    // Header "New integration" when the list has rows, "Add first integration" in the empty state.
    assert.ok(await page.evaluate(() => {
      const b = document.querySelector('[data-testid="eventhub-new"], [data-testid="eventhub-add-first"]');
      if (!b) return false;
      b.click();
      return true;
    }), 'Yeni entegrasyon düğmesi yok');
    await sleep(500);
    await setField(0, ehName);
    await setField(1, '127.0.0.1:9');
    await setField(2, 'zz-topic');
    assert.ok(await clickText('Kaydet', '.fixed.inset-0'), 'Kaydet yok');
    await waitModalClosed();
    const mine = ((await api('GET', '/api/v1/eventhub/integrations')).json.integrations || []).find((i) => i.name === ehName);
    assert.ok(mine, 'API listesinde yok');
    allowedDeletes.add(mine.id);
    assert.ok(await clickRowAction(`eventhub-actions-${mine.id}`, 'test', 8000), 'Test eylemi bulunamadı');
    await sleep(4000);
    assert.equal(lastMut(/POST \/api\/v1\/eventhub\/test/)?.s, 200, 'test isteği 200 dönmeli (bağlantı hatası gövdede bildirilir)');
    assert.ok(await clickRowAction(`eventhub-actions-${mine.id}`, 'delete'), 'sil eylemi bulunamadı');
    assert.ok(await confirmApp(), 'silme onay penceresi açılmadı');
    await untilGone(async () => ((await api('GET', '/api/v1/eventhub/integrations')).json.integrations || []).some((i) => i.name === ehName), 'Event Hub');
  });

  // F3 - Kinesis (deleted before the worker starts listening, which takes ~15 s)
  const knName = `zz-kn-${tag}`;
  await flow('F3 Kinesis entegrasyonu oluştur/sil', async () => {
    await go('/stream-sources?tab=kinesis');
    assert.ok(await page.evaluate(() => {
      const b = document.querySelector('[data-testid="kinesis-new"], [data-testid="kinesis-add-first"]');
      if (!b) return false;
      b.click();
      return true;
    }), 'Yeni entegrasyon düğmesi yok');
    await sleep(500);
    await setField(0, knName);
    await setField(2, 'zz-stream');
    assert.ok(await clickText('Kaydet', '.fixed.inset-0'), 'Kaydet yok');
    await waitModalClosed();
    const mine = ((await api('GET', '/api/v1/kinesis/integrations')).json.integrations || []).find((i) => i.name === knName);
    assert.ok(mine, 'API listesinde yok');
    allowedDeletes.add(mine.id);
    assert.ok(await clickRowAction(`kinesis-actions-${mine.id}`, 'delete'), 'sil eylemi bulunamadı');
    assert.ok(await confirmApp(), 'silme onay penceresi açılmadı');
    await untilGone(async () => ((await api('GET', '/api/v1/kinesis/integrations')).json.integrations || []).some((i) => i.name === knName), 'Kinesis');
  });

  // F4 - QubeSight group (PostgreSQL metadata only)
  const grpName = `zz-ui-group-${tag}`;
  await flow('F4 QubeSight grubu oluştur/sil', async () => {
    await go('/guardium?tab=groups');
    assert.ok(await clickText('Yeni grup'));
    await sleep(500);
    await setField(0, grpName);
    assert.ok(await clickText('Kaydet', '.fixed.inset-0'), 'Kaydet yok');
    await waitModalClosed();
    await page.waitForNetworkIdle({ idleTime: 800, timeout: 20000 }).catch(() => undefined); // let the list refresh after the save finish
    await page.evaluate((n) => {
      const i = Array.from(document.querySelectorAll('input')).find((x) => /ara|search/i.test(x.placeholder || ''));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(i, n);
      i.dispatchEvent(new Event('input', { bubbles: true }));
    }, grpName);
    assert.ok(await clickText('Ara'), 'Ara düğmesi yok');
    await waitText(grpName);
    const found = (await api('GET', `/api/v1/guardium/groups?search=${encodeURIComponent(grpName)}&limit=5`)).json;
    const mine = (found.items || []).find((g) => g.description === grpName);
    assert.ok(mine, 'API listesinde yok');
    allowedDeletes.add(String(mine.group_id));
    // Row actions sit in the row's "..." menu (RowActions): open it, then pick "Sil".
    assert.ok(await clickNearWait(grpName, /eylemler|actions/), 'satır menüsü bulunamadı');
    await sleep(300);
    assert.ok(await page.evaluate(() => { const b = document.querySelector('[data-testid="row-action-delete"]'); if (b) b.click(); return !!b; }), 'sil menü öğesi bulunamadı');
    assert.ok(await confirmApp(), 'silme onay penceresi açılmadı');
    await untilGone(async () => ((await api('GET', `/api/v1/guardium/groups?search=${encodeURIComponent(grpName)}&limit=5`)).json.items || []).some((g) => g.description === grpName), 'grup');
  });

  // F5 - Guardium re-check (status polling only)
  await flow('F5 Guardium Anlık Yenile (recheck)', async () => {
    await go('/stream-sources?tab=guardium');
    assert.ok(await clickText('Şimdi yenile'), 'Şimdi yenile yok');
    await sleep(3000);
    const m = lastMut(/POST \/api\/v1\/guardium\/recheck/);
    assert.ok(m, 'recheck isteği gitmedi');
    assert.equal(m.s, 200, `recheck ${m.s}`);
  });

  // F6 - Filebeat key (returns to the original value)
  await flow('F6 Filebeat anahtarı kapat/aç', async () => {
    const original = (await api('GET', '/api/v1/filebeat/settings')).json.enabled;
    await go('/stream-sources?tab=filebeat');
    const toggle = () => page.evaluate(() => {
      const sw = document.querySelector('[data-testid=filebeat-toggle]');
      if (!sw) return false;
      sw.click();
      return true;
    });
    assert.ok(await toggle(), 'anahtar yok');
    // Turning off asks for confirmation (live Filebeat logs are not written); turning on needs none.
    if (original) assert.ok(await confirmApp(), 'kapatma onay penceresi açılmadı');
    await sleep(2500);
    assert.equal((await api('GET', '/api/v1/filebeat/settings')).json.enabled, !original, 'değer değişmedi');
    assert.ok(await toggle());
    if (!original) assert.ok(await confirmApp(), 'kapatma onay penceresi açılmadı');
    await sleep(2500);
    assert.equal((await api('GET', '/api/v1/filebeat/settings')).json.enabled, original, 'özgün değere dönmedi');
  });

  await browser.close();
  for (const [name, ok, detail] of results) console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}\n       ${detail}`);
  const bad = muts.filter((m) => m.s >= 400);
  const noCsrf = muts.filter((m) => !m.csrf);
  if (violations.length) console.log(`Engellenen beklenmeyen silme istekleri: ${violations.join('; ')}`);
  if (bad.length) console.log(`4xx/5xx: ${bad.map((b) => `${b.m} ${b.u} ${b.s}`).join('; ')}`);
  if (noCsrf.length) console.log(`CSRF üstbilgisiz değiştirici istekler: ${noCsrf.map((b) => `${b.m} ${b.u}`).join('; ')}`);
  if (problems.length) console.log(`Konsol/istisna sorunları:\n - ${[...new Set(problems)].join('\n - ')}`);
  const failed = results.filter((r) => !r[1]).length + bad.length + noCsrf.length + violations.length + problems.length;
  console.log(failed ? `\nBAŞARISIZ (${results.filter((r) => r[1]).length}/${results.length} akış geçti)` : `\nTAMAM: ${results.length} eski-sayfa akışı çalışıyor; ${muts.length} değiştirici istek, hepsi CSRF üstbilgili.`);
  process.exit(failed ? 1 : 0);
})().catch((e) => {
  console.error(e);
  process.exit(2);
});
