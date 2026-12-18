#!/usr/bin/env node
// End-to-end test of the SFTP backup location with REAL Docker (two disposable stacks; does not touch the live install or other containers).
//
//   node scripts/installer/e2e-backup-sftp.mjs [--no-build] [--keep] [--shots DIR]
//
// 1. A temporary SFTP server is started on this machine (password authentication; a scratch Go program: given with --sftp-bin, otherwise the same
// sftptest code is built).
// 2. Stack A is installed with the wizard: NO cold store, backup location SFTP (the server key is taken with "Read from the server", "Test the connection"),
// backup password EMPTY (default password). Activity rows (5 and 4 days old) and a small marker table are written; control-plane
// -run-backup --kind all writes the settings backup, the ClickHouse stream backup and the daily log copies to SFTP. The backup screen API is
// checked (SFTP log copy "pass", encryption "default password" warning). The files on SFTP are verified to be encrypted.
// 3. Stack A is deleted (down -v). Stack B is installed through the wizard's "Restore from backup" path with only SFTP and an EMPTY password; a background job
// loads the ClickHouse tables and the SFTP log copies. Row counts and the marker table are compared; login with A's administrator.
// At the end both stacks, the copies and the SFTP server are deleted. The passwords are fake test values of these disposable stacks; they are written nowhere.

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
const arg = (name, def) => { const i = process.argv.indexOf(`--${name}`); return i >= 0 ? process.argv[i + 1] : def; };
const BUILD = !process.argv.includes('--no-build');
const KEEP = process.argv.includes('--keep');
const SHOTS = String(arg('shots', path.join(os.tmpdir(), 'qs-backup-e2e-shots')));
const SFTP_BIN = arg('sftp-bin', '');
const require = createRequire(path.join(REPO, 'ui', 'package.json'));
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./scripts/browser-path.cjs');
const VERSION = fs.readFileSync(path.join(REPO, 'VERSION'), 'utf8').trim();

const tag = crypto.randomBytes(3).toString('hex');
const log = (m) => console.log(`[e2e-sftp ${new Date().toISOString().slice(11, 19)}] ${m}`);
const sh = (cmd, args, opts = {}) => spawnSync(cmd, args, { encoding: 'utf8', maxBuffer: 64 * 1024 * 1024, ...opts });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
fs.mkdirSync(SHOTS, { recursive: true });

function request(urlString, { method = 'GET', headers = {}, body } = {}) {
  const u = new URL(urlString);
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body);
    const h = { ...headers };
    if (payload !== undefined) { h['content-length'] = Buffer.byteLength(payload); h['content-type'] = 'application/json'; }
    const req = https.request({ hostname: u.hostname, port: u.port, path: `${u.pathname}${u.search}`, method, headers: h, rejectUnauthorized: false, agent: false, timeout: 60000 }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, text: Buffer.concat(chunks).toString('utf8') }));
    });
    req.on('error', reject);
    req.on('timeout', () => req.destroy(new Error('timeout')));
    req.end(payload);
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

/** Bu makinenin LAN IPv4 adresi: hem bu makineden hem Docker konteynerlerinden SFTP sunucusuna ulaşılır. */
function lanAddress() {
  for (const list of Object.values(os.networkInterfaces())) {
    for (const a of list || []) if (a.family === 'IPv4' && !a.internal && /^(10|172|192)\./.test(a.address)) return a.address;
  }
  throw new Error('LAN IPv4 adresi bulunamadı');
}

