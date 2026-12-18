// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Settings -> GUI Certificate browser smoke test.
 *
 * Drives the tab end to end with headless Chromium against a real stack (HTTPS front door + control plane + UI):
 *   - the fingerprint of the certificate in use shown on screen is the same as what the server ACTUALLY serves (read from the TLS handshake);
 *   - uploading your own certificate (check -> confirm -> activate; the served certificate changes immediately, the key field is cleared), rejection of a mismatched key;
 *   - a REAL chain produced by a "customer CA" (server + intermediate certificate): the chain is shown and a client that knows the root verifies the handshake;
 *   - CSR flow: generate a request (the key stays on the server) -> the CA signs -> upload the certificate WITHOUT a key (the pending request's key is used) -> verified handshake;
 *   - connecting under another name (qs-smoke.test) gives a "name not in certificate" warning and one click selects a certificate covering that name;
 *   - return to the previous certificate; CSR creation/deletion.
 * The password is NOT typed into the UI: the session is set up with a token obtained from the API (cookies). Private keys belong only to the single-use certificates this test generates.
 * Checked: no error/exception in the browser console, no 4xx/5xx on /api/ calls apart from the expected 422, no untranslated key / "undefined" / "NaN",
 * the key does not remain in browser storage or page text, the key field is masked, no horizontal overflow on a narrow screen. At the end of each flow the first certificate is restored.
 *
 * The CA/CSR steps need `go` (cmd/control-plane/tools/tlsfixture); without `go` these steps are skipped (also skipped with QS_TLS_NO_FIXTURE=1).
 *
 * WARNING: temporarily changes the GUI certificate of the target stack (reverts after each flow). Run only on a test stack.
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/tls-ui-smoke.cjs [--lang=tr|en]
 * Environment: QS_UI_URL (default https://localhost:3000), QS_SMOKE_OUT (screenshots), QS_TLS_NO_FIXTURE=1.
 */
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const https = require('node:https');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const tls = require('node:tls');
const { pathToFileURL } = require('node:url');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'https://localhost:3000').replace(/\/$/, '');
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-tls-smoke');
const arg = (name, def) => (process.argv.find((a) => a.startsWith(`--${name}=`)) || '').split('=')[1] || def;
const LANG = arg('lang', 'tr');
const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

const BAD_TEXT = [
  [/\b(?:tls|hubs)\.[a-z]+\.[A-Za-z_.-]+/, 'çevrilmemiş anahtar'],
  [/\{[a-z0-9_]{1,12}\}/, 'doldurulmamış yer tutucu'],
  [/\bundefined\b/, '"undefined" metni'],
  [/\bNaN\b/, '"NaN" metni'],
  [/\[object Object\]/, '[object Object]'],
  [/Invalid Date/, 'Invalid Date'],
];

const uiUrl = new URL(UI);
const uiPort = Number(uiUrl.port || 443);
const EXTRA_HOST = 'qs-smoke.test'; // mapped to the UI's address in Chrome via --host-resolver-rules (no DNS needed)
const CONTROL_PLANE = path.resolve(__dirname, '../../cmd/control-plane');

/** API login over HTTPS without verifying the certificate (may be self-signed); connects only to this test stack. */
function apiLogin() {
  return new Promise((resolve, reject) => {
    const body = JSON.stringify({ username: USER, password: PASS });
    const req = https.request({ hostname: uiUrl.hostname, port: uiPort, path: '/api/v1/auth/login', method: 'POST', rejectUnauthorized: false, headers: { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) } }, (res) => {
      res.resume();
      res.on('end', () => {
        if (res.statusCode !== 200) return reject(new Error(`API girişi başarısız: HTTP ${res.statusCode}`));
        const cookies = (res.headers['set-cookie'] || []).map((c) => {
          const [pair] = c.split(';');
          const i = pair.indexOf('=');
          return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
        });
        if (!cookies.length) return reject(new Error('oturum çerezi alınamadı'));
        resolve(cookies);
      });
    });
    req.on('error', reject);
    req.end(body);
  });
}

