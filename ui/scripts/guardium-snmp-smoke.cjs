// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Guardium -> Live Stream (SNMP) receiver address browser smoke test.
 *
 * Scenario: when QubeSight runs in a container, the trap receiver address given to Guardium may be the container's internal network address (192.0.2.65); no trap
 * arrives from Guardium and the screen must say why. This script checks that the screen shows this explicitly:
 *   - a warning box for the container-internal address, a "no packets from Guardium yet" state and a checklist
 *   - the receiver IP field is editable; "Apply to Guardium" is disabled while unsaved; Save sends the right body and the warning goes away
 *   - if the server says "unreachable", "Apply anyway" appears and calls with ?force=1
 *   - once packets arrive from Guardium, the source, time and count are shown; the checklist disappears
 *   - it states that the test trap only exercises the internal path
 *   - TR and EN: no untranslated key / unfilled {placeholder} / "undefined"; no console errors; no horizontal overflow on a narrow screen
 * The real session is established with a token obtained from the API (the password is NEVER typed into the UI). The /api/v1/guardium/smtp and /snmp/apply requests are mocked IN THE BROWSER:
 * nothing is written to the test system or to Guardium.
 *
 * Usage: QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/guardium-snmp-smoke.cjs [--shots=DIR]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085).
 */
const assert = require('node:assert/strict');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const SHOTS = (process.argv.find((a) => a.startsWith('--shots=')) || '').split('=')[1] || '';
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