function cleanCopy(project) {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), `${project}-`));
  const list = sh('git', ['ls-files', '-co', '--exclude-standard', '-z'], { cwd: REPO, encoding: 'buffer' });
  const tarOut = spawnSync('tar', ['--null', '-T', '-', '-cf', '-'], { cwd: REPO, input: list.stdout, maxBuffer: 1024 * 1024 * 1024 });
  const untar = spawnSync('tar', ['-xf', '-', '-C', work], { input: tarOut.stdout, maxBuffer: 1024 * 1024 * 1024 });
  if (untar.status !== 0) throw new Error('kopya çıkarılamadı');
  let env = fs.readFileSync(path.join(work, '.env.example'), 'utf8').replace(/^COMPOSE_PROJECT_NAME=.*$/m, `COMPOSE_PROJECT_NAME=${project}`);
  env = env.replace(/^QUBESIGHT_VERSION=.*$/m, `QUBESIGHT_VERSION=${VERSION}`);
  fs.writeFileSync(path.join(work, '.env'), env, { mode: 0o600 });
  return work;
}

const stacks = [];
let sftpProc = null;
let sftpRoot = '';
let browser = null;

async function teardown() {
  if (browser) await browser.close().catch(() => {});
  for (const s of stacks) {
    if (s.wizard && s.wizard.exitCode === null) s.wizard.kill('SIGKILL');
    if (KEEP) { log(`--keep: ${s.project} (${s.work}) bırakıldı`); continue; }
    if (s.down) continue;
    sh('docker', ['compose', 'down', '-v', '--remove-orphans'], { cwd: s.work });
    fs.rmSync(s.work, { recursive: true, force: true });
  }
  if (sftpProc) sftpProc.kill('SIGKILL');
  if (!KEEP && sftpRoot) fs.rmSync(sftpRoot, { recursive: true, force: true });
}

/** Sihirbazı başlatır ve tarayıcıda açar. */
async function openWizard(stack, port) {
  stack.wizard = spawn(process.execPath, [path.join(HERE, 'server.mjs'), '--json', '--no-open', '--local-only', '--port', String(port), '--repo', stack.work], { stdio: ['ignore', 'pipe', 'pipe'] });
  let wizErr = '';
  stack.wizard.stderr.on('data', (c) => (wizErr += c));
  const ready = await new Promise((resolve, reject) => {
    let buf = '';
    const timer = setTimeout(() => reject(new Error(`sihirbaz başlamadı: ${wizErr}`)), 20000);
    stack.wizard.stdout.on('data', (c) => { buf += c; const line = buf.split('\n').find((l) => l.startsWith('{')); if (line) { clearTimeout(timer); resolve(JSON.parse(line)); } });
    stack.wizard.on('close', () => reject(new Error(`sihirbaz kapandı: ${wizErr}`)));
  });
  const page = await browser.newPage();
  await page.setViewport({ width: 1100, height: 1100 });
  await page.evaluateOnNewDocument(() => { try { localStorage.setItem('qs-installer-lang', 'tr'); } catch { /* yok */ } });
  page.on('pageerror', (e) => log(`sayfa hatası: ${String(e.message).split('\n')[0]}`));
  await page.goto(ready.url.replace('127.0.0.1', 'localhost'), { waitUntil: 'domcontentloaded' });
  return page;
}

const sel = (id) => `[data-testid="${id}"]`;
const setInput = (page, selector, value) => page.$eval(selector, (el, v) => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v); el.dispatchEvent(new Event('input', { bubbles: true })); }, String(value));
const stepIs = (page, id, timeout = 60000) => page.waitForFunction((i) => { const li = document.querySelector('.stepper li.current'); return li && li.dataset.step === i; }, { timeout }, id);
const enabled = (page) => page.waitForFunction(() => { const b = document.querySelector('[data-testid="next"]'); return b && !b.disabled; }, { timeout: 120000 });
const next = (page) => page.click(sel('next'));

async function networkStep(page, ports) {
  await setInput(page, sel('port-ui'), ports.ui);
  await setInput(page, sel('port-api'), ports.api);
  await page.click('details.adv > summary');
  for (const k of ['syslog', 'kafka', 'snmp', 'clickhouseHttp', 'clickhouseNative']) await setInput(page, sel(`port-${k}`), ports[k]);
  await page.waitForFunction(() => document.querySelectorAll('.port .badge.free, .port .badge.handover').length >= 7, { timeout: 60000 });
}