/** SHA-256 fingerprint of the certificate the server is currently serving (from the TLS handshake). */
function servedFingerprint() {
  return new Promise((resolve, reject) => {
    const s = tls.connect({ host: uiUrl.hostname, port: uiPort, rejectUnauthorized: false, servername: net.isIP(uiUrl.hostname) ? undefined : uiUrl.hostname }, () => {
      const fp = s.getPeerCertificate().fingerprint256;
      s.destroy();
      resolve(fp);
    });
    s.on('error', reject);
  });
}

/** VERIFIED handshake of a client that knows only the given root: the chain cannot be built if the server does not also send the intermediate certificate. */
function verifiedHandshake(rootPem, name) {
  return new Promise((resolve, reject) => {
    const opts = { host: uiUrl.hostname, port: uiPort, ca: [rootPem], rejectUnauthorized: true, checkServerIdentity: (_h, cert) => tls.checkServerIdentity(name, cert) };
    if (!net.isIP(uiUrl.hostname)) opts.servername = uiUrl.hostname;
    const s = tls.connect(opts, () => {
      const authorized = s.authorized;
      const cert = s.getPeerCertificate(true);
      s.destroy();
      resolve({ authorized, issuer: (cert.issuer || {}).CN || '', subject: (cert.subject || {}).CN || '' });
    });
    s.on('error', reject);
  });
}

