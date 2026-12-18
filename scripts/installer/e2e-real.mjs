#!/usr/bin/env node
// End-to-end test of the install wizard with REAL Docker (a disposable stack; does not touch the live install or other projects' containers).
//
//   node scripts/installer/e2e-real.mjs [--build] [--version 2.6.0] [--port 43110] [--keep] [--shots DIR]
//
// What it does: extracts a clean copy of the working tree into a temporary directory (git ls-files), prepares .env with a unique Compose project name,
// starts the wizard in that copy and walks ALL steps with a headless browser: system check -> administrator -> network (UI port = wizard port, so the front-door
// handover is ACTUALLY tried) -> components -> summary -> install -> "Open QubeSight". Then it verifies that the front door runs on that port and that login with the generated password
// succeeds; at the end it deletes the stack and the copy (docker compose down -v).
//
// HTTPS: the wizard serves HTTPS; the product's front door imports the SAME certificate (secrets/tls). After the handover the script checks that the fingerprint of the served certificate equals the wizard's,
// that plain HTTP redirects to https, that the session cookie is Secure, that the GUI certificate API (renew -> restart the front door -> certificate persists -> revert) really
// works in Docker, and with ui/scripts/tls-ui-smoke.cjs that the Settings -> GUI Certificate tab works in the browser.
//
// Default: images are not built, the locally existing qubesight/*:<version> images are used (fast; tests only the wizard and the handover). CAUTION: the HTTPS front door
// and the GUI certificate API are new code: these checks cannot be done on an old image set, use --build.
// --build: images are built from source (slow; also tests install.sh's build path).
// The password is only the fake test account of this disposable stack; it is written nowhere.

import { spawn, spawnSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import https from 'node:https';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO = path.resolve(HERE, '..', '..');
const arg = (name, def) => { const i = process.argv.indexOf(`--${name}`); return i >= 0 ? (process.argv[i + 1] && !process.argv[i + 1].startsWith('--') ? process.argv[i + 1] : true) : def; };
const BUILD = process.argv.includes('--build');
const KEEP = process.argv.includes('--keep');
const VERSION = String(arg('version', '2.6.0'));
const SHOTS = String(arg('shots', path.join(os.tmpdir(), 'qs-installer-e2e-shots')));
const require = createRequire(path.join(REPO, 'ui', 'package.json'));
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./scripts/browser-path.cjs');

const project = `qse2e${crypto.randomBytes(3).toString('hex')}`;
const work = fs.mkdtempSync(path.join(os.tmpdir(), `${project}-`));
fs.mkdirSync(SHOTS, { recursive: true });
const log = (m) => console.log(`[e2e ${new Date().toISOString().slice(11, 19)}] ${m}`);
const sh = (cmd, args, opts = {}) => spawnSync(cmd, args, { encoding: 'utf8', ...opts });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** HTTPS/HTTP isteği (kendinden imzalı sertifika doğrulanmaz: parmak izi ayrıca karşılaştırılır). */
function request(urlString, { method = 'GET', headers = {}, body } = {}) {
  const u = new URL(urlString);
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body);
    const h = { ...headers };
    if (payload !== undefined) { h['content-length'] = Buffer.byteLength(payload); h['content-type'] = h['content-type'] || 'application/json'; }
    const mod = u.protocol === 'https:' ? https : require('node:http');
    const req = mod.request({ hostname: u.hostname, port: u.port, path: `${u.pathname}${u.search}`, method, headers: h, rejectUnauthorized: false, agent: false, timeout: 30000 }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, text: Buffer.concat(chunks).toString('utf8'), fp: res.socket.getPeerCertificate ? (res.socket.getPeerCertificate() || {}).fingerprint256 || '' : '' }));
    });
    req.on('error', reject);
    req.on('timeout', () => req.destroy(new Error('timeout')));
    req.end(payload);
  });
}

/** Ön kapının şu an sunduğu sertifikanın parmak izi (TLS el sıkışması). */
function servedFingerprint(port, host = '127.0.0.1') {
  return new Promise((resolve, reject) => {
    const tls = require('node:tls');
    const s = tls.connect({ host, port, rejectUnauthorized: false }, () => { const fp = s.getPeerCertificate().fingerprint256; s.destroy(); resolve(fp); });
    s.on('error', reject);
  });
}

