// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Assurance Center interaction smoke test (Turkish UI): forms, modes and actions run against a real control plane.
 *
 *   A. Accounts: create (temporary password mode), search, disable/enable, delete
 *   B. Notification channels: create SMTP and syslog -> Test (reaches the local listeners) -> delete
 *   C. Rules: backtest mode; create a custom rule -> delete
 *   D. Sensitive data catalog: save a manual label -> remove
 *   E. Immutable archive and self-audit: "Verify now"
 *   F. LDAP: the UI does not crash even if the connection test fails
 *   G. Sensitive data scan: add a server manually -> credential (the typed value is generated and single-use) -> connection test error hint -> save and scan ->
 *      failed state -> delete; rule tester. If QS_SCAN_FIXTURE (output of tools/scanfixture) is given, a successful scan against a real temporary PostgreSQL,
 *   H. Sensitive data discovery from logs: "Analyze now" -> the run appears in the analysis history (ok/no change) -> save settings; findings show no raw values.
 * Creates and deletes test environment data (append-only records - verification runs, self-audit - remain). The password is never typed into the UI; the session is set up with an API token.
 *
 * Usage: QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/assurance-actions-smoke.cjs
 */
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const dgram = require('node:dgram');
const net = require('node:net');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses its own self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const tag = crypto.randomBytes(3).toString('hex');

// ---- local SMTP and syslog listeners (the channel tests reach these) ----
const mails = [];
const sysl = [];
function startSinks() {
  const udp = dgram.createSocket('udp4');
  udp.on('message', (m) => sysl.push(m.toString()));
  const smtp = net.createServer((sock) => {
    sock.write('220 sink ESMTP\r\n');
    let data = false;
    let buf = '';
    sock.on('data', (chunk) => {
      for (const line of chunk.toString().split('\r\n')) {
        if (!line && !data) continue;
        if (data) {
          if (line === '.') {
            mails.push(buf);
            buf = '';
            data = false;
            sock.write('250 queued\r\n');
          } else buf += line + '\n';
          continue;
        }
        const up = line.toUpperCase();
        if (up === 'DATA') {
          data = true;
          sock.write('354 go\r\n');
        } else if (up === 'QUIT') {
          sock.write('221 bye\r\n');
          sock.end();
        } else sock.write('250 ok\r\n');
      }
    });
  });
  return new Promise((resolve) => {
    udp.bind(0, '127.0.0.1', () => smtp.listen(0, '127.0.0.1', () => resolve({ udpPort: udp.address().port, smtpPort: smtp.address().port, close: () => { udp.close(); smtp.close(); } })));
  });
}

async function loginToken() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: process.env.QS_SMOKE_USER, password: process.env.QS_SMOKE_PASSWORD }) });
  assert.equal(res.status, 200, `API girişi başarısız: ${res.status}`);
  return res.headers.getSetCookie().map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
}

const x = (s) => `xpath/${s}`;
const lit = (s) => (s.includes('"') ? `'${s}'` : `"${s}"`);
const btnX = (text) => x(`.//button[contains(normalize-space(.), ${lit(text)})]`);
const fieldX = (label, tagName = 'input') => x(`.//label[.//span[contains(normalize-space(.), ${lit(label)})]]//${tagName}`);
// Field/button inside the open dialog (role=dialog): same-labelled fields can also be on the page (e.g. the SMTP card on the Notifications tab).
const dlgFieldX = (label, tagName = 'input') => x(`.//div[@role="dialog"]//label[.//span[contains(normalize-space(.), ${lit(label)})]]//${tagName}`);
const dlgBtnX = (text) => x(`.//div[@role="dialog"]//button[contains(normalize-space(.), ${lit(text)})]`);