function fixture(args) {
  const r = spawnSync('go', ['run', './tools/tlsfixture', ...args], { cwd: CONTROL_PLANE, encoding: 'utf8', timeout: 180000 });
  if (r.status !== 0) throw new Error(`tlsfixture başarısız: ${(r.stderr || '').trim().slice(-300)}`);
  return JSON.parse(r.stdout.trim().split('\n').pop());
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-tls-smoke-'));
  const { generateSelfSigned } = await import(pathToFileURL(path.resolve(__dirname, '../../scripts/installer/lib/tls.mjs')).href);
  const haveGo = process.env.QS_TLS_NO_FIXTURE !== '1' && spawnSync('go', ['version'], { encoding: 'utf8' }).status === 0;
  const cookies = await apiLogin();
  const browser = await puppeteer.launch({
    executablePath: resolveBrowserPath(),
    headless: 'new',
    acceptInsecureCerts: true,
    args: ['--no-sandbox', '--disable-dev-shm-usage', `--host-resolver-rules=MAP ${EXTRA_HOST} ${uiUrl.hostname}`],
  });
  const problems = [];
  const steps = [];
  let page;
  let shotSeq = 0;
  let expect422 = false;
  const shot = async (name, p = page) => p.screenshot({ path: path.join(OUT, `${LANG}-tls-${name}.png`), fullPage: true });
  const step = async (name, fn) => {
    const started = Date.now();
    try {
      await fn();
      steps.push(name);
      console.log(`ok   ${name} (${Date.now() - started} ms)`);
    } catch (e) {
      problems.push(`${name}: ${String(e.message || e).split('\n')[0]}`);
      console.log(`FAIL ${name}: ${String(e.message || e).split('\n')[0]}`);
      try {
        await shot(`fail-${++shotSeq}`);
      } catch {
        /* screenshot could not be taken */
      }
    }
  };
  const sel = (id) => `[data-testid="${id}"]`;
  const text = (p = page) => p.evaluate(() => document.body.innerText || '');
  const fill = async (selector, value, p = page) => {
    await p.$eval(selector, (el, v) => {
      const proto = el.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }, String(value));
  };
  const loaded = (p = page) => p.waitForSelector('[data-testid="tls-view"][data-loaded="true"]', { timeout: 90000 });
  const uiFingerprint = (p = page) => p.$eval(sel('tls-fingerprint'), (e) => e.textContent.trim());
  const source = (p = page) => p.$eval(sel('tls-source'), (e) => e.dataset.source);
  const waitSource = (want, p = page) => p.waitForFunction((w) => (document.querySelector('[data-testid="tls-source"]') || {}).dataset?.source === w, { timeout: 30000 }, want);
  const waitFingerprintChange = (from, p = page) => p.waitForFunction((f) => { const e = document.querySelector('[data-testid="tls-fingerprint"]'); return e && e.textContent.trim() !== f; }, { timeout: 30000 }, from);
  const noticeText = () => page.$eval(sel('tls-notice'), (e) => e.textContent || '').catch(() => '');
  const confirmYes = async (p = page) => {
    await p.waitForSelector(sel('tls-confirm'));
    await p.click(sel('tls-confirm-yes'));
    await p.waitForFunction(() => !document.querySelector('[data-testid="tls-confirm"]'), { timeout: 30000 });
  };
  const rollbackToInitial = async () => {
    await page.click(sel('tls-rollback'));
    await confirmYes();
    await waitSource(initialSource);
    await page.waitForFunction((f) => { const e = document.querySelector('[data-testid="tls-fingerprint"]'); return e && e.textContent.trim() === f; }, { timeout: 30000 }, initialFp);
    assert.equal(await servedFingerprint(), initialFp, 'sunucu ilk sertifikayı yeniden sunmalı');
  };

  const names = [uiUrl.hostname, 'localhost', '127.0.0.1', '::1'];
  const custom = generateSelfSigned({ hosts: names, organization: 'Customer Corp' });
  const other = generateSelfSigned({ hosts: names, organization: 'Customer Corp' });
  let initialFp = '';
  let initialSource = '';

  try {
    page = await browser.newPage();
    await page.setViewport({ width: 1440, height: 2800 });
    const prepare = async (p, url) => {
      await p.evaluateOnNewDocument((lang) => {
        try { localStorage.setItem('qubesight-locale', lang); } catch { /* storage unavailable */ }
      }, LANG);
      for (const c of cookies) await p.setCookie({ ...c, url });
      p.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
      p.on('console', (m) => {
        if (m.type() !== 'error') return;
        const t = m.text();
        if (/favicon|Failed to load resource: the server responded with a status of (401|404|422)/.test(t) && !/\/api\/v1\/(?!admin\/tls)/.test(t)) return;
        problems.push(`konsol: ${t.slice(0, 200)}`);
      });
      p.on('response', (r) => {
        const u = r.url();
        if (!u.includes('/api/') || u.includes('/auth/me')) return;
        if (r.status() === 422 && expect422 && u.includes('/admin/tls/apply')) return;
        if (r.status() >= 400) problems.push(`HTTP ${r.status()} ${u.replace(/^https:\/\/[^/]+/, '')}`);
      });
    };
    await prepare(page, UI);

    await step('sekme açılır; gösterilen parmak izi sunucunun GERÇEKTEN sunduğuyla aynıdır', async () => {
      await page.goto(`${UI}/settings?tab=tls`, { waitUntil: 'networkidle2', timeout: 150000 });
      await page.waitForSelector(sel('tls-view'), { timeout: 60000 });
      await loaded();
      await page.waitForSelector(sel('tls-active'));
      initialFp = await uiFingerprint();
      initialSource = await source();
      assert.equal(initialFp, await servedFingerprint(), 'ekrandaki parmak izi TLS el sıkışmasındakiyle aynı olmalı');
      assert.ok(['self-signed', 'installer'].includes(initialSource), `kaynak ${initialSource}`);
      const shown = await page.$eval(sel('tls-names'), (e) => e.textContent || '');
      for (const n of ['localhost', '127.0.0.1']) assert.ok(shown.includes(n), `${n} kapsanan adlarda görünmeli: ${shown}`);
      assert.equal(await page.$(sel('tls-host-warning')), null, 'bağlanılan adres sertifikada olduğundan uyarı olmamalı');
      assert.equal(await page.$eval(sel('tls-days-left'), (e) => Number(e.dataset.days) > 300), true, 'yeni sertifika uzun ömürlü olmalı');
      assert.ok(await page.$(sel('tls-download')), 'indirme bağlantısı');
      await shot('1-initial');
    });

    await step('kendi sertifikasını yükle: denetle → onayla → etkinleştir; sunulan sertifika hemen değişir, anahtar alanı temizlenir', async () => {
      await fill('#tls-cert', custom.certPem);
      await fill('#tls-key', custom.keyPem);
      assert.equal(await page.$eval('#tls-key', (e) => getComputedStyle(e).webkitTextSecurity), 'disc', 'anahtar alanı maskeli olmalı');
      await page.click(sel('tls-check'));
      await page.waitForSelector('[data-testid="tls-findings"][data-ok="true"]', { timeout: 30000 });
      assert.ok(await page.$('[data-testid="tls-findings"] [data-code="self_signed"]'), 'kendinden imzalı notu görünmeli');
      await shot('2-checked');
      await page.click(sel('tls-apply'));
      await confirmYes();
      await waitSource('custom');
      const expected = new crypto.X509Certificate(custom.certPem).fingerprint256;
      assert.equal(await uiFingerprint(), expected, 'ekrandaki parmak izi yüklenen sertifikanınki olmalı');
      assert.equal(await servedFingerprint(), expected, 'sunucu YENİ sertifikayı hemen sunmalı (yeniden başlatmadan)');
      assert.match(await noticeText(), /etkinleştirildi|activated/i);
      assert.equal(await page.$eval('#tls-key', (e) => e.value), '', 'başarıdan sonra anahtar bellekten silinmeli');
      assert.equal(await page.$eval('#tls-cert', (e) => e.value), '');
      assert.ok(await page.$(sel('tls-previous')), 'önceki sertifika saklanmalı');
      assert.match(await page.$eval(sel('tls-issuer'), (e) => e.textContent), /\((kendinden imzalı|self-signed)\)/, 'veren satırı kendinden imzalı olduğunu söylemeli');
      await shot('3-applied');
    });

    await step('anahtar hiçbir tarayıcı deposunda ve sayfa metninde yok', async () => {
      const dump = await page.evaluate(() => JSON.stringify({ l: { ...localStorage }, s: { ...sessionStorage } }));
      const body = await text();
      const keyBody = custom.keyPem.split('\n').filter((l) => l && !l.startsWith('-----')).join('');
      for (const hay of [dump, body]) {
        assert.ok(!hay.includes('PRIVATE KEY') && !hay.includes(keyBody.slice(0, 40)), 'özel anahtar sızmış');
      }
    });

    await step('eşleşmeyen anahtar reddedilir: bulgu listesi key_mismatch gösterir, sunulan sertifika değişmez', async () => {
      expect422 = true;
      const before = await servedFingerprint();
      await fill('#tls-cert', custom.certPem);
      await fill('#tls-key', other.keyPem);
      await page.click(sel('tls-apply'));
      await confirmYes();
      await page.waitForSelector('[data-testid="tls-findings"][data-ok="false"] [data-code="key_mismatch"]', { timeout: 30000 });
      expect422 = false;
      assert.equal(await servedFingerprint(), before, 'reddedilen sertifika sunulanı değiştirmemeli');
      assert.equal(await source(), 'custom');
      await shot('4-mismatch');
      await fill('#tls-cert', '');
      await fill('#tls-key', '');
    });

    await step('önceki sertifikaya dön: ilk sertifika geri gelir', async () => {
      await rollbackToInitial();
      await shot('5-rolled-back');
    });

    await step('başka bir adla bağlanınca "ad sertifikada yok" uyarısı çıkar; tek tıkla o adı kapsayan sertifika üretilir', async () => {
      const extra = `https://${EXTRA_HOST}:${uiPort}`;
      const p2 = await browser.newPage();
      await p2.setViewport({ width: 1440, height: 2800 });
      await prepare(p2, extra);
      try {
        await p2.goto(`${extra}/settings?tab=tls`, { waitUntil: 'networkidle2', timeout: 150000 });
        await loaded(p2);
        await p2.waitForSelector(sel('tls-host-warning'), { timeout: 30000 });
        assert.match(await p2.$eval(sel('tls-host-warning'), (e) => e.textContent), new RegExp(EXTRA_HOST.replace(/\./g, '\\.')), 'uyarı bağlanılan adı söylemeli');
        await shot('6a-host-warning', p2);
        assert.equal(await p2.$eval(sel('tls-regen-hosts'), (e) => e.value.includes('qs-smoke.test')), true, 'yenileme alanı bağlanılan adı içermeli');
        await p2.click(sel('tls-regen-for-host'));
        await p2.waitForFunction(() => !document.querySelector('[data-testid="tls-host-warning"]'), { timeout: 30000 });
        await waitSource('self-signed', p2);
        const names2 = await p2.$eval(sel('tls-names'), (e) => e.textContent || '');
        assert.ok(names2.includes(EXTRA_HOST), `yeni sertifika ${EXTRA_HOST} adını kapsamalı: ${names2}`);
        const fp = await uiFingerprint(p2);
        assert.notEqual(fp, initialFp);
        assert.equal(await servedFingerprint(), fp);
        await shot('6b-host-fixed', p2);
      } finally {
        await p2.close();
      }
      await page.reload({ waitUntil: 'networkidle2' });
      await loaded();
      await rollbackToInitial();
    });

    if (haveGo) {
      await step('müşteri CA\'sının gerçek zinciri (sunucu + ara sertifika) yüklenir: zincir gösterilir, kökü bilen istemci el sıkışmayı doğrular', async () => {
        const ca = fixture(['chain', '-dir', path.join(work, 'ca'), '-hosts', [uiUrl.hostname, 'localhost', '127.0.0.1', EXTRA_HOST].join(',')]);
        const rootPem = fs.readFileSync(ca.root, 'utf8');
        await fill('#tls-cert', fs.readFileSync(ca.chain, 'utf8'));
        await fill('#tls-key', fs.readFileSync(ca.key, 'utf8'));
        await page.click(sel('tls-check'));
        await page.waitForSelector('[data-testid="tls-findings"][data-ok="true"]', { timeout: 30000 });
        assert.equal(await page.$('[data-testid="tls-findings"] [data-code="chain_incomplete"]'), null, 'zincir eksik uyarısı olmamalı');
        assert.equal(await page.$('[data-testid="tls-findings"] [data-code="self_signed"]'), null, 'CA imzalı sertifika kendinden imzalı değildir');
        await page.click(sel('tls-apply'));
        await confirmYes();
        await waitSource('custom');
        const rows = await page.$$eval(`${sel('tls-chain')} > div`, (els) => els.map((e) => e.textContent));
        assert.equal(rows.length, 2, `zincirde sunucu + ara sertifika görünmeli: ${rows}`);
        assert.match(rows[1], /Customer Test Root CA|Issuing CA/);
        assert.match(await page.$eval(sel('tls-issuer'), (e) => e.textContent), /Customer Test Issuing CA/);
        assert.ok(!/\((kendinden imzalı|self-signed)\)/.test(await page.$eval(sel('tls-issuer'), (e) => e.textContent)));
        const hs = await verifiedHandshake(rootPem, uiUrl.hostname);
        assert.equal(hs.authorized, true, 'kökü bilen istemci zinciri doğrulamalı (ara sertifika sunulmalı)');
        assert.equal(hs.issuer, 'Customer Test Issuing CA');
        await shot('7-ca-chain');
        await rollbackToInitial();
      });

      await step('CSR: oluştur (anahtar sunucuda kalır), CA imzalar, sertifika ANAHTARSIZ yüklenir; bekleyen isteğin anahtarı kullanılır', async () => {
        await page.waitForSelector(sel('tls-csr-create'));
        await fill('#tls-csr-cn', uiUrl.hostname);
        await fill('#tls-csr-hosts', [uiUrl.hostname, 'localhost', '127.0.0.1'].join(', '));
        await page.click(sel('tls-csr-create'));
        await page.waitForSelector(sel('tls-csr-pending'), { timeout: 30000 });
        const pem = await page.$eval(sel('tls-csr-pem'), (e) => e.value);
        assert.match(pem, /^-----BEGIN CERTIFICATE REQUEST-----/);
        assert.ok(!pem.includes('PRIVATE KEY'), 'istek özel anahtar içermemeli');
        assert.ok(await page.$(sel('tls-key-pending-hint')), 'anahtar alanında bekleyen istek ipucu görünmeli');
        await shot('8a-csr');
        const csrFile = path.join(work, 'request.pem');
        fs.writeFileSync(csrFile, pem);
        const signed = fixture(['sign', '-dir', path.join(work, 'ca2'), '-csr', csrFile]);
        const rootPem = fs.readFileSync(signed.root, 'utf8');
        await fill('#tls-cert', fs.readFileSync(signed.chain, 'utf8'));
        assert.equal(await page.$eval('#tls-key', (e) => e.value), '', 'anahtar alanı boş kalmalı');
        await page.click(sel('tls-check'));
        await page.waitForSelector('[data-testid="tls-findings"][data-ok="true"] [data-code="key_from_pending_csr"]', { timeout: 30000 });
        await page.click(sel('tls-apply'));
        await confirmYes();
        await waitSource('custom');
        await page.waitForFunction(() => !document.querySelector('[data-testid="tls-csr-pending"]'), { timeout: 30000 });
        const hs = await verifiedHandshake(rootPem, uiUrl.hostname);
        assert.equal(hs.authorized, true, 'CA imzalı sertifika, sunucuda üretilen anahtarla sunulmalı ve doğrulanmalı');
        await shot('8b-csr-applied');
        await rollbackToInitial();
      });
    } else {
      console.log('atlandı: CA/CSR adımları (go yok ya da QS_TLS_NO_FIXTURE=1)');
    }

    await step('CSR oluştur ve sil; bekleyen istek kalmaz', async () => {
      await page.waitForSelector(sel('tls-csr-create'));
      await page.click(sel('tls-csr-create'));
      await page.waitForSelector(sel('tls-csr-pending'), { timeout: 30000 });
      await page.click(sel('tls-csr-discard'));
      await confirmYes();
      await page.waitForFunction(() => !document.querySelector('[data-testid="tls-csr-pending"]'), { timeout: 30000 });
      assert.equal(await page.$(sel('tls-key-pending-hint')), null);
    });

    await step('test sonunda ilk sertifika sunuluyor', async () => {
      assert.equal(await servedFingerprint(), initialFp);
      assert.equal(await source(), initialSource);
    });

    await step('dar ekranda yatay kaydırma yok', async () => {
      await page.setViewport({ width: 390, height: 900 });
      await page.reload({ waitUntil: 'networkidle2' });
      await loaded();
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      assert.ok(overflow <= 1, `yatay taşma ${overflow}px`);
      await shot('9-mobile');
    });

    const body = await text();
    for (const [re, what] of BAD_TEXT) {
      const m = body.match(re);
      if (m) problems.push(`${what}: ${m[0]}`);
    }
  } finally {
    await browser.close();
    fs.rmSync(work, { recursive: true, force: true });
  }
  const unique = [...new Set(problems)];
  console.log(`\nGUI sertifikası arayüz duman testi: ${steps.length} adım geçti, ${unique.length} bulgu (ekran görüntüleri: ${OUT})`);
  if (unique.length) {
    for (const p of unique) console.log(`  - ${p}`);
    process.exit(1);
  }
})().catch((e) => {
  console.error(`beklenmeyen hata: ${e.message}`);
  process.exit(1);
});