async function freePorts(n) {
  const out = [];
  while (out.length < n) {
    const p = await new Promise((resolve, reject) => { const s = net.createServer(); s.once('error', reject); s.listen(0, '0.0.0.0', () => { const { port } = s.address(); s.close(() => resolve(port)); }); });
    if (!out.includes(p)) out.push(p);
  }
  return out;
}

let wizard = null;
let browser = null;
let ok = false;

async function teardown() {
  if (browser) await browser.close().catch(() => {});
  if (wizard && wizard.exitCode === null) wizard.kill('SIGKILL');
  if (KEEP) { log(`--keep: yığın (${project}) ve ${work} bırakıldı. Silmek için: (cd ${work} && docker compose down -v) && rm -rf ${work}`); return; }
  log(`temizlik: docker compose down -v (${project})`);
  const down = sh('docker', ['compose', 'down', '-v', '--remove-orphans'], { cwd: work });
  if (down.status !== 0) log(`down uyarısı: ${down.stderr.split('\n').slice(-3).join(' ')}`);
  const left = sh('docker', ['ps', '-a', '--filter', `label=com.docker.compose.project=${project}`, '--format', '{{.Names}}']).stdout.trim();
  if (left) log(`UYARI: kalan konteynerler: ${left}`);
  fs.rmSync(work, { recursive: true, force: true });
}

