// Install wizard UI: end to end in a real browser (headless Chromium). A fake docker is used; real Docker is not touched.
// node --test scripts/installer/test/browser.test.mjs        (screenshots: QS_SHOTS=directory)
// Browser: ui/node_modules/puppeteer-core + local Chrome/Brave/Chromium (ui/scripts/browser-path.cjs).

import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
import { after, before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { REPO, freePorts, makeSandbox, startWizard, validOptions } from './helpers.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const UI = path.resolve(HERE, '..', '..', '..', 'ui');
const require = createRequire(path.join(UI, 'package.json'));
let puppeteer;
let browserPath;
try {
  puppeteer = require('puppeteer-core');
  browserPath = require('./scripts/browser-path.cjs').resolveBrowserPath();
} catch (e) {
  puppeteer = null;
  console.log(`# tarayıcı testi atlandı: ${e.message}`);
  // A silent skip lowers the count (329 -> 311, 2.0.140): under CI and QS_REQUIRE_BROWSER=1 fail with an ERROR instead of skipping.
  if (process.env.QS_REQUIRE_BROWSER === '1' || process.env.CI) {
    throw new Error(`tarayıcı testleri zorunlu ama çalıştırılamıyor (ui/node_modules + Chrome gerekir): ${e.message}`);
  }
}
const SHOTS = process.env.QS_SHOTS || path.join(os.tmpdir(), 'qs-installer-shots');
fs.mkdirSync(SHOTS, { recursive: true });

const skip = !puppeteer;
let browser;
const cleanup = [];

before(async () => {
  if (skip) return;
  browser = await puppeteer.launch({ executablePath: browserPath, headless: 'new', acceptInsecureCerts: true, args: ['--no-sandbox', '--disable-dev-shm-usage'] });
});
after(async () => {
  if (browser) await browser.close();
  for (const fn of cleanup.splice(0)) {
    try { fn(); } catch { /* kapalı */ }
  }
});

/** mode: ilk adımda (kurulum türü) seçilecek tür ('new' | 'recover'); null ise o adımda kalınır. */
async function openWizard(envExtra = {}, { lang = 'tr', viewport = { width: 1100, height: 900 }, dark = false, wizardArgs = [], mode = 'new' } = {}) {
  const sandbox = await makeSandbox(envExtra);
  const wizard = await startWizard(sandbox, wizardArgs);
  cleanup.push(() => wizard.stop(), () => sandbox.cleanup());
  const page = await browser.newPage();
  await page.setViewport(viewport);
  await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: dark ? 'dark' : 'light' }]);
  await page.evaluateOnNewDocument((l) => { try { localStorage.setItem('qs-installer-lang', l); } catch { /* yok */ } }, lang);
  const problems = [];
  page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message).split('\n')[0]}`));
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`konsol: ${m.text().slice(0, 160)}`); });
  page.on('dialog', (d) => d.accept());
  await page.goto(`${wizard.base}/#t=${wizard.token}`, { waitUntil: 'domcontentloaded' });
  if (mode) {
    await page.waitForSelector(`[data-testid="install-mode-${mode}"]`);
    await page.click(`[data-testid="install-mode-${mode}"]`);
    await page.waitForFunction((m) => document.querySelector(`[data-testid="install-mode-${m}"]`).checked, {}, mode);
    await page.click('[data-testid="next"]');
    await page.waitForFunction(() => { const li = document.querySelector('.stepper li.current'); return li && li.dataset.step === 'check'; });
  }
  return { sandbox, wizard, page, problems };
}