const BAD_TEXT = [
  [/\bguardIngest\.[A-Za-z_.]+/, 'çevrilmemiş anahtar'],
  [/\{[a-z_]{1,12}\}/, 'doldurulmamış yer tutucu'],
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

// Mocked server state (per page): saved settings, warning, listener counters and calls seen.
function makeFake(over = {}) {
  const st = {
    public_host: '192.0.2.65', warning: 'container_address',
    listener: { running: true, traps_total: 1, leef_forwarded: 1, listen_addr: '0.0.0.0:162', forward_addr: 'qubesight_vector:5140', community: 'qubesight', v3_enabled: false, external_packets_total: 0, last_external_at: '', last_external_source: '' },
    saves: [], applies: [], applyReply: null, ...over,
  };
  const settings = () => ({ listen_host: '0.0.0.0', listen_port: 2525, public_host: st.public_host, alert_user: 'qubesight', alert_user_email: '', return_path: '', message_template: 'LEEF', starttls: 'NONE', vector_addr: '198.51.100.10:5140', snmp_version: 'v2c', snmp_community: '********', snmp_port: 162 }); // the server returns the community masked
  return {
    st,
    handle(url, method, body) {
      if (url.includes('/api/v1/guardium/smtp') && method === 'GET') return { status: 200, json: { settings: settings(), public_host_warning: st.warning, snmp_listener: st.listener } };
      if (url.includes('/api/v1/guardium/smtp') && method === 'POST') {
        const b = JSON.parse(body || '{}');
        st.saves.push(b);
        st.public_host = b.public_host;
        st.warning = '';
        return { status: 200, json: { status: 'ok', settings: b } };
      }
      if (url.includes('/api/v1/guardium/snmp/apply') && method === 'POST') {
        st.applies.push(url);
        if (st.applyReply) return { status: 200, json: st.applyReply(url) };
        return { status: 200, json: { status: 'ok', results: [{ step: 'alerter_snmp', status: 'success', detail: `trap alıcısı ${st.public_host}:162` }] } };
      }
      return null;
    },
  };
}

(async () => {
  const cookies = await login();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const failures = [];
  const step = async (name, fn) => {
    const started = Date.now();
    try {
      await fn();
      console.log(`ok   ${name} (${Date.now() - started} ms)`);
    } catch (e) {
      const why = String(e.message || e).split('\n').slice(0, 6).join(' | ');
      failures.push(`${name}: ${why}`);
      console.log(`FAIL ${name}\n      - ${why}`);
    }
  };

  async function open(fake, { lang = 'tr', width = 1280, height = 1100 } = {}) {
    const page = await browser.newPage();
    await page.setViewport({ width, height });
    await page.evaluateOnNewDocument((l) => {
      try {
        localStorage.setItem('qubesight-locale', l);
      } catch {
        /* no storage */
      }
    }, lang);
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    const problems = [];
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() === 'error' && !/favicon|Failed to load resource/.test(m.text())) problems.push(`konsol: ${m.text().slice(0, 200)}`);
    });
    await page.setRequestInterception(true);
    page.on('request', (req) => {
      const r = fake.handle(req.url(), req.method(), req.postData());
      if (r) req.respond({ status: r.status, contentType: 'application/json', body: JSON.stringify(r.json) });
      else req.continue();
    });
    await page.goto(`${UI}/guardium?tab=live`, { waitUntil: 'networkidle2', timeout: 180000 });
    await page.waitForSelector('[data-testid="receiver-card"]', { timeout: 60000 });
    await new Promise((r) => setTimeout(r, 300));
    return { page, problems };
  }

  async function shot(page, name) {
    if (!SHOTS) return;
    require('node:fs').mkdirSync(SHOTS, { recursive: true });
    await page.screenshot({ path: require('node:path').join(SHOTS, `${name}.png`), fullPage: true });
  }

  async function cleanText(page, problems, label) {
    const text = await page.evaluate(() => document.body.innerText || '');
    for (const [re, what] of BAD_TEXT) {
      const m = text.match(re);
      if (m) problems.push(`${what}: ${m[0]}`);
    }
    assert.deepEqual([...new Set(problems)], [], `${label}: ${[...new Set(problems)].join(' | ')}`);
    return text;
  }

  try {
    for (const lang of ['tr', 'en']) {
      await step(`konteyner iç adresi: uyarı, "paket gelmedi" ve kontrol listesi (${lang})`, async () => {
        const fake = makeFake();
        const { page, problems } = await open(fake, { lang });
        const warn = await page.$('[data-testid="receiver-warning"]');
        assert.ok(warn, 'konteyner adresi için uyarı kutusu görünmeli');
        assert.equal(await page.$eval('[data-testid="receiver-warning"]', (e) => e.getAttribute('data-code')), 'container_address');
        const warnText = await page.$eval('[data-testid="receiver-warning"]', (e) => e.textContent || '');
        assert.ok(warnText.includes('192.0.2.65'), `uyarı adresi söylemeli: ${warnText}`);
        assert.ok(await page.$('[data-testid="reachability-none"]'), 'Guardium\'dan paket gelmedi durumu görünmeli');
        assert.ok(await page.$('[data-testid="reachability-help"]'), 'kontrol listesi görünmeli');
        assert.equal(await page.$eval('[data-testid="receiver-input"]', (e) => e.value), '192.0.2.65');
        const note = await page.$eval('[data-testid="snmp-test-note-content"]', (e) => e.textContent || '');
        assert.ok(lang === 'tr' ? /yalnızca QubeSight içindeki yolu/.test(note) : /only exercises the path inside QubeSight/.test(note), `test notu: ${note}`);
        await shot(page, `container-warning-${lang}`);
        await cleanText(page, problems, 'sayfa');
        await page.close();
      });

      await step(`adres kaydı: kaydedilmemişken uygula kapalı; Kaydet doğru gövdeyi gönderir; uyarı kalkar (${lang})`, async () => {
        const fake = makeFake();
        const { page, problems } = await open(fake, { lang });
        assert.equal(await page.$eval('[data-testid="receiver-save"]', (e) => e.disabled), true, 'değişiklik yokken Kaydet kapalı');
        await page.focus('[data-testid="receiver-input"]');
        await page.$eval('[data-testid="receiver-input"]', (el) => el.select()); // a triple-click selection can be lost on a React re-render
        await page.keyboard.type('198.51.100.10');
        assert.ok(await page.$('[data-testid="receiver-unsaved"]'), 'kaydedilmemiş değişiklik uyarısı görünmeli');
        assert.equal(await page.$eval('[data-testid="snmp-apply"]', (e) => e.disabled), true, 'kaydedilmemişken Guardium\'a uygula kapalı olmalı');
        assert.equal(await page.$('[data-testid="receiver-warning"]'), null, 'düzenlenirken eski değerin uyarısı gösterilmemeli');
        await page.click('[data-testid="receiver-save"]');
        await page.waitForFunction(() => !document.querySelector('[data-testid="receiver-unsaved"]') && !document.querySelector('[data-testid="receiver-warning"]'), { timeout: 15000 });
        assert.equal(fake.st.saves.length, 1, 'tek kayıt isteği bekleniyordu');
        const body = fake.st.saves[0];
        assert.equal(body.public_host, '198.51.100.10');
        assert.equal(body.snmp_version, 'v2c', 'diğer ayarlar korunarak gönderilmeli');
        assert.equal(body.snmp_community, '********', 'maskeli community olduğu gibi geri gönderilmeli (sunucu kayıtlıyı korur)');
        assert.equal(await page.$eval('[data-testid="snmp-apply"]', (e) => e.disabled), false, 'kayıttan sonra uygula açılmalı');
        await cleanText(page, problems, 'kayıttan sonra');
        await page.close();
      });

      await step(`sunucu "erişilemez" derse "Yine de uygula" çıkar ve ?force=1 ile çağırır (${lang})`, async () => {
        const fake = makeFake({
          applyReply: (url) => (url.includes('force=1')
            ? { status: 'ok', results: [{ step: 'alerter_snmp', status: 'success', detail: 'tamam' }] }
            : { status: 'failed', code: 'receiver_unreachable', error: 'Kayıtlı trap alıcısı adresi 192.0.2.65 Guardium tarafından erişilemez (container_address).', results: [{ step: 'alerter_snmp', status: 'error', detail: 'engellendi' }] }),
        });
        const { page, problems } = await open(fake, { lang });
        await page.click('[data-testid="snmp-apply"]');
        await page.waitForSelector('[data-testid="snmp-apply-force"]', { timeout: 15000 });
        assert.match(fake.st.applies[0], /\/snmp\/apply$/, 'ilk çağrı zorlamasız olmalı');
        await page.click('[data-testid="snmp-apply-force"]');
        await page.waitForFunction(() => !document.querySelector('[data-testid="snmp-apply-force"]'), { timeout: 15000 });
        assert.match(fake.st.applies[1], /\/snmp\/apply\?force=1$/, 'ikinci çağrı ?force=1 taşımalı');
        await cleanText(page, problems, 'zorla uygula');
        await page.close();
      });

      await step(`Guardium'dan paket geldi: kaynak/zaman/sayı görünür, kontrol listesi yok, uyarı yok (${lang})`, async () => {
        const fake = makeFake({
          public_host: '198.51.100.10', warning: '',
          listener: { running: true, traps_total: 4, leef_forwarded: 4, listen_addr: '0.0.0.0:162', forward_addr: 'qubesight_vector:5140', community: 'qubesight', v3_enabled: false, external_packets_total: 3, last_external_at: '2026-10-19T12:34:56+03:00', last_external_source: '198.51.100.8' },
        });
        const { page, problems } = await open(fake, { lang });
        const ok = await page.$eval('[data-testid="reachability-ok"]', (e) => e.textContent || '');
        assert.ok(ok.includes('198.51.100.8') && /3/.test(ok), `kaynak ve sayı görünmeli: ${ok}`);
        assert.equal(await page.$('[data-testid="reachability-help"]'), null, 'paket geliyorsa kontrol listesi gizli olmalı');
        assert.equal(await page.$('[data-testid="receiver-warning"]'), null);
        await shot(page, `healthy-${lang}`);
        await cleanText(page, problems, 'sağlıklı durum');
        await page.close();
      });
    }

    await step('dar ekranda (390 px) yatay taşma yok', async () => {
      const { page, problems } = await open(makeFake(), { lang: 'tr', width: 390, height: 900 });
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      assert.ok(overflow <= 1, `yatay taşma: ${overflow}px`);
      await cleanText(page, problems, 'dar ekran');
      await page.close();
    });
  } finally {
    await browser.close();
  }

  if (failures.length) {
    console.error(`\n${failures.length} adım başarısız:\n - ${failures.join('\n - ')}`);
    process.exit(1);
  }
  console.log('\nGuardium SNMP alıcı adresi duman testi geçti.');
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