(async () => {
  log(`proje ${project}, kopya ${work}, ${BUILD ? 'kaynaktan derleme' : `hazır imajlar (${VERSION})`}`);
  // 1. temiz kopya
  const list = sh('git', ['ls-files', '-co', '--exclude-standard', '-z'], { cwd: REPO, encoding: 'buffer', maxBuffer: 64 * 1024 * 1024 });
  const tarOut = spawnSync('tar', ['--null', '-T', '-', '-cf', '-'], { cwd: REPO, input: list.stdout, maxBuffer: 1024 * 1024 * 1024 });
  const untar = spawnSync('tar', ['-xf', '-', '-C', work], { input: tarOut.stdout, maxBuffer: 1024 * 1024 * 1024 });
  if (untar.status !== 0) throw new Error('kopya çıkarılamadı');
  // 2. .env: unique project name (+ ready image version); install.sh generates the rest
  let env = fs.readFileSync(path.join(work, '.env.example'), 'utf8').replace(/^COMPOSE_PROJECT_NAME=.*$/m, `COMPOSE_PROJECT_NAME=${project}`);
  if (!BUILD) env = env.replace(/^QUBESIGHT_VERSION=.*$/m, `QUBESIGHT_VERSION=${VERSION}`);
  fs.writeFileSync(path.join(work, '.env'), env, { mode: 0o600 });
  const [wizardPort, ...rest] = await freePorts(7);
  const ports = { ui: wizardPort, api: rest[0], syslog: rest[1], kafka: rest[2], snmp: rest[3], clickhouseHttp: rest[4], clickhouseNative: rest[5] };
  log(`portlar: ${JSON.stringify(ports)}`);

  // 3. sihirbaz
  wizard = spawn(process.execPath, [path.join(HERE, 'server.mjs'), '--json', '--no-open', '--local-only', '--port', String(wizardPort), '--repo', work], { stdio: ['ignore', 'pipe', 'pipe'] });
  let wizErr = '';
  wizard.stderr.on('data', (c) => (wizErr += c));
  const ready = await new Promise((resolve, reject) => {
    let buf = '';
    const timer = setTimeout(() => reject(new Error(`sihirbaz başlamadı: ${wizErr}`)), 20000);
    wizard.stdout.on('data', (c) => { buf += c; const line = buf.split('\n').find((l) => l.startsWith('{')); if (line) { clearTimeout(timer); resolve(JSON.parse(line)); } });
    wizard.on('close', () => reject(new Error(`sihirbaz kapandı: ${wizErr}`)));
  });
  log(`sihirbaz hazır: ${ready.scheme}://… port ${ready.port}, sertifika SHA-256 ${ready.fingerprint}`);
  if (ready.scheme !== 'https' || !ready.fingerprint) throw new Error('sihirbaz HTTPS sunmuyor');

  // 4. browser
  browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', acceptInsecureCerts: true, args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const page = await browser.newPage();
  await page.setViewport({ width: 1100, height: 1000 });
  await page.evaluateOnNewDocument(() => { try { localStorage.setItem('qs-installer-lang', 'tr'); } catch { /* yok */ } });
  const problems = [];
  page.on('pageerror', (e) => problems.push(String(e.message).split('\n')[0]));
  const sel = (id) => `[data-testid="${id}"]`;
  const shot = (name) => page.screenshot({ path: path.join(SHOTS, `e2e-${name}.png`), fullPage: true });
  const setInput = (selector, value) => page.$eval(selector, (el, v) => { const proto = el.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype; Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v); el.dispatchEvent(new Event(el.tagName === 'SELECT' ? 'change' : 'input', { bubbles: true })); }, String(value));
  const stepIs = (id, timeout = 30000) => page.waitForFunction((i) => { const li = document.querySelector('.stepper li.current'); return li && li.dataset.step === i; }, { timeout }, id);
  const next = () => page.click(sel('next'));
  const enabled = () => page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; }, { timeout: 60000 });

  await page.goto(`${ready.url.replace('127.0.0.1', 'localhost')}`, { waitUntil: 'domcontentloaded' });
  await page.waitForSelector(`${sel('check-list')} [data-check="docker"]`, { timeout: 60000 });
  log('1/6 sistem kontrolü');
  await shot('01-check');
  await enabled(); await next(); await stepIs('admin');
  log('2/6 yönetici (parola üretilecek)');
  await next(); await stepIs('network');
  log('3/6 ağ: arayüz portu = sihirbaz portu (devir denenecek)');
  for (const [k, v] of Object.entries(ports)) {
    if (k === 'ui') { await setInput(sel('port-ui'), v); continue; }
    if (['api'].includes(k)) await setInput(sel(`port-${k}`), v);
  }
  await page.click('details.adv > summary');
  for (const k of ['syslog', 'kafka', 'snmp', 'clickhouseHttp', 'clickhouseNative']) await setInput(sel(`port-${k}`), ports[k]);
  await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 7, { timeout: 60000 });
  await shot('02-network');
  await enabled(); await next(); await stepIs('components');
  log('4/6 bileşenler: yalnızca çekirdek (restore kapalı; güncelleme servisi her kurulumda vardır)');
  for (const id of ['toggle-restore']) { if (await page.$eval(sel(id), (i) => i.checked)) await page.click(sel(id)); }
  if (BUILD && !(await page.$eval(sel('toggle-build'), (i) => i.checked))) await page.click(sel('toggle-build'));
  if (!BUILD && (await page.$eval(sel('toggle-build'), (i) => i.checked))) await page.click(sel('toggle-build'));
  await next(); await stepIs('capacity'); await next(); await stepIs('review');
  await shot('03-review');
  log('5/6 kurulum başlıyor');
  await page.click(sel('start-install'));
  await stepIs('install');
  const started = Date.now();
  let lastStage = '';
  const timeoutMs = (BUILD ? 40 : 20) * 60 * 1000;
  while (Date.now() - started < timeoutMs) {
    const info = await page.evaluate(() => {
      const cur = document.querySelector('.stepper li.current');
      const running = document.querySelector('.stages li.running .name');
      const failed = document.querySelector('[data-testid="failure"]');
      return { step: cur && cur.dataset.step, running: running ? running.textContent : '', failed: failed ? failed.textContent : '' };
    });
    if (info.failed) { await shot('99-failed'); throw new Error(`kurulum başarısız: ${info.failed}`); }
    if (info.running && info.running !== lastStage) { lastStage = info.running; log(`  aşama: ${info.running}`); }
    if (info.step === 'done') break;
    await sleep(2000);
  }
  await stepIs('done', 10000);
  log(`kurulum tamamlandı (${Math.round((Date.now() - started) / 1000)} sn)`);
  await shot('04-done');
  await page.click(sel('reveal-password'));
  const password = await page.$eval(sel('admin-password-value'), (e) => e.textContent.trim());
  const user = await page.$eval(sel('admin-user-value'), (e) => e.textContent.trim());
  if (!password || /^•+$/.test(password)) throw new Error('parola okunamadı');

  // 6. switch to the front door
  log('6/6 QubeSight\'ı aç → sihirbaz portu bırakır, ön kapı başlar');
  await page.click(sel('open-qubesight'));
  await page.waitForSelector(sel('handover-switching'), { timeout: 10000 });
  await page.waitForFunction(() => location.pathname !== '' && !document.querySelector('[data-testid="handover-switching"]'), { timeout: 5 * 60 * 1000 }).catch(() => {});
  await sleep(1500);
  const exit = await new Promise((resolve) => { if (wizard.exitCode !== null) resolve(wizard.exitCode); else wizard.once('close', (c) => resolve(c)); });
  log(`sihirbaz çıkış kodu: ${exit}`);
  if (exit !== 0) throw new Error(`sihirbaz sıfır dışı kodla çıktı: ${wizErr}`);
  await shot('05-after-handover');
  const where = await page.evaluate(() => ({ url: location.href, title: document.title, text: (document.body.innerText || '').slice(0, 200) }));
  log(`tarayıcı şimdi: ${where.url} — "${where.title}"`);

  // product verification: the front door is on that port (HTTPS), login with the password works
  const base = `https://127.0.0.1:${wizardPort}`;
  const root = await request(`${base}/`);
  log(`GET / → ${root.status}, x-qubesight-installer=${root.headers['x-qubesight-installer'] || '-'}, sertifika ${root.fp}`);
  if (root.headers['x-qubesight-installer']) throw new Error('hâlâ sihirbaz yanıt veriyor');
  if (![200, 307, 308].includes(root.status)) throw new Error(`ürün arayüzü beklenmedik durum verdi: ${root.status}`);
  // CERTIFICATE CONTINUITY: the front door must have imported the wizard's certificate (secrets/tls); the browser does not see the warning again.
  if (root.fp !== ready.fingerprint) throw new Error(`ön kapının sertifikası sihirbazınkinden farklı: ${root.fp} ≠ ${ready.fingerprint} (tohum içe aktarılmadı?)`);
  log('sertifika sürekliliği: ön kapı sihirbazla AYNI sertifikayı sunuyor');
  const plain = await request(`http://127.0.0.1:${wizardPort}/dashboards?x=1`);
  log(`düz HTTP GET → ${plain.status} Location ${plain.headers.location}`);
  if (plain.status !== 307 || plain.headers.location !== `https://127.0.0.1:${wizardPort}/dashboards?x=1`) throw new Error('düz HTTP https adresine yönlendirilmedi');
  const plainHealth = await request(`http://127.0.0.1:${wizardPort}/_qs/healthz`);
  if (plainHealth.status !== 200) throw new Error(`düz HTTP sağlık ucu ${plainHealth.status}`);
  const login = await request(`${base}/api/v1/auth/login`, { method: 'POST', body: { username: user, password } });
  log(`POST /api/v1/auth/login → ${login.status}`);
  if (login.status !== 200) throw new Error(`üretilen parolayla giriş başarısız: ${login.status}`);
  const setCookies = [].concat(login.headers['set-cookie'] || []);
  if (!setCookies.some((c) => /^qubesight_session|^session|HttpOnly/i.test(c) && /;\s*Secure/i.test(c))) throw new Error(`oturum çerezi Secure değil: ${setCookies.join(' | ').replace(/=[^;]+/g, '=…')}`);
  log('oturum çerezi Secure (ön kapı X-Forwarded-Proto: https iletiyor)');
  const cookieHeader = setCookies.map((c) => c.split(';')[0]).join('; ');
  const csrf = (JSON.parse(login.text || '{}') || {}).csrf_token || (setCookies.map((c) => c.split(';')[0]).find((c) => c.startsWith('qubesight_csrf=')) || '').split('=')[1];
  const api = (method, p, body) => request(`${base}/api/v1${p}`, { method, headers: { cookie: cookieHeader, 'x-csrf-token': csrf || '' }, body });
  const j = (r) => { try { return JSON.parse(r.text); } catch { return {}; } };

  // GUI certificate API (real Docker): status, persistence, revert
  const st0 = j(await api('GET', '/admin/tls'));
  if (!st0.manageable || !st0.status) throw new Error(`GUI sertifikası yönetimi kullanılamıyor: ${JSON.stringify(st0).slice(0, 200)}`);
  log(`GUI sertifikası: kaynak=${st0.status.active.source}, kalıcı=${st0.status.persistent}, kapsanan ad: ${(st0.status.active.dns_names || []).concat(st0.status.active.ip_addresses || []).join(', ')}`);
  if (st0.status.active.source !== 'installer') throw new Error(`ön kapı sihirbazın tohum sertifikasını kullanmıyor (kaynak: ${st0.status.active.source})`);
  if (st0.status.active.fingerprint_sha256 !== ready.fingerprint) throw new Error('GUI sertifikası API\'sinin parmak izi sihirbazınkinden farklı');
  if (!st0.status.persistent) throw new Error('sertifika deposu kalıcı değil (birim yazılabilir değil mi?)');
  if (st0.current_host_covered === false) throw new Error(`bağlanılan adres (${st0.current_host}) sertifikada yok`);
  const regen = await api('POST', '/admin/tls/regenerate', { hosts: [] });
  const rj = j(regen);
  if (regen.status !== 200 || !rj.ok || !rj.self_check || !rj.self_check.ok) throw new Error(`yenileme başarısız: ${regen.status} ${regen.text.slice(0, 200)}`);
  const fpC = rj.info.fingerprint_sha256;
  if (fpC === ready.fingerprint || (await servedFingerprint(wizardPort)) !== fpC) throw new Error('yenilenen sertifika sunulmuyor');
  log(`yenilendi: ${fpC.slice(0, 17)}… sunuluyor; ön kapı yeniden başlatılıyor (kalıcılık)`);
  const restart = sh('docker', ['compose', 'restart', 'gateway'], { cwd: work });
  if (restart.status !== 0) throw new Error(`gateway yeniden başlatılamadı: ${restart.stderr}`);
  for (let i = 0; i < 60; i++) {
    const h = sh('docker', ['compose', 'ps', '--format', '{{.Health}}', 'gateway'], { cwd: work }).stdout.trim();
    if (h === 'healthy') break;
    if (i === 59) throw new Error('gateway yeniden başlatmadan sonra sağlıklı olmadı');
    await sleep(2000);
  }
  if ((await servedFingerprint(wizardPort)) !== fpC) throw new Error('yeniden başlatmadan sonra sertifika DEĞİŞTİ: kalıcılık çalışmıyor (tohum yeniden içe aktarıldı)');
  log('kalıcılık: yeniden başlatmadan sonra aynı (yenilenen) sertifika sunuluyor');
  const back = j(await api('POST', '/admin/tls/rollback'));
  if (!back.ok || (await servedFingerprint(wizardPort)) !== ready.fingerprint) throw new Error('önceki (tohum) sertifikaya dönülemedi');
  log('geri alma: sihirbazın sertifikası yeniden sunuluyor');

  // Settings -> GUI Certificate in the browser (real stack)
  const smoke = spawnSync(process.execPath, [path.join(REPO, 'ui', 'scripts', 'tls-ui-smoke.cjs'), '--lang=tr'], {
    env: { ...process.env, QS_UI_URL: `https://localhost:${wizardPort}`, QS_SMOKE_USER: user, QS_SMOKE_PASSWORD: password, QS_SMOKE_OUT: path.join(SHOTS, 'tls-ui') },
    encoding: 'utf8',
    timeout: 10 * 60 * 1000,
  });
  process.stdout.write(smoke.stdout || '');
  if (smoke.status !== 0) throw new Error(`GUI sertifikası arayüz testi başarısız:\n${smoke.stderr || ''}`);
  // Audit log (real PostgreSQL): every change must be recorded, and the KEY/CERTIFICATE TEXT must be in no record. Records are written from a queue: wait a short time.
  const wantActions = ['gui_certificate_apply', 'gui_certificate_regenerate', 'gui_certificate_rollback', 'gui_certificate_csr_create', 'gui_certificate_csr_discard'];
  let events = [];
  for (let i = 0; i < 20; i++) {
    const a = j(await api('GET', '/assurance/audit/events?limit=200'));
    events = (a.events || []).filter((e) => String(e.action || '').startsWith('gui_certificate'));
    if (wantActions.every((w) => events.some((e) => e.action === w)) && events.filter((e) => e.action === 'gui_certificate_rollback').length >= 3 && events.filter((e) => e.action === 'gui_certificate_apply' && e.outcome === 'success').length >= 2) break;
    await sleep(1000);
  }
  const have = [...new Set(events.map((e) => `${e.action}:${e.outcome}`))].sort();
  log(`denetim kaydı: ${have.join(', ')}`);
  for (const w of wantActions) if (!events.some((e) => e.action === w)) throw new Error(`denetim kaydında ${w} yok`);
  const failedApply = events.find((e) => e.action === 'gui_certificate_apply' && e.outcome === 'failure');
  if (!failedApply || !JSON.stringify(failedApply.details || {}).includes('key_mismatch')) throw new Error('eşleşmeyen anahtar denemesi hata koduyla denetim kaydına yazılmamış');
  const okApplies = events.filter((e) => e.action === 'gui_certificate_apply' && e.outcome === 'success');
  const okApply = okApplies[0];
  if (!okApply || !okApply.target_id || (okApply.details || {}).operator !== user) throw new Error(`başarılı etkinleştirme kaydı eksik: ${JSON.stringify(okApply || {}).slice(0, 200)}`);
  const keySources = new Set(okApplies.map((e) => (e.details || {}).key_source));
  const haveGo = spawnSync('go', ['version'], { encoding: 'utf8' }).status === 0;
  if (!keySources.has('uploaded')) throw new Error(`yüklenen anahtarla etkinleştirme kaydı yok: ${[...keySources]}`);
  if (haveGo && !keySources.has('pending_csr')) throw new Error(`CSR anahtarıyla etkinleştirme (key_source=pending_csr) kaydı yok: ${[...keySources]}`);
  log(`etkinleştirme kayıtları: anahtar kaynağı ${[...keySources].join(', ')}`);
  const dump = JSON.stringify(events);
  if (/PRIVATE KEY|BEGIN CERTIFICATE|BEGIN CERTIFICATE REQUEST/.test(dump)) throw new Error('denetim kaydında anahtar ya da sertifika metni var!');
  log('denetim kaydı: tüm değişiklikler yazılmış; anahtar/sertifika metni yok');
  const ready2 = await request(`https://127.0.0.1:${ports.api}/readyz`).then((r) => r.status).catch(() => 0);
  log(`GET https://:${ports.api}/readyz → ${ready2}`);
  if (ready2 !== 200) throw new Error(`API portu (HTTPS) /readyz ${ready2}`);
  if ((await servedFingerprint(ports.api)) !== ready.fingerprint) throw new Error('API portu farklı bir sertifika sunuyor');
  const ps = sh('docker', ['compose', 'ps', '--format', '{{.Service}} {{.State}} {{.Health}}'], { cwd: work }).stdout.trim().split('\n').sort();
  log(`servisler:\n    ${ps.join('\n    ')}`);
  if (problems.length) log(`tarayıcı konsol sorunları: ${problems.join(' | ')}`);
  ok = true;
})()
  .catch((e) => { console.error(`[e2e] HATA: ${e && e.stack ? e.stack : e}`); })
  .finally(async () => {
    await teardown();
    console.log(ok ? '\nE2E BAŞARILI' : '\nE2E BAŞARISIZ');
    process.exit(ok ? 0 : 1);
  });