const sel = (id) => `[data-testid="${id}"]`;
const text = (page, selector) => page.$eval(selector, (el) => el.textContent.trim());
const shot = (page, name) => page.screenshot({ path: path.join(SHOTS, `${name}.png`), fullPage: true });
const waitText = (page, selector, re, timeout = 20000) => page.waitForFunction((s, src) => { const el = document.querySelector(s); return el && new RegExp(src).test(el.textContent); }, { timeout }, selector, re.source);
async function setInput(page, selector, value) {
  await page.$eval(selector, (el, v) => {
    const proto = el.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
    el.dispatchEvent(new Event(el.tagName === 'SELECT' ? 'change' : 'input', { bubbles: true }));
  }, String(value));
}
const stageState = (page, id) => page.$eval(`[data-stage="${id}"]`, (el) => el.dataset.state).catch(() => null);
const clickNext = (page) => page.click(sel('next'));
const stepIs = async (page, id) => {
  await page.waitForFunction((i) => { const li = document.querySelector('.stepper li.current'); return li && li.dataset.step === i; }, { timeout: 20000 }, id);
  // There must be no leaked "null", "undefined", "NaN" or "[object Object]" text in any step.
  assert.doesNotMatch(await page.evaluate(() => document.body.innerText), /\b(null|undefined|NaN)\b|\[object/, `${id} adımında sızmış değer metni var`);
};

/** Sistem → … → Özet adımına kadar varsayılanlarla ilerler. */
async function walkToReview(page, { customPassword = null, tps = null, uiPort = null, installerPort = null } = {}) {
  await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`);
  await page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; });
  await clickNext(page);
  await stepIs(page, 'admin');
  if (customPassword) {
    await page.click(sel('mode-custom'));
    await setInput(page, sel('admin-password'), customPassword);
    await setInput(page, sel('admin-confirm'), customPassword);
  }
  await clickNext(page);
  await stepIs(page, 'network');
  if (uiPort) await setInput(page, sel('port-ui'), uiPort);
  await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 6, { timeout: 20000 });
  await clickNext(page);
  await stepIs(page, 'components');
  await clickNext(page);
  await stepIs(page, 'storage');
  await clickNext(page);
  await stepIs(page, 'capacity');
  if (tps) {
    await setInput(page, sel('tps'), tps);
    await page.waitForSelector(sel('sizing-table'), { timeout: 20000 });
  }
  await clickNext(page);
  await stepIs(page, 'review');
}

describe('kurulum sihirbazı (tarayıcı)', { skip }, () => {
  it('jeton adres çubuğundan temizlenir; sistem kontrolü Docker\'ı gösterir; dil değiştirilebilir', async () => {
    const { page, problems } = await openWizard();
    await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`);
    assert.equal(await page.evaluate(() => location.hash), '', 'jeton adres çubuğunda kalmamalı');
    assert.match(await text(page, 'h1'), /QubeSight Kurulum Sihirbazı/);
    assert.match(await text(page, `[data-check="docker"]`), /Docker çalışıyor/);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false);
    await shot(page, '01-check-tr');
    await page.click(sel('lang-toggle'));
    assert.match(await text(page, 'h1'), /QubeSight Setup Wizard/);
    assert.match(await text(page, `[data-check="docker"]`), /Docker is running/);
    await shot(page, '01-check-en');
    await page.click(sel('lang-toggle'));
    assert.match(await text(page, `[data-check="docker"]`), /Docker çalışıyor/);
    assert.deepEqual(problems, []);
  });

  it('Docker yoksa kurulum engellenir ve çözüm yolu gösterilir', async () => {
    const { page } = await openWizard({ FAKE_DOCKER_FAIL: 'info' }, { wizardArgs: ['--skip-engine-check'] });
    await page.waitForSelector(`${sel('check-list')} [data-check="docker"][data-status="fail"]`);
    assert.match(await text(page, '[data-check="docker"]'), /Docker çalışmıyor/);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true);
    await shot(page, '02-docker-missing');
    await page.click(sel('recheck'));
    await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`);
  });

  it('yönetici adımı: geçersiz ad ve zayıf parola ilerlemeyi engeller; kurallar canlı işaretlenir', async () => {
    const { page } = await openWizard();
    await page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; });
    await clickNext(page);
    await stepIs(page, 'admin');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false, 'üretilen parola kipinde varsayılan kullanıcıyla ilerlenebilir');
    await setInput(page, sel('admin-user'), 'a b');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true);
    await setInput(page, sel('admin-user'), 'opsadmin');
    await page.click(sel('mode-custom'));
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true);
    await setInput(page, sel('admin-password'), 'kisa');
    await setInput(page, sel('admin-confirm'), 'kisa');
    assert.equal(await page.$$eval(`${sel('password-rules')} li.met`, (l) => l.length), 2, 'kısa parola: yalnızca "yasak karakter yok" ve "eşleşme" sağlanır');
    await setInput(page, sel('admin-password'), 'Gizli Parola 2026!');
    await setInput(page, sel('admin-confirm'), 'Gizli Parola 2026!');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'boşluk yasak');
    await setInput(page, sel('admin-password'), 'Gizli-Parola-2026!');
    await setInput(page, sel('admin-confirm'), 'Gizli-Parola-2026!');
    assert.equal(await page.$$eval(`${sel('password-rules')} li.met`, (l) => l.length), 4);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false);
    await shot(page, '03-admin-custom');
  });

  it('ağ adımı: dolu port işaretlenir, boş port önerilir ve önerilen kullanılınca ilerlenebilir; sihirbaz portu devralınacak olarak görünür', async () => {
    const { page, wizard } = await openWizard();
    await page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; });
    await clickNext(page);
    await stepIs(page, 'admin');
    await clickNext(page);
    await stepIs(page, 'network');
    const busy = net.createServer();
    await new Promise((r) => busy.listen(0, '0.0.0.0', r));
    cleanup.push(() => busy.close());
    const busyPort = busy.address().port;
    await page.waitForFunction(() => document.querySelectorAll('.port .badge.free').length >= 5, { timeout: 20000 });
    await page.click('details.adv > summary');
    await setInput(page, sel('port-syslog'), busyPort);
    await page.waitForFunction(() => document.querySelector('[data-testid="port-status-syslog"] .badge.busy'), { timeout: 20000 });
    await page.waitForFunction(() => document.querySelector('[data-testid="port-status-syslog"] button'), { timeout: 20000 });
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'dolu port ilerlemeyi engellemeli');
    await shot(page, '04-network-busy');
    await page.click(`${sel('port-status-syslog')} button`);
    await page.waitForFunction(() => document.querySelector('[data-testid="port-status-syslog"] .badge.free'), { timeout: 20000 });
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false);
    // the same port in two fields: blocked
    await setInput(page, sel('port-api'), await page.$eval(sel('port-kafka'), (i) => i.value));
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'yinelenen port engellenmeli');
    await setInput(page, sel('port-api'), 8085 + 20000);
    // if the wizard's own port is chosen as the UI port a "will be taken over" note appears
    await setInput(page, sel('port-ui'), wizard.port);
    await page.waitForFunction(() => document.querySelector('[data-testid="port-status-ui"] .badge.handover'), { timeout: 20000 });
    assert.equal(await page.$eval(sel('handover-note'), (e) => e.hidden), false);
    await shot(page, '04-network-handover');
  });

  it('yük adımı: TPS girilince ortam önerisi ve bu makineye göre karar gelir; boş bırakılınca atlanır', async () => {
    const { page } = await openWizard();
    await walkToReview(page, { tps: 5000 });
    assert.match(await text(page, sel('summary')), /5000 olay\/sn/);
    await page.click(sel('back'));
    await stepIs(page, 'capacity');
    assert.match(await text(page, sel('sizing-table')), /worker[\s\S]*Vector[\s\S]*Redpanda[\s\S]*ClickHouse/);
    const verdict = await page.$eval(sel('sizing-verdict'), (e) => e.dataset.verdict);
    assert.ok(['ok', 'tight', 'low'].includes(verdict));
    await shot(page, '05-capacity');
    await setInput(page, sel('tps'), '');
    assert.match(await text(page, sel('next')), /atla/i);
  });

  it('veri saklama adımı: varsayılan yerel MinIO; harici depo alanları doğrulanır; kilit uyarısı süreyi gösterir; seçim kuruluma gider', async () => {
    const { page, problems, sandbox } = await openWizard();
    await walkToReview(page);
    assert.match(await text(page, sel('summary')), /sıcak: disk %85 dolana kadar · soğuk: 5 yıl kilitli, yerel MinIO, bucket qubesight-worm/);
    await page.click(sel('back'));
    await stepIs(page, 'capacity');
    await page.click(sel('back'));
    await stepIs(page, 'storage');
    const hidden = (id) => page.$eval(sel(id), (e) => e.closest('[hidden]') !== null);
    assert.equal(await page.$eval(sel('cold-mode-local'), (e) => e.checked), true);
    assert.equal(await hidden('cold-external'), true);
    assert.equal(await hidden('cold-local-note'), false);
    // The default hot limit is disk fullness (85%); when the day limit is chosen the day field opens.
    assert.equal(await page.$eval(sel('hot-mode-disk'), (e) => e.checked), true);
    await page.click(sel('hot-mode-days'));
    await setInput(page, sel('cold-hotDays'), '6');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'sıcak gün 7\'den az olamaz');
    await setInput(page, sel('cold-hotDays'), '45');
    await page.click(sel('cold-mode-external'));
    assert.equal(await hidden('cold-external'), false);
    assert.equal(await hidden('cold-local-note'), true);
    await setInput(page, sel('cold-coldYears'), '7');
    assert.match(await text(page, sel('cold-lock-warning')), /7 yıl/);
    await setInput(page, sel('cold-endpoint'), 'qubesight_minio:9000');
    assert.match(await text(page, sel('cold-error-endpoint')), /alt çizgi/);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true);
    await setInput(page, sel('cold-endpoint'), 'https://10.9.9.9:9100');
    await setInput(page, sel('cold-accessKey'), 'qs-writer');
    await setInput(page, sel('cold-secretKey'), 'Harici-Gizli-0123');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false);
    await shot(page, '05b-storage-external');
    await clickNext(page);
    await stepIs(page, 'capacity');
    await clickNext(page);
    await stepIs(page, 'review');
    assert.match(await text(page, sel('summary')), /sıcak: son 45 gün · soğuk: 7 yıl kilitli, harici depo 10\.9\.9\.9:9100/);
    assert.ok(!(await page.evaluate(() => sessionStorage.getItem('qs-installer-form'))).includes('Harici-Gizli'), 'gizli anahtar tarayıcıda saklanmamalı');
    await page.click(sel('start-install'));
    await stepIs(page, 'done');
    const env = sandbox.readEnv();
    assert.match(env, /^QUBESIGHT_COLD_MODE=external$/m);
    assert.match(env, /^QUBESIGHT_COLD_S3_ENDPOINT=10\.9\.9\.9:9100$/m);
    assert.match(env, /^QUBESIGHT_COLD_S3_SECURE=true$/m);
    assert.match(env, /^QUBESIGHT_HOT_DAYS=45$/m);
    assert.deepEqual(problems, []);
  });

  it('tam akış: kurulum aşamaları ilerler, günlük akar, tamamlanınca giriş bilgileri ve adresler gösterilir', async () => {
    const { page, problems, sandbox } = await openWizard({ FAKE_DOCKER_DELAY: '0.15' });
    await walkToReview(page, { customPassword: 'Benim-Parolam-2026!' });
    assert.match(await text(page, sel('summary')), /opsadmin|admin/);
    await shot(page, '06-review');
    await page.click(sel('start-install'));
    await stepIs(page, 'install');
    await page.waitForSelector(sel('stages'));
    await shot(page, '07-installing');
    await stepIs(page, 'done');
    assert.equal(await text(page, sel('admin-user-value')), 'admin');
    assert.equal(await text(page, sel('admin-password-value')).then((s) => /^•+$/.test(s)), true, 'parola önce gizli');
    await page.click(sel('reveal-password'));
    assert.equal(await text(page, sel('admin-password-value')), 'Benim-Parolam-2026!');
    assert.match(await text(page, sel('endpoints')), /syslog|Syslog/i);
    assert.equal(await page.$eval(sel('open-qubesight'), (a) => a.tagName), 'A', 'ön kapı ertelenmedi: doğrudan bağlantı');
    await shot(page, '08-done');
    assert.ok(sandbox.ran('up_gateway'));
    // The wizard's language becomes the product's default language (2.0.108): on a new install --language <wizard language> is given and written to .env.
    const wizLang = await page.evaluate(() => document.documentElement.lang);
    const argv = fs.readFileSync(path.join(sandbox.dir, 'install.log'), 'utf8').split('\n').find((l) => l.includes('install.sh --yes'));
    assert.match(argv, new RegExp(`--language ${wizLang}( |$)`), argv);
    assert.match(sandbox.readEnv(), new RegExp(`^QUBESIGHT_DEFAULT_LANGUAGE=${wizLang}$`, 'm'));
    assert.deepEqual(problems, []);
  });

  it('derleme hatası: hata kartı + ipucu gösterilir; "Yeniden dene" kurulumu tamamlar', async () => {
    const { page } = await openWizard({ FAKE_DOCKER_FAIL_ONCE: 'build' });
    await walkToReview(page);
    await page.click(sel('start-install'));
    await page.waitForSelector(sel('failure'), { timeout: 30000 });
    assert.match(await text(page, sel('failure')), /İmaj derlemesi başarısız|derleme/i);
    assert.equal(await stageState(page, 'build'), 'fail');
    assert.match(await text(page, sel('install-log')), /failed to solve|ERROR/);
    await shot(page, '09-failed');
    await page.click(sel('retry-install'));
    await stepIs(page, 'done');
  });

  it('iptal: onay sonrası kurulum durur ve "yeniden dene" sunulur', async () => {
    const { page, sandbox } = await openWizard({ FAKE_DOCKER_DELAY: '1' });
    await walkToReview(page);
    await page.click(sel('start-install'));
    await page.waitForSelector(sel('cancel-install'), { timeout: 20000 });
    await page.click(sel('cancel-install'));
    await page.waitForSelector(sel('retry-install'), { timeout: 30000 });
    assert.match(await text(page, 'h2'), /durduruldu/i);
    assert.equal(sandbox.ran('up_gateway'), false);
    await shot(page, '10-cancelled');
  });

  it('ön kapıya geçiş: arayüz portu = sihirbaz portu ise sayfa geçişi izler ve ürün açılınca "/" adresine yönlenir', async () => {
    const { page, wizard } = await openWizard();
    await walkToReview(page, { uiPort: wizard.port });
    await page.click(sel('start-install'));
    await stepIs(page, 'done');
    assert.match(await text(page, sel('handover-box')), /portunu bırakır/i);
    await shot(page, '11-done-deferred');
    await page.click(sel('open-qubesight'));
    await page.waitForSelector(sel('handover-switching'), { timeout: 10000 });
    await wizard.waitExit(20000);
    // imitate the product's front door: an HTTPS server on the same port WITHOUT the wizard title. The real front door also imports the wizard's certificate (secrets/tls) and
    // serves the same one; so the page stays on the same origin and the browser warning does not reappear.
    const key = fs.readFileSync(path.join(wizard.ready.repo, 'secrets', 'tls', 'server.key'));
    const product = https.createServer({ key, cert: wizard.certPem }, (req, res) => {
      if (req.url === '/') { res.writeHead(200, { 'content-type': 'text/html' }); res.end('<title>QubeSight Login</title><h1 id="product">QubeSight</h1>'); return; }
      res.writeHead(404, { 'content-type': 'text/html' }); res.end('Not Found');
    });
    await new Promise((resolve, reject) => { product.once('error', reject); product.listen(wizard.port, '127.0.0.1', resolve); });
    cleanup.push(() => product.close());
    await page.waitForSelector('#product', { timeout: 20000 });
    assert.equal(await page.evaluate(() => location.pathname), '/');
  });

  it('yedekten dön: tür seçilir, yalnız gerekenler sorulur, alanlar doğrulanır; parola yanlışsa hata + düzeltme yolu; düzeltince geri gelir', async () => {
    const { page, problems, sandbox } = await openWizard({}, { mode: null });
    await page.waitForSelector(sel('install-mode-new'));
    assert.equal(await page.$eval(sel('install-mode-new'), (e) => e.checked), true, 'varsayılan: yeni kurulum');
    assert.equal(await page.$eval(sel('recover-needs'), (e) => e.hidden), true);
    await shot(page, '15-mode');
    await page.click(sel('install-mode-recover'));
    await page.waitForFunction(() => !document.querySelector('[data-testid="recover-needs"]').hidden);
    const steps = await page.$$eval('.stepper li', (l) => l.map((x) => x.dataset.step));
    assert.deepEqual(steps, ['mode', 'check', 'backup', 'network', 'components', 'capacity', 'review', 'install', 'done'], 'yönetici ve veri saklama adımı yok');
    // every field must have a label (accessibility)
    await clickNext(page);
    await stepIs(page, 'check');
    await page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; });
    await clickNext(page);
    await stepIs(page, 'backup');
    const unlabeled = await page.$$eval('[data-testid="step-card"] input', (els) => els.filter((e) => e.type !== 'radio' && e.type !== 'checkbox' && !document.querySelector(`label[for="${e.id}"]`)).map((e) => e.id));
    assert.deepEqual(unlabeled, [], 'etiketsiz alan olmamalı');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'boş formla ilerlenemez');
    assert.equal(await page.$eval(sel('recover-error-passphrase'), (e) => e.hidden), true, 'dokunulmamış alanda hata gösterilmez');
    await setInput(page, sel('recover-endpoint'), 'qubesight_minio:9000');
    assert.match(await text(page, sel('recover-error-endpoint')), /alt çizgi/);
    await setInput(page, sel('recover-endpoint'), 'https://10.0.0.9:9400');
    assert.equal(await page.$eval(sel('recover-secure'), (e) => e.checked), true, 'https:// HTTPS demektir');
    await setInput(page, sel('recover-accessKey'), 'qs-reader');
    await setInput(page, sel('recover-secretKey'), 'S3-Gizli-Anahtar-0123');
    await setInput(page, sel('recover-passphrase'), 'kisa');
    assert.match(await text(page, sel('recover-error-passphrase')), /en az 12/);
    assert.equal(await page.$eval(sel('recover-passphrase'), (e) => e.type), 'password');
    await page.click(sel('recover-passphrase-toggle'));
    assert.equal(await page.$eval(sel('recover-passphrase'), (e) => e.type), 'text', 'göster/gizle');
    await page.click(sel('recover-passphrase-toggle'));
    await setInput(page, sel('recover-passphrase'), 'yanlis-parola-000');
    await setInput(page, sel('recover-hotDays'), '5');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'sıcak gün 7-3650');
    await setInput(page, sel('recover-hotDays'), '30');
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'yedek sınanmadan ilerlenemez');
    await page.click(sel('recover-check'));
    await page.waitForFunction(() => /imaj yok|açıldı/.test(document.querySelector('[data-testid="recover-check-result"]').textContent));
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false, 'sınandıktan sonra ilerlenir');
    // SFTP fields are separate: when selected the locked-store fields are hidden
    await page.click(sel('recover-source-sftp'));
    assert.equal(await page.$eval(sel('recover-minio'), (e) => e.hidden), true);
    assert.equal(await page.$eval(sel('recover-sftp'), (e) => e.hidden), false);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true);
    await setInput(page, sel('recover-sftpPath'), 'goreli/yol');
    assert.match(await text(page, sel('recover-error-sftpPath')), /[Mm]utlak/);
    await setInput(page, sel('recover-sftpHostKey'), 'MD5:aa');
    assert.match(await text(page, sel('recover-error-sftpHostKey')), /SHA256/);
    await shot(page, '16-recover-sftp');
    await page.click(sel('recover-source-minio'));
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false, 'aynı bilgiler: sınama geçerli kalır');
    await shot(page, '16-recover-minio');
    await clickNext(page);
    await stepIs(page, 'network');
    await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 6, { timeout: 20000 });
    await clickNext(page);
    await stepIs(page, 'components');
    await clickNext(page);
    await stepIs(page, 'capacity');
    await clickNext(page);
    await stepIs(page, 'review');
    const summary = await text(page, sel('summary'));
    assert.match(summary, /Yedekten dön/);
    assert.match(summary, /kilitli depo 10\.0\.0\.9:9400 \(https\) · bucket qubesight-worm/);
    assert.match(summary, /girildi \(gösterilmez\)/);
    assert.match(summary, /son 30 gün/);
    assert.doesNotMatch(summary, /yanlis-parola|S3-Gizli|soğuk: \d+ yıl/);
    // The backup could not be read because there was no image: unchanged network/component settings are taken from the backup at install time (it says so).
    assert.match(await text(page, sel('review-profile-fallback')), /değiştirmediğiniz ayarlar/);
    const stored = await page.evaluate(() => JSON.stringify(sessionStorage));
    assert.ok(!stored.includes('yanlis-parola') && !stored.includes('S3-Gizli'), 'gizli alanlar tarayıcıda saklanmaz');
    await shot(page, '17-recover-review');
    await page.click(sel('start-install'));
    await page.waitForSelector(sel('failure'), { timeout: 30000 });
    assert.equal(await stageState(page, 'restore_keys'), 'fail');
    assert.match(await text(page, `[data-stage="restore_keys"]`), /Yedek açılıyor/);
    assert.match(await text(page, sel('failure')), /parolası bu yedeğe ait değil/);
    assert.ok(!(await text(page, sel('install-log'))).includes('yanlis-parola-000'), 'parola günlükte görünmez');
    await shot(page, '18-recover-failed');
    await page.click(sel('fix-recover'));
    await stepIs(page, 'backup');
    assert.equal(await page.$eval(sel('recover-endpoint'), (e) => e.value), 'https://10.0.0.9:9400', 'girilen değerler korunur');
    await setInput(page, sel('recover-passphrase'), 'yedek-parolasi-123');
    await page.click('.stepper li[data-step="review"] button .num'); // button is display:contents: it has no box, the element inside is clicked
    await stepIs(page, 'review');
    await page.click(sel('start-install'));
    await stepIs(page, 'done');
    assert.match(await text(page, sel('step-title')), /yedekten geri getirildi/);
    assert.match(await text(page, sel('recover-login')), /yedeklenen sistemde geçerli/i);
    assert.equal(await page.$(sel('admin-password-value')), null, 'geçici parola gösterilmez');
    assert.match(sandbox.readEnv(), /^GUARDIUM_SECRET_KEY=restoredsecret123$/m);
    // Fields not changed are not given to install.sh when the backup was not read (no image): so that the install settings in the backup (QS_PROFILE_*) can be applied.
    const argv = fs.readFileSync(path.join(sandbox.dir, 'install.log'), 'utf8').split('\n').find((l) => l.includes('install.sh --yes'));
    assert.match(argv, /UI_PORT=\d+/, 'arayüz portu ön kapı devri için hep verilir');
    assert.doesNotMatch(argv, /--public-host|SYSLOG_PORT=|KAFKA_PORT=|BIND_PUBLIC=|TZ=|--with-restore|--no-restore/, argv);
    await shot(page, '19-recover-done');
    assert.deepEqual(problems, []);
  });

  // Restore from backup -> system check -> backup location: locked store details and the correct backup password (fake docker: yedek-parolasi-123).
  async function recoverToBackup(page) {
    await page.waitForSelector(sel('install-mode-recover'));
    await page.click(sel('install-mode-recover'));
    await clickNext(page);
    await stepIs(page, 'check');
    await page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; });
    await clickNext(page);
    await stepIs(page, 'backup');
    await setInput(page, sel('recover-endpoint'), '10.0.0.9:9400');
    await setInput(page, sel('recover-accessKey'), 'qs-reader');
    await setInput(page, sel('recover-secretKey'), 'S3-Gizli-Anahtar-0123');
    await setInput(page, sel('recover-passphrase'), 'yedek-parolasi-123');
  }
  const cpImage = () => `qubesight/control-plane:${fs.readFileSync(path.join(REPO, 'VERSION'), 'utf8').trim()}`;
  const tmpDir = () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-recover-'));
    cleanup.push(() => fs.rmSync(dir, { recursive: true, force: true }));
    return dir;
  };

  it('yedekten dön, kümede yerine dönüş: Ağ ve Bileşenler atlanır, değerler kümedeki yerinden; son sayfa geri katılımı anlatır ve Küme sekmesine bağlanır', async () => {
    const [ui, api, syslog, kafka, snmp, chHttp, chNative] = await freePorts(7);
    const dir = tmpDir();
    const planFile = path.join(dir, 'plan');
    fs.writeFileSync(planFile, `${['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', 'QS_PLAN_PUBKEY_B64=', 'QS_SOURCE_VERSION=2.0.4',
      'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40', 'QS_GUI_FINGERPRINT=AB:CD:EF'].join('\n')}\n`);
    const check = { ok: true, backup: 'postgres/qubesight-pg-20261027-100000.qsb', source_host: 'lab10', source_version: '2.0.4', source_schema: 40, known_schema: 40,
      cluster: { mode: 'rejoin', node: 'node-1', layout: 'install', address: '127.0.0.1' }, install_profile: { address: '127.0.0.1' }, gui_fingerprint: 'AB:CD:EF',
      settings: { public_host: '127.0.0.1', bind_public: '0.0.0.0', timezone: 'Europe/Berlin', restore: true, ports: { ui, api, syslog, kafka, snmp, clickhouse_http: chHttp, clickhouse_native: chNative } } };
    const { page, problems, sandbox } = await openWizard({ FAKE_DOCKER_IMAGES: cpImage(), FAKE_DOCKER_CHECK_JSON: JSON.stringify(check), FAKE_DOCKER_PLAN_FILE: planFile }, { mode: null });
    await recoverToBackup(page);
    await page.click(sel('recover-check'));
    await waitText(page, sel('recover-check-result'), /node-1/);
    assert.match(await text(page, sel('recover-check-result')), /kümeden gelecek/);
    assert.deepEqual(await page.$$eval('.stepper li', (l) => l.map((x) => x.dataset.step)), ['mode', 'check', 'backup', 'capacity', 'review', 'install', 'done'], 'Ağ ve Bileşenler sorulmaz');
    await clickNext(page);
    await stepIs(page, 'capacity');
    await clickNext(page);
    await stepIs(page, 'review');
    assert.match(await text(page, sel('review-place')), /node-1/);
    assert.match(await text(page, sel('review-ports')), new RegExp(`${syslog}.*kümedeki yerinden`));
    assert.match(await text(page, sel('review-vip')), /kümenin tanımından/);
    assert.match(await text(page, sel('review-rejoin-note')), /yedekten değil kümeden gelir/);
    assert.match(await text(page, sel('summary')), /kümedeki kullanıcılar ve parolaları/);
    assert.match(await text(page, sel('review-what')), /yerime dön/);
    await shot(page, '20-rejoin-review');
    await page.click(sel('start-install'));
    await stepIs(page, 'done');
    assert.match(await text(page, sel('step-title')), /kümeye geri katıldı/);
    const body = await page.evaluate(() => document.body.innerText);
    assert.match(body, /kümede node-1 olarak kendi yerine katıldı; veri \(ayarlar, kullanıcılar, loglar\) kümeden eşitlendi/);
    assert.doesNotMatch(body, /asıl sunucudur|arka planda dönüyor|son ayar yedeğinden sonraki değişiklikler/, 'tek sunucu metinleri gösterilmez');
    const eps = await text(page, sel('endpoints'));
    for (const want of [`127.0.0.1:${syslog}`, `127.0.0.1:${kafka}`, `127.0.0.1:${snmp}/udp`]) assert.ok(eps.includes(want), `${want}: ${eps}`);
    assert.equal(await text(page, sel('done-fingerprint')), 'SHA-256 AB:CD:EF', 'kümenin GUI sertifikası');
    const href = await page.$eval(sel('open-cluster-tab'), (a) => a.getAttribute('href'));
    assert.match(href, new RegExp(`^https://[^/]+:${ui}/system\\?tab=cluster$`));
    // In a cluster the virtual IP is in the cluster definition: the install takes no --vip/--no-vip.
    const argv = fs.readFileSync(path.join(sandbox.dir, 'install.log'), 'utf8').split('\n').find((l) => l.includes('install.sh --yes'));
    assert.match(argv, /--restore-from minio/);
    assert.doesNotMatch(argv, /--vip|--no-vip/);
    await shot(page, '21-rejoin-done');
    assert.deepEqual(problems, []);
  });

  it('sihirbaz --http ile açılsa da son sayfa ürünün arayüzünü https:// ile gösterir (ön kapı devralacakken de)', async () => {
    const { page, wizard } = await openWizard({}, { wizardArgs: ['--http', '--local-only'] });
    assert.equal(new URL(wizard.base).protocol, 'http:');
    await walkToReview(page, { uiPort: wizard.port });
    await page.click(sel('start-install'));
    await stepIs(page, 'done');
    const eps = await text(page, sel('endpoints'));
    assert.match(eps, new RegExp(`https://[^\\s]+:${wizard.port}`), eps);
    assert.doesNotMatch(eps, /http:\/\//);
    // Fingerprint unknown (front door deferred, wizard plain HTTP): since it is not a cluster install it does not say "the cluster's certificate".
    assert.equal(await text(page, sel('done-fingerprint')), 'parmak izi henüz bilinmiyor (sihirbaz düz HTTP ile açıldı)');
    // The note does not say "same as above"; it says how to read the fingerprint on the server (2.0.138 EC2 P7).
    const note = await text(page, sel('done-certificate-note'));
    assert.doesNotMatch(note, /yukarıdakiyle aynı/);
    assert.match(note, /openssl s_client -connect 127\.0\.0\.1:/);
  });

  it('yedekten dön, kümede yerine dönüş ama yedekte kurulum ayarı yok (eski yedek): Ağ ve Bileşenler sorulur, değerler "kümedeki yerinden" gösterilmez', async () => {
    const check = { ok: true, backup: 'postgres/qubesight-pg-20261027-100000.qsb', source_host: 'lab10', source_version: '2.0.3', source_schema: 39, known_schema: 40,
      cluster: { mode: 'rejoin', node: 'node-1', layout: 'install', address: '127.0.0.1' }, install_profile: null, settings: { public_host: '127.0.0.1' } };
    const { page, problems } = await openWizard({ FAKE_DOCKER_IMAGES: cpImage(), FAKE_DOCKER_CHECK_JSON: JSON.stringify(check) }, { mode: null });
    await recoverToBackup(page);
    await page.click(sel('recover-check'));
    await waitText(page, sel('recover-check-result'), /node-1/);
    assert.match(await text(page, sel('recover-check-result')), /kurulum ayarları \(portlar, bileşenler\) yok/);
    assert.deepEqual(await page.$$eval('.stepper li', (l) => l.map((x) => x.dataset.step)), ['mode', 'check', 'backup', 'network', 'components', 'capacity', 'review', 'install', 'done'], 'Ağ ve Bileşenler sorulur');
    await clickNext(page);
    await stepIs(page, 'network');
    await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 6, { timeout: 20000 });
    await clickNext(page);
    await stepIs(page, 'components');
    await clickNext(page);
    await stepIs(page, 'capacity');
    await clickNext(page);
    await stepIs(page, 'review');
    assert.doesNotMatch(await text(page, sel('review-ports')), /kümedeki yerinden/);
    assert.match(await text(page, sel('review-rejoin-note')), /Ağ ve Bileşenler adımlarında girdiğiniz değerlerdir/);
    assert.deepEqual(problems, []);
  });

  it('yedekten dön, tek sunucu: şeması yeni yedek kurulumdan önce söylenir; Ağ ve Bileşenler yedekteki ayarlarla dolar (değiştirilebilir); derleme kapalıyken "derlenir" yazmaz', async () => {
    const [ui, api, syslog, kafka, snmp, chHttp, chNative, apiNew] = await freePorts(8);
    const dir = tmpDir();
    const checkFile = path.join(dir, 'check.json');
    fs.writeFileSync(checkFile, JSON.stringify({ ok: false, code: 'schema_newer', required_version: '2.0.9', source_version: '2.0.9', message: 'yedek yeni' }));
    const { page, problems } = await openWizard({ FAKE_DOCKER_IMAGES: cpImage(), FAKE_DOCKER_CHECK_FILE: checkFile }, { mode: null });
    await recoverToBackup(page);
    await page.click(sel('recover-check'));
    await waitText(page, sel('recover-check-result'), /en az 2\.0\.9 sürümünün kurulum paketi gerekir/);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), true, 'şeması yeni yedekle ilerlenemez');
    await shot(page, '22-recover-schema-newer');
    const ok = { ok: true, backup: 'postgres/qubesight-pg-20261027-100000.qsb', source_host: 'eski', source_version: '2.0.3', source_schema: 39, known_schema: 40,
      cluster: { mode: 'standalone' }, install_profile: { address: '10.9.9.9' },
      settings: { bind_public: '0.0.0.0', timezone: 'Europe/Berlin', restore: false, ports: { ui, api, syslog, kafka, snmp, clickhouse_http: chHttp, clickhouse_native: chNative } } };
    fs.writeFileSync(checkFile, JSON.stringify(ok));
    await page.click(sel('recover-check'));
    await waitText(page, sel('recover-check-result'), /tek sunucu/);
    assert.equal(await page.$eval(sel('next'), (b) => b.disabled), false);
    await clickNext(page);
    await stepIs(page, 'network');
    assert.equal(await page.$eval(sel('port-syslog'), (e) => e.value), String(syslog), 'portlar yedekten');
    assert.equal(await page.$eval(sel('timezone'), (e) => e.value), 'Europe/Berlin');
    await setInput(page, sel('port-api'), apiNew);
    await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 6, { timeout: 20000 });
    await clickNext(page);
    await stepIs(page, 'components');
    assert.equal(await page.$eval(sel('toggle-restore'), (e) => e.checked), false, 'bileşenler yedekten');
    await page.click(sel('toggle-build'));
    // Testing the same backup again does not overwrite what the user changed.
    await page.click('.stepper li[data-step="backup"] button .num');
    await stepIs(page, 'backup');
    await page.click(sel('recover-check'));
    await waitText(page, sel('recover-check-result'), /tek sunucu/);
    await clickNext(page);
    await stepIs(page, 'network');
    assert.equal(await page.$eval(sel('port-api'), (e) => e.value), String(apiNew), 'değiştirilen port korunur');
    await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 6, { timeout: 20000 });
    await clickNext(page);
    await stepIs(page, 'components');
    assert.equal(await page.$eval(sel('toggle-build'), (e) => e.checked), false);
    await clickNext(page);
    await stepIs(page, 'capacity');
    await clickNext(page);
    await stepIs(page, 'review');
    assert.match(await text(page, sel('review-ports')), new RegExp(`${apiNew}`));
    assert.match(await text(page, sel('review-profile-note')), /yedekteki kurulum ayarlarından dolduruldu/);
    const what = await text(page, sel('review-what'));
    assert.match(what, /Hazır imajlar kullanılır/);
    assert.doesNotMatch(what, /derlenir/);
    await shot(page, '23-recover-prefilled-review');
    assert.deepEqual(problems, []);
  });

  it('geçersiz/kullanılmış bağlantı: anlaşılır hata ve yeniden başlatma yönergesi', async () => {
    const sandbox = await makeSandbox();
    const wizard = await startWizard(sandbox);
    cleanup.push(() => wizard.stop(), () => sandbox.cleanup());
    const page = await browser.newPage();
    await page.setViewport({ width: 900, height: 700 });
    await page.goto(`${wizard.base}/`, { waitUntil: 'domcontentloaded' });
    await page.waitForSelector(sel('fatal'));
    assert.match(await text(page, sel('fatal')), /npm run setup/);
    await shot(page, '12-fatal');
    const page2 = await browser.newPage();
    await page2.goto(`${wizard.base}/#t=${'0'.repeat(64)}`, { waitUntil: 'domcontentloaded' });
    await page2.waitForSelector(sel('fatal'));
    assert.match(await text(page2, sel('fatal')), /invalid|geçersiz/i);
  });

  it('telefon genişliği (390 px): yatay kayma yok, adım göstergesi sadeleşir, tüm adımlar kullanılabilir', async () => {
    const { page } = await openWizard({}, { viewport: { width: 390, height: 844, isMobile: true, hasTouch: true, deviceScaleFactor: 2 } });
    await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`);
    const overflow = () => page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1);
    assert.equal(await overflow(), false);
    assert.equal(await page.$eval(sel('step-compact'), (e) => getComputedStyle(e).display !== 'none'), true);
    assert.equal(await page.$eval(sel('stepper'), (e) => getComputedStyle(e).display === 'none'), true);
    await shot(page, '13-mobile-check');
    await walkToReview(page, { tps: 3000 });
    assert.equal(await overflow(), false);
    await shot(page, '13-mobile-review');
    await page.click(sel('back'));
    await page.waitForSelector(sel('sizing-table'));
    assert.equal(await overflow(), false, 'öneri tablosu telefonda taşmamalı');
    await shot(page, '13-mobile-capacity');
  });

  it('koyu tema ve İngilizce arayüz', async () => {
    const { page } = await openWizard({}, { lang: 'en', dark: true });
    await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`);
    assert.match(await text(page, sel('step-title')), /System check/);
    assert.notEqual(await page.evaluate(() => getComputedStyle(document.body).backgroundColor), 'rgb(245, 246, 248)');
    await shot(page, '14-dark-en');
  });
});