(async () => {
  assert.ok(process.env.QS_SMOKE_USER && process.env.QS_SMOKE_PASSWORD, 'QS_SMOKE_USER ve QS_SMOKE_PASSWORD gerekli');
  const sinks = await startSinks();
  const cookies = await loginToken();
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const problems = [];
  let secret = ''; // single-use password typed into the UI in section G; must not appear in any scan API response
  let page;
  const step = (m) => console.log(`• ${m}`);
  const text = () => page.evaluate(() => document.body.innerText || '');
  const waitText = async (needle, ms = 30000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if ((await text().catch(() => '')).includes(needle)) return;
      await sleep(200);
    }
    const full = (await text()).replace(/\n+/g, ' | ');
    throw new Error(`"${needle}" metni görünmedi; sayfanın sonu: …${full.slice(-700)}`);
  };
  const waitGone = async (needle, ms = 20000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (!(await text().catch(() => needle)).includes(needle)) return;
      await sleep(200);
    }
    throw new Error(`"${needle}" metni kaybolmadı`);
  };
  const click = async (selector, ms = 20000) => {
    const el = await page.waitForSelector(selector, { timeout: ms, polling: 200 });
    // Scroll the element to the middle of the screen: the toast stack in the top corner can cover buttons near the edge.
    await el.evaluate((n) => n.scrollIntoView({ block: 'center', inline: 'center' }));
    if (process.env.QS_DEBUG) {
      const hit = await el.evaluate((n) => { const r = n.getBoundingClientRect(); const t = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2); return { rect: [Math.round(r.x), Math.round(r.y)], hit: t && ((t.closest('button') || t).getAttribute('title') || (t.closest('button') || t).textContent.trim().slice(0, 30)) }; });
      console.log('  [click]', selector.slice(0, 90), JSON.stringify(hit));
    }
    await el.click();
  };
  // Set values on React controlled fields via the native setter + input event (keyboard deletion is unreliable in number fields).
  const type = async (selector, value) => {
    const el = await page.waitForSelector(selector, { timeout: 20000, polling: 200 });
    await el.focus();
    await el.evaluate((node, v) => {
      const proto = node.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(node, v);
      node.dispatchEvent(new Event('input', { bubbles: true }));
    }, value);
  };
  const select = async (selector, value) => {
    const el = await page.waitForSelector(selector, { timeout: 20000, polling: 200 });
    await el.select(value);
  };
  // Text of a table row (the same text can also appear in options, so the state is read only from the row).
  const rowText = (needle) => page.evaluate((n) => (Array.from(document.querySelectorAll('tr')).find((tr) => tr.innerText.includes(n)) || {}).innerText || '', needle);
  const waitRow = async (needle, pred, ms = 20000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      const t = await rowText(needle).catch(() => '');
      if (pred(t)) return t;
      await sleep(200);
    }
    throw new Error(`"${needle}" satırı beklenen duruma gelmedi: ${await rowText(needle)}`);
  };
  // In-app confirm dialog (instead of the browser's own confirm): press the "Confirm"/action button and wait until the dialog closes.
  const confirmOk = async () => {
    await click('[data-testid="confirm-ok"]');
    await page.waitForFunction(() => !document.querySelector('[data-testid="confirm-ok"]'), { timeout: 10000, polling: 100 });
  };
  const go = async (path) => {
    await page.goto(`${UI}${path}`, { waitUntil: 'networkidle2', timeout: 120000 });
    await page.waitForFunction(() => !document.querySelector('.animate-spin'), { timeout: 60000, polling: 200 }).catch(() => undefined);
  };

  try {
    page = await browser.newPage();
    await page.setViewport({ width: 1440, height: 1000 });
    await page.evaluateOnNewDocument(() => localStorage.setItem('qubesight-locale', 'tr'));
    for (const c of cookies) await page.setCookie({ ...c, url: UI });
    page.on('dialog', (d) => {
      if (process.env.QS_DEBUG) console.log('  [dialog]', d.message());
      d.accept().catch(() => undefined);
    });
    if (process.env.QS_DEBUG) page.on('request', (q) => { if (q.method() !== 'GET') console.log('  [req]', q.method(), q.url().replace(UI, '')); });
    page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
    page.on('console', (m) => {
      if (m.type() === 'error' && !/favicon/.test(m.text())) problems.push(`konsol: ${m.text().slice(0, 160)}`);
    });
    page.on('response', async (r) => {
      if (secret && r.url().includes('/assurance/sensitive/scan')) {
        try {
          if ((await r.text()).includes(secret)) problems.push(`parola API yanıtında göründü: ${r.url().replace(UI, '')}`);
        } catch {
          /* redirected/aborted request */
        }
      }
      const u = r.url();
      // Expected rejected calls (e.g. the LDAP test that shows an error) are verified separately; only unexpected 5xx/4xx are counted here.
      if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me') && !u.includes('/ldap/test')) problems.push(`HTTP ${r.status()} ${r.request().method()} ${u.replace(UI, '')}`);
    });

    // ---- A. Accounts ----
    const uname = `zz-ui-${tag}`;
    step('A1 hesap oluştur → geçici parola kipi');
    await go('/assurance/identity?tab=users');
    await click(btnX('Yeni hesap'));
    await type(fieldX('Kullanıcı adı'), uname);
    await type(fieldX('Görünen ad'), 'UI duman testi');
    await click(btnX('Kaydet'));
    await waitText(`Geçici parola: ${uname}`);
    const pw = await page.$eval('pre', (e) => e.textContent.trim());
    assert.ok(pw.length >= 12, 'geçici parola gösterilmeli');
    await click(btnX('Kapat'));
    step('A2 ara ve devre dışı bırak / etkinleştir');
    await type('input[placeholder="Ara"]', uname);
    await waitRow(uname, (t) => t.includes('UI duman testi'));
    await click(x(`.//tr[contains(., ${lit(uname)})]//button[@title="Devre dışı bırak"]`));
    await confirmOk();
    await waitRow(uname, (t) => t.includes('Devre dışı'));
    await click(x(`.//tr[contains(., ${lit(uname)})]//button[@title="Etkinleştir"]`));
    await waitRow(uname, (t) => t.includes('Etkin') && !t.includes('Devre dışı'));
    step('A3 sil');
    await click(x(`.//tr[contains(., ${lit(uname)})]//button[@title="Sil"]`));
    await confirmOk();
    await waitGone('UI duman testi');

    // ---- B. Notification channels ----
    step('B1 SMTP kanalı oluştur → test → mail ulaştı');
    // Channels are table rows; Test and Delete live in the row's "..." menu (RowActions, items row-action-<id>).
    const rowAction = async (name, id) => {
      await click(x(`.//div[@data-testid="channels-table"]//tr[contains(., ${lit(name)})]//button[@data-testid="channel-row-actions-menu"]`));
      await click(`[data-testid="row-action-${id}"]`);
    };
    await go('/settings?tab=notify&sub=channels');
    await click(btnX('Yeni kanal'));
    await type(dlgFieldX('Ad'), `zz-ui-smtp-${tag}`);
    await type(dlgFieldX('SMTP sunucusu'), '127.0.0.1');
    await type(dlgFieldX('Port'), String(sinks.smtpPort));
    await type(dlgFieldX('Gönderen'), 'QubeSight <qs@example.com>');
    await type(dlgFieldX('Alıcılar'), 'sec@example.com');
    await click(dlgBtnX('Kaydet'));
    await waitText(`zz-ui-smtp-${tag}`);
    await rowAction(`zz-ui-smtp-${tag}`, 'test');
    await waitText('Sınama bildirimi gönderildi');
    for (let i = 0; i < 50 && mails.length === 0; i++) await sleep(200);
    assert.ok(mails.length >= 1 && mails.join('\n').includes('Subject:'), 'SMTP dinleyicisine e-posta ulaşmalı');
    step('B2 syslog kanalı oluştur → test → datagram ulaştı');
    await click(btnX('Yeni kanal'));
    await type(dlgFieldX('Ad'), `zz-ui-syslog-${tag}`);
    await select(x('.//div[@role="dialog"]//label[.//span[contains(., "Tür")]]//select'), 'syslog');
    await type(dlgFieldX('Adres'), `127.0.0.1:${sinks.udpPort}`);
    await click(dlgBtnX('Kaydet'));
    await waitText(`zz-ui-syslog-${tag}`);
    await rowAction(`zz-ui-syslog-${tag}`, 'test');
    for (let i = 0; i < 50 && sysl.length === 0; i++) await sleep(200);
    assert.ok(sysl.length >= 1 && sysl[0].includes('qubesight'), 'syslog dinleyicisine mesaj ulaşmalı');
    step('B3 kanalları sil');
    for (const n of [`zz-ui-smtp-${tag}`, `zz-ui-syslog-${tag}`]) {
      await rowAction(n, 'delete');
      await confirmOk();
      // The channel row must disappear from the channel table.
      await page.waitForFunction((name) => ![...document.querySelectorAll('[data-testid="channels-table"] tr')].some((tr) => tr.innerText.includes(name)), { timeout: 20000, polling: 200 }, n);
    }

    // ---- C. Rules ----
    step('C1 geriye dönük deneme kipi');
    await go('/assurance/alerts?tab=rules');
    await click(x('(.//button[@title="Geriye dönük dene"])[1]'));
    await waitText('Geriye dönük deneme:');
    await waitText(' ms)', 90000); // result row: "N matches (X ms)"
    await click(btnX('Kapat'));
    await sleep(500);
    assert.equal((await text()).includes('Geriye dönük deneme:'), false, 'kapatılan geriye dönük deneme penceresi yeniden açılmamalı');
    // Close vs response race: a dialog closed while waiting for the response must not open later.
    await click(x('(.//button[@title="Geriye dönük dene"])[2]'));
    await waitText('Geriye dönük deneme:');
    await click(btnX('Kapat'));
    await sleep(4000);
    assert.equal((await text()).includes('Geriye dönük deneme:'), false, 'yanıt beklenirken kapatılan pencere sonradan yeniden açılmamalı');
    step('C2 özel kural oluştur → sil');
    await click(btnX('Yeni kural'));
    await type(fieldX('Ad'), `zz-ui-kural-${tag}`);
    await click(btnX('Kaydet'));
    await waitText('Kural kaydedildi');
    await sleep(1500); // let the list reload and settle (clicking while rows shift can hit another button)
    await click(x(`.//tr[contains(., ${lit(`zz-ui-kural-${tag}`)})]//button[@title="Sil"]`));
    await confirmOk();
    await waitGone(`zz-ui-kural-${tag}`);

    // ---- D. Sensitive data catalog ----
    step('D1 katalog: elle etiket kaydet → kaldır');
    await go('/assurance/sensitive?tab=catalog');
    await page.waitForSelector('tbody tr', { timeout: 60000, polling: 200 });
    const firstObj = (await page.$eval('tbody tr td', (e) => e.innerText)).trim();
    await click('tbody tr');
    await waitText('Neye göre hassas?');
    await click(btnX('Etiketi kaydet'));
    await waitText('Etiket kaydedildi');
    await waitRow(firstObj, (t) => t.toLowerCase().includes('elle'), 30000); // let the list reload so the source becomes "manual"
    await click(x(`.//tr[contains(., ${lit(firstObj)})]`));
    await click(btnX('Elle etiketi kaldır'));
    await waitText('Elle etiket kaldırıldı');

    // ---- E. Immutable archive and self-audit ----
    step('E1 değiştirilemez arşiv: şimdi doğrula (soğuk katman kapalıysa boş durum görünür)');
    await go('/assurance/audit?tab=archive');
    const coldOff = await waitText('Değiştirilemez arşiv kapalı', 15000).then(() => true, () => false);
    if (!coldOff) {
      await click(btnX('Şimdi doğrula'));
      await waitText('Doğrulama tamam', 600000).catch(async () => waitText('Doğrulama bitti', 5000));
    }
    step('E2 self-audit zinciri: şimdi doğrula');
    await go('/assurance/audit?tab=events');
    await click('[data-testid=audit-chain-verify]');
    await waitText('Zincir sağlam', 90000);

    // ---- F. LDAP ----
    step('F1 LDAP bağlantı testi hata gösterir, arayüz çökmez');
    await go('/assurance/identity?tab=directory&src=ldap');
    await click(btnX('Bağlantıyı test et'));
    await waitText('Test sonucu', 60000);


    // ---- G. Sensitive data scan ----
    step('G1 tarama: elle sunucu ekle → kimlik bilgisi → bağlantı sınama hata ipucu gösterir');
    await go('/assurance/sensitive?tab=sources');
    const tname = `zz-ui-tarama-${tag}`;
    await click(btnX('Veri kaynağı ekle'));
    await type(fieldX('Veritabanı adresi (sunucu adı veya IP)'), '127.0.0.1');
    await type(fieldX('Bağlantı noktası'), '1'); // closed port: the connection is refused
    await type(fieldX('Ad'), tname);
    await click(btnX('Kaydet'));
    await waitText('Kimlik bilgisi gir'); // the data source dialog opens with the credential form
    secret = `Pw-${crypto.randomBytes(6).toString('hex')}`;
    await type('input[name="scan-user"]', 'zz_scan');
    await type('input[name="scan-pass"]', secret);
    await click(btnX('Bağlantıyı sına'));
    await waitText('Bağlantı kurulamadı');
    await waitText('Sunucuya ulaşılamıyor'); // routing hint for a network error
    assert.equal((await text()).includes(secret), false, 'parola ekranda görünmemeli');
    step('G2 kaydet ve tara → tarama başarısız olur, durum ve hata görünür; parola gösterilmez');
    await click(btnX('Kaydet ve tara'));
    await waitText('Kimlik bilgisi kaydedildi');
    await waitText('Son tarama başarısız', 90000);
    await waitText('Kayıtlı tarama hesabı: zz_scan');
    assert.equal((await text()).includes(secret), false, 'kayıtlı parola hiçbir yerde gösterilmemeli');
    step('G3 veri kaynağını sil');
    await click(btnX('Veri kaynağını sil'));
    await confirmOk();
    await waitText('Veri kaynağı silindi');
    await waitGone(tname);
    secret = '';

    step('G4 kural sınayıcı: regex kuralı kaydetmeden örnek değerlerle denenir');
    await go('/assurance/sensitive?tab=rules');
    await click(btnX('Yeni kural'));
    await type(fieldX('Ad'), `zz-ui-regex-${tag}`);
    await select(x('.//label[.//span[normalize-space(.)="Hedef"]]//select'), 'value');
    await type(fieldX('Düzenli ifade (regex)'), '^ZZ\\d{4}$');
    await type(fieldX('Örnek değerler', 'textarea'), 'ZZ1234\nZZ9999\nabc\nZZ12');
    await click(btnX('Dene'));
    await waitText('değer eşleşti');
    const probeText = await text();
    assert.ok(probeText.includes('✓ ZZ1234') && probeText.includes('✗ abc') && /2\s*\/\s*4 değer eşleşti/.test(probeText), 'sınayıcı 2/4 değeri eşleşmiş göstermeli');
    assert.ok(probeText.includes('işaretlenir') || probeText.includes('işaretlenmez'), 'sınayıcı kolonun işaretlenip işaretlenmeyeceğini söylemeli');
    await type(fieldX('Örnek değerler', 'textarea'), '');
    await type(fieldX('Düzenli ifade (regex)'), '([');
    await type(fieldX('Örnek değerler', 'textarea'), 'x');
    await click(btnX('Dene'));
    await waitText('düzenli ifade geçersiz'); // an invalid expression shows as an error in the tester (the UI does not crash)
    await click(btnX('Vazgeç'));

    if (process.env.QS_SCAN_FIXTURE) {
      const fx = JSON.parse(fs.readFileSync(process.env.QS_SCAN_FIXTURE, 'utf8'));
      const fname = `zz-ui-fixture-${tag}`;
      step('G5 gerçek geçici PostgreSQL: ekle → kimlik bilgisi → tara → bulgular ve katalog');
      await go('/assurance/sensitive?tab=sources');
      await click(btnX('Veri kaynağı ekle'));
      await type(fieldX('Veritabanı adresi (sunucu adı veya IP)'), fx.host);
      await type(fieldX('Bağlantı noktası'), String(fx.port));
      await type(fieldX('Ad'), fname);
      await click(btnX('Kaydet'));
      await waitText('Kimlik bilgisi gir');
      secret = fx.password;
      await type('input[name="scan-user"]', fx.username);
      await type('input[name="scan-pass"]', fx.password);
      await click(btnX('Bağlantıyı sına'));
      await waitText('Bağlantı başarılı');
      await click(btnX('Kaydet ve tara'));
      await waitText('Kimlik bilgisi kaydedildi');
      await waitText('Tarandı', 180000);
      await click(btnX('Kapat'));
      await waitRow(fname, (t) => t.includes('Tarandı'), 60000);
      await type('input[placeholder="tablo / kolon / veritabanı"]', fx.database);
      await waitRow('card_no', (t) => t.includes('Değer: ödeme kartı numarası (Luhn)'), 60000);
      const body = await text();
      assert.ok(/%100 \(30\/30\)/.test(body) && body.includes('NNNNNNNNNNNNNNNN'), 'bulgu oranı ve maskelenmiş şekil görünmeli');
      assert.equal(body.includes('4111111111111111'), false, 'ham kart numarası hiçbir yerde görünmemeli');
      step('G6 katalog: taranan tablo "tarama" kaynağıyla listelenir');
      await go('/assurance/sensitive?tab=catalog');
      await type('input[type="search"], input[placeholder]', fx.database);
      await waitRow(`${fx.database}.customers`, (t) => /tarama/i.test(t) && t.includes('PCI'), 60000);
      step('G7 fixture veri kaynağını sil');
      await go('/assurance/sensitive?tab=sources');
      await click(x(`.//tr[contains(., ${lit(fname)})]`));
      await click(btnX('Veri kaynağını sil'));
      await confirmOk();
      await waitText('Veri kaynağı silindi');
      await waitGone(fname);
      secret = '';
    }

    // ---- H. Sensitive data discovery from logs ----
    step('H1 log keşfi: şimdi analiz et → analiz geçmişinde yeni koşu görünür ve biter');
    await go('/assurance/sensitive?tab=discovery&sec=log');
    await waitText('Analiz geçmişi');
    const topRow = () => page.evaluate(() => (document.querySelector('[data-testid=discovery-log] tbody tr') || {}).innerText || '');
    const before = await topRow();
    await click(btnX('Şimdi analiz et'));
    await waitText('Log analizi başlatıldı');
    await page.waitForFunction(
      (b) => {
        const t = (document.querySelector('[data-testid=discovery-log] tbody tr') || {}).innerText || '';
        return t !== b && /(tamam|değişiklik yok|kısmi|başarısız)/.test(t) && !/sürüyor/.test(t);
      },
      { timeout: 240000, polling: 500 },
      before,
    );
    const newest = await topRow();
    assert.equal(/başarısız/.test(newest), false, `log analizi başarısız olmamalı: ${newest}`);
    assert.equal(/\b\d{11}\b/.test(await text()), false, 'ham 11 haneli değer (T.C. kimlik) görünmemeli');
    step('H2 log keşfi: ayarları kaydet → yeniden açılınca görünür');
    const readFreq = () => page.evaluate(() => {
      const l = Array.from(document.querySelectorAll('label')).find((n) => n.textContent.includes('Analiz sıklığı (saat)')); // innerText appears upper-cased
      return l && l.querySelector('input') ? l.querySelector('input').value : '';
    });
    await click(btnX('Ayarlar'));
    await waitText('Zamanlanmış otomatik analiz');
    const originalFreq = await readFreq() || '6'; // the environment's original setting: restored at the end of the test
    await type(fieldX('Analiz sıklığı (saat)'), '12');
    await click(btnX('Kaydet'));
    await waitText('Log keşfi ayarları kaydedildi');
    await waitGone('Zamanlanmış otomatik analiz'); // the dialog closes when the save request finishes (the toast may be left over from a previous save)
    await click(btnX('Ayarlar'));
    await waitText('Zamanlanmış otomatik analiz');
    assert.equal(await readFreq(), '12', 'kaydedilen sıklık yeniden açılınca görünmeli');
    // Leave no trace in the environment: go back to the original frequency (do not let the script end before the request finishes) and verify by reopening that it persisted.
    await type(fieldX('Analiz sıklığı (saat)'), originalFreq);
    await click(btnX('Kaydet'));
    await waitGone('Zamanlanmış otomatik analiz');
    await click(btnX('Ayarlar'));
    await waitText('Zamanlanmış otomatik analiz');
    assert.equal(await readFreq(), originalFreq, 'özgün sıklık geri yüklenmeli');
    await click(btnX('Vazgeç'));

    assert.deepEqual(problems, [], `beklenmeyen sorunlar:\n- ${problems.join('\n- ')}`);
    console.log('TAMAM: formlar ve eylemler çalışıyor.');
  } catch (e) {
    console.error('BAŞARISIZ:', e.message || e);
    if (process.env.QS_FAIL_SHOT && page) await page.screenshot({ path: process.env.QS_FAIL_SHOT }).catch(() => undefined);
    if (problems.length) console.error('Sorunlar:\n- ' + problems.join('\n- '));
    process.exitCode = 1;
  } finally {
    await browser.close();
    sinks.close();
  }
})();