async function componentsStep(page, build) {
  for (const id of ['toggle-restore']) { if (await page.$eval(sel(id), (i) => i.checked)) await page.click(sel(id)); }
  if (await page.$eval(sel('toggle-build'), (i) => i.checked) !== build) await page.click(sel('toggle-build'));
}

async function runInstall(page, name) {
  await page.click(sel('start-install'));
  await stepIs(page, 'install');
  const started = Date.now();
  let last = '';
  while (Date.now() - started < 45 * 60 * 1000) {
    const info = await page.evaluate(() => {
      const cur = document.querySelector('.stepper li.current');
      const running = document.querySelector('.stages li.running .name');
      const failed = document.querySelector('[data-testid="failure"]');
      return { step: cur && cur.dataset.step, running: running ? running.textContent : '', failed: failed ? failed.textContent : '' };
    });
    if (info.failed) { await page.screenshot({ path: path.join(SHOTS, `${name}-failed.png`), fullPage: true }); throw new Error(`${name} kurulumu başarısız: ${info.failed}`); }
    if (info.running && info.running !== last) { last = info.running; log(`  ${name} aşama: ${info.running}`); }
    if (info.step === 'done') break;
    await sleep(2000);
  }
  await stepIs(page, 'done', 10000);
  log(`${name} kurulumu tamamlandı (${Math.round((Date.now() - started) / 1000)} sn)`);
  await page.screenshot({ path: path.join(SHOTS, `${name}-done.png`), fullPage: true });
}

/** Sihirbaz → ön kapı devri (sihirbaz portu bırakır). */
async function handover(page, stack) {
  await page.click(sel('open-qubesight'));
  await page.waitForSelector(sel('handover-switching'), { timeout: 10000 }).catch(() => {});
  await new Promise((resolve) => { if (stack.wizard.exitCode !== null) resolve(); else stack.wizard.once('close', resolve); });
  await page.close().catch(() => {});
}

// docker compose exec -e Q=... : the query is passed to the container through an environment variable.
function chq(stack, query) {
  const r = sh('docker', ['compose', 'exec', '-T', '-e', 'Q', 'clickhouse', 'sh', '-c', 'clickhouse-client --password "$CLICKHOUSE_PASSWORD" --query "$Q"'], { cwd: stack.work, env: { ...process.env, Q: query } });
  if (r.status !== 0) throw new Error(`clickhouse-client: ${r.stderr.trim().split('\n').pop()}`);
  return r.stdout.trim();
}

async function login(port, user, password) {
  const base = `https://127.0.0.1:${port}`;
  for (let i = 0; i < 60; i++) {
    const r = await request(`${base}/api/v1/auth/login`, { method: 'POST', body: { username: user, password } }).catch(() => ({ status: 0 }));
    if (r.status === 200) {
      const cookies = [].concat(r.headers['set-cookie'] || []).map((c) => c.split(';')[0]);
      const csrf = (JSON.parse(r.text || '{}') || {}).csrf_token || (cookies.find((c) => c.startsWith('qubesight_csrf=')) || '').split('=')[1] || '';
      return (method, p, body) => request(`${base}/api/v1${p}`, { method, headers: { cookie: cookies.join('; '), 'x-csrf-token': csrf }, body }).then((x) => ({ ...x, json: (() => { try { return JSON.parse(x.text); } catch { return {}; } })() }));
    }
    await sleep(5000);
  }
  throw new Error('giriş yapılamadı');
}

(async () => {
  const lan = lanAddress();
  // 1. SFTP sunucusu
  sftpRoot = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), `qsbk-sftp-${tag}-`)));
  const sftpPath = path.join(sftpRoot, 'qs-yedek');
  const [sftpPort] = await freePorts(1);
  const SFTP_USER = 'qsyedek';
  const SFTP_PASS = `e2e-${crypto.randomBytes(6).toString('hex')}`;
  if (!SFTP_BIN) throw new Error('--sftp-bin gerekli (scratch SFTP sunucusu)');
  sftpProc = spawn(SFTP_BIN, ['-addr', `0.0.0.0:${sftpPort}`, '-user', SFTP_USER, '-key', path.join(sftpRoot, 'hostkey.pem')], { env: { ...process.env, SFTP_PASS }, stdio: ['ignore', 'pipe', 'pipe'] });
  const fp = await new Promise((resolve, reject) => {
    let buf = '';
    const timer = setTimeout(() => reject(new Error('SFTP sunucusu başlamadı')), 10000);
    sftpProc.stderr.on('data', (c) => { buf += c; const m = /ready \S+ (SHA256:\S+)/.exec(buf); if (m) { clearTimeout(timer); resolve(m[1]); } });
  });
  log(`SFTP ${lan}:${sftpPort} ${sftpPath} (${fp})`);
  browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', acceptInsecureCerts: true, args: ['--no-sandbox', '--disable-dev-shm-usage'] });

  // 2. Stack A: new install, no cold store, SFTP backup location, empty backup password
  const A = { project: `qsbka${tag}`, work: '' };
  A.work = cleanCopy(A.project);
  stacks.push(A);
  const [ua, ...ra] = await freePorts(7);
  const portsA = { ui: ua, api: ra[0], syslog: ra[1], kafka: ra[2], snmp: ra[3], clickhouseHttp: ra[4], clickhouseNative: ra[5] };
  log(`A: ${A.project}, portlar ${JSON.stringify(portsA)}, ${BUILD ? 'kaynaktan derleme' : `hazır imajlar ${VERSION}`}`);
  let page = await openWizard(A, ua);
  await page.waitForSelector(sel('install-mode-new'), { timeout: 60000 });
  await next(page); await stepIs(page, 'check'); await enabled(page); await next(page);
  await stepIs(page, 'admin'); await next(page);
  await stepIs(page, 'network'); await networkStep(page, portsA); await enabled(page); await next(page);
  await stepIs(page, 'components'); await componentsStep(page, BUILD); await next(page);
  await stepIs(page, 'storage');
  await page.click(sel('cold-mode-off'));
  await page.click(sel('backup-location-sftp'));
  await setInput(page, sel('cold-bkSftpHost'), lan);
  await setInput(page, sel('cold-bkSftpPort'), sftpPort);
  await setInput(page, sel('cold-bkSftpUser'), SFTP_USER);
  await setInput(page, sel('cold-bkSftpPassword'), SFTP_PASS);
  await setInput(page, sel('cold-bkSftpPath'), sftpPath);
  await page.click(sel('bk-sftp-scan'));
  await page.waitForFunction((f) => document.querySelector('[data-testid="cold-bkSftpHostKey"]').value === f, { timeout: 30000 }, fp);
  log('A: sunucu anahtarı sihirbazda okundu ve parmak izi eşleşti');
  await page.click(sel('bk-sftp-check'));
  await page.waitForFunction(() => { const m = document.querySelector('[data-testid="bk-sftp-check-result"]'); return m && m.textContent && !/Okunuyor|Sınanıyor|…$/.test(m.textContent); }, { timeout: 120000 });
  log(`A: bağlantı denemesi: ${await page.$eval(sel('bk-sftp-check-result'), (e) => e.textContent)}`);
  await page.screenshot({ path: path.join(SHOTS, 'a-storage.png'), fullPage: true });
  await enabled(page); await next(page);
  await stepIs(page, 'capacity'); await next(page);
  await stepIs(page, 'review');
  const review = await page.evaluate(() => document.body.innerText);
  if (!/SFTP · qsyedek@/.test(review)) throw new Error('özet yedek yerini göstermiyor');
  await page.screenshot({ path: path.join(SHOTS, 'a-review.png'), fullPage: true });
  await runInstall(page, 'A');
  await page.click(sel('reveal-password'));
  const adminPass = await page.$eval(sel('admin-password-value'), (e) => e.textContent.trim());
  const adminUser = await page.$eval(sel('admin-user-value'), (e) => e.textContent.trim());
  await handover(page, A);

  // Data: rows from 5 and 4 days ago (finalised days), a row from today (not copied), a small marker table.
  const day = (n) => { const d = new Date(Date.now() - n * 86400000); d.setUTCHours(9, 0, 0, 0); return d.toISOString().slice(0, 19).replace('T', ' '); };
  const ins = (ts, n) => chq(A, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
    SELECT generateUUIDv4(), toDateTime64('${ts}', 3, 'UTC') + number, 'x', toDateTime64('${ts}', 3, 'UTC') + number, '10.0.0.1', '10.0.0.9', 'app', 'SELECT 1', 'DB_SQL', 'syslog', 'Oracle' FROM numbers(${n})`);
  ins(day(5), 30); ins(day(4), 20); ins(day(0).replace(/ 09:/, ' 00:'), 5);
  chq(A, 'CREATE TABLE IF NOT EXISTS qs_e2e_marker (x UInt32) ENGINE = MergeTree ORDER BY x');
  chq(A, 'INSERT INTO qs_e2e_marker VALUES (4242)');
  log('A: 50 kesin + 5 bugünkü aktivite satırı ve işaret tablosu yazıldı');
  const bk = sh('docker', ['compose', 'exec', '-T', 'control-plane', './control-plane', '-run-backup', '--kind', 'all'], { cwd: A.work });
  const bkOut = JSON.parse(bk.stdout.trim().split('\n').pop() || '{}');
  log(`A: -run-backup → ok=${bkOut.ok} postgres=${bkOut.postgres?.status} clickhouse=${bkOut.clickhouse?.status} logs=${JSON.stringify({ days: bkOut.logs?.days, files: bkOut.logs?.files, rows: bkOut.logs?.rows, source: bkOut.logs?.source, error: bkOut.logs?.error })}`);
  if (!bkOut.ok || bkOut.logs?.days !== 2 || bkOut.logs?.rows !== 50 || bkOut.logs?.source !== 'clickhouse') throw new Error(`A yedeği beklenen gibi değil: ${bk.stdout.slice(-800)} ${bk.stderr.slice(-800)}`);
  const apiA = await login(ua, adminUser, adminPass);
  const ov = (await apiA('GET', '/assurance/backup/overview')).json;
  const check = (k) => (ov.checks || []).find((c) => c.key === k)?.status;
  log(`A: yedek ekranı: offsite_logs=${check('offsite_logs')} encryption=${check('encryption')} clickhouse=${check('clickhouse')} offsite=${check('offsite')} passphrase.default=${ov.passphrase?.default}`);
  if (check('offsite_logs') !== 'pass' || check('encryption') !== 'warn' || !ov.passphrase?.default || check('offsite') !== 'pass') throw new Error('A yedek ekranı beklenen gibi değil');
  const files = sh('find', [sftpPath, '-type', 'f']).stdout.trim().split('\n').map((f) => path.relative(sftpPath, f)).sort();
  log(`SFTP'deki dosyalar: ${files.join(', ')}`);
  if (!files.some((f) => /^postgres\/.*\.qsb$/.test(f)) || !files.some((f) => /^clickhouse\/.*\.qsc$/.test(f)) || files.filter((f) => /^logs\/d=\d{8}\/ch-1\.parquet\.qsb$/.test(f)).length !== 2 || !files.some((f) => /^keys\/.*\.json$/.test(f))) throw new Error('SFTP dosyaları eksik');
  for (const f of files.filter((x) => !x.endsWith('.json'))) {
    const head = fs.readFileSync(path.join(sftpPath, f)).subarray(0, 4).toString();
    if (head !== 'QSB1') throw new Error(`${f} şifreli değil (${head})`);
  }
  log('A: SFTP\'deki yedek ve log dosyalarının hepsi şifreli (QSB1)');
  const countA = Number(chq(A, 'SELECT count() FROM global_db_activity_logs'));

  // 3. Felaket: A tamamen silinir.
  sh('docker', ['compose', 'down', '-v', '--remove-orphans'], { cwd: A.work });
  A.down = true;
  fs.rmSync(A.work, { recursive: true, force: true });
  log(`A silindi (${countA} satır vardı); yalnız SFTP ve varsayılan parola kaldı`);

  // 4. Stack B: restore from backup (SFTP, password EMPTY)
  const B = { project: `qsbkb${tag}`, work: '' };
  B.work = cleanCopy(B.project);
  stacks.push(B);
  const [ub, ...rb] = await freePorts(7);
  const portsB = { ui: ub, api: rb[0], syslog: rb[1], kafka: rb[2], snmp: rb[3], clickhouseHttp: rb[4], clickhouseNative: rb[5] };
  page = await openWizard(B, ub);
  await page.waitForSelector(sel('install-mode-recover'), { timeout: 60000 });
  await page.click(sel('install-mode-recover'));
  await next(page); await stepIs(page, 'check'); await enabled(page); await next(page);
  await stepIs(page, 'backup');
  await page.click(sel('recover-source-sftp'));
  await setInput(page, sel('recover-sftpHost'), lan);
  await setInput(page, sel('recover-sftpPort'), sftpPort);
  await setInput(page, sel('recover-sftpUser'), SFTP_USER);
  await setInput(page, sel('recover-sftpPassword'), SFTP_PASS);
  await setInput(page, sel('recover-sftpPath'), sftpPath);
  await setInput(page, sel('recover-sftpHostKey'), fp);
  await page.click(sel('recover-check'));
  await page.waitForFunction(() => { const m = document.querySelector('[data-testid="recover-check-result"]'); return m && /ok|err/.test(m.className); }, { timeout: 180000 });
  log(`B: yedeği sına: ${await page.$eval(sel('recover-check-result'), (e) => e.textContent)}`);
  await page.screenshot({ path: path.join(SHOTS, 'b-backup.png'), fullPage: true });
  await enabled(page); await next(page);
  await stepIs(page, 'network'); await networkStep(page, portsB); await enabled(page); await next(page);
  await stepIs(page, 'components'); await componentsStep(page, false); await next(page);
  await stepIs(page, 'capacity'); await next(page);
  await stepIs(page, 'review');
  await runInstall(page, 'B');
  await handover(page, B);

  // The ClickHouse part is in the background: wait until the rows and the marker table come back.
  let countB = 0;
  let marker = '';
  for (let i = 0; i < 120; i++) {
    try { countB = Number(chq(B, 'SELECT count() FROM global_db_activity_logs')); marker = chq(B, "SELECT toString(sum(x)) FROM qs_e2e_marker"); } catch { /* tablo henüz yok */ }
    if (countB >= 50 && marker === '4242') break;
    await sleep(5000);
  }
  log(`B: aktivite satırı ${countB} (kesin günler 50), işaret ${marker || '—'}`);
  if (countB !== 50 || marker !== '4242') throw new Error('B: veri beklenen gibi dönmedi');
  const apiB = await login(ub, adminUser, adminPass);
  const st = (await apiB('GET', '/assurance/restore/status')).json;
  log(`B: geri yükleme durumu: ${JSON.stringify({ status: st.status, source: st.source, logs: st.logs, tables: st.tables_done?.length })}`);
  const ovB = (await apiB('GET', '/assurance/backup/overview')).json;
  log(`B: yedek yeri ${ovB.config?.method}, A'nın yöneticisiyle giriş başarılı`);
  if (ovB.config?.method !== 'sftp') throw new Error('B: yedek ayarı geri gelmedi');
  log('BAŞARILI');
  await teardown();
  process.exit(0);
})().catch(async (e) => {
  log(`HATA: ${e.message}`);
  await teardown();
  process.exit(1);
});
