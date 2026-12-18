// Install wizard server: access control, system check, install flow, switch to the front door, error and cancel paths.
// A fake docker is used (test/fixtures/shim/docker); real Docker is not touched.
//   node --test scripts/installer/test/

import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { Client, FAKE_BIN, httpRequest, makeSandbox, startWizard, validOptions } from './helpers.mjs';

const live = [];
afterEach(() => {
  while (live.length) {
    const fn = live.pop();
    try {
      fn();
    } catch {
      /* zaten kapalı */
    }
  }
});

async function boot(envExtra = {}, args = []) {
  const sandbox = await makeSandbox(envExtra);
  const wizard = await startWizard(sandbox, args);
  live.push(() => wizard.stop(), () => sandbox.cleanup());
  const login = await wizard.client.login(wizard.token);
  assert.equal(login.status, 200, `oturum açılamadı: ${login.text}`);
  return { sandbox, wizard, client: wizard.client };
}

const tcpOpen = (port) =>
  new Promise((resolve) => {
    const s = net.connect(port, '127.0.0.1');
    s.once('connect', () => { s.destroy(); resolve(true); });
    s.once('error', () => resolve(false));
  });

describe('erişim denetimi', () => {
  it('oturumsuz API 401 verir; yanlış jeton reddedilir; doğru jeton bir kez kullanılır; jeton URL\'de kabul edilmez', async () => {
    const sandbox = await makeSandbox();
    const wizard = await startWizard(sandbox);
    live.push(() => wizard.stop(), () => sandbox.cleanup());
    const anon = new Client(wizard.base);
    assert.equal((await anon.get('/api/preflight')).status, 401);
    assert.equal((await anon.raw('POST', '/api/session', { headers: { 'x-setup-token': 'x'.repeat(64) }, auth: false })).status, 401);
    assert.equal((await anon.raw('POST', '/api/session', { auth: false })).status, 401);
    assert.equal((await anon.get(`/healthz?token=${wizard.token}`)).status, 400, 'jeton sorgu dizesinde kabul edilmemeli');
    const ok = await anon.login(wizard.token);
    assert.equal(ok.status, 200);
    assert.match(ok.headers.get('set-cookie'), /HttpOnly/);
    assert.match(ok.headers.get('set-cookie'), /SameSite=Strict/);
    assert.equal(ok.headers.get('x-qubesight-installer'), '1');
    assert.match(ok.headers.get('content-security-policy'), /script-src 'self'/);
    const again = await new Client(wizard.base).login(wizard.token);
    assert.equal(again.status, 401, 'tek kullanımlık jeton ikinci kez geçmemeli');
    assert.equal(again.json.error, 'token_used');
    assert.equal((await anon.get('/api/session')).status, 200);
  });

  it('CSRF başlığı olmayan POST, farklı Origin ve yabancı Host reddedilir', async () => {
    const { wizard, client } = await boot();
    const noCsrf = await httpRequest(`${wizard.base}/api/install/cancel`, { method: 'POST', headers: { cookie: client.cookie, 'content-type': 'application/json' }, body: '{}', ca: wizard.certPem || undefined, fingerprint: wizard.fingerprint });
    assert.equal(noCsrf.status, 403);
    const badOrigin = await client.raw('POST', '/api/install/cancel', { headers: { origin: 'http://evil.example' } });
    assert.equal(badOrigin.status, 403);
    const notJson = await client.raw('POST', '/api/install/cancel', { headers: { 'content-type': 'text/plain' } });
    assert.equal(notJson.status, 403);
    // fetch (undici) does not allow changing the Host header; it is sent with a raw request (httpRequest).
    const rebind = await httpRequest(`${wizard.base}/api/session`, { headers: { host: 'evil.example', cookie: client.cookie }, ca: wizard.certPem || undefined, fingerprint: wizard.fingerprint });
    assert.equal(rebind.status, 421, 'bilinmeyen Host adı (DNS yeniden bağlama) reddedilmeli');
    assert.equal((await client.get('/healthz')).status, 200);
  });

  it('hatalı jeton denemeleri sınırlanır', async () => {
    const sandbox = await makeSandbox();
    const wizard = await startWizard(sandbox);
    live.push(() => wizard.stop(), () => sandbox.cleanup());
    const c = new Client(wizard.base);
    let last = 0;
    for (let i = 0; i < 12; i++) last = (await c.raw('POST', '/api/session', { headers: { 'x-setup-token': `bad${i}` }, auth: false })).status;
    assert.equal(last, 429);
    assert.equal((await c.login(wizard.token)).status, 429, 'sınır aşıldıysa doğru jeton da bir süre bekler');
  });

  it('arayüz dosyaları sunulur (güvenlik başlıklarıyla) ve üst dizine çıkılamaz', async () => {
    const { client } = await boot();
    const index = await client.get('/');
    assert.equal(index.status, 200);
    assert.match(index.headers.get('content-type'), /text\/html/);
    assert.equal(index.headers.get('cache-control'), 'no-store');
    assert.equal((await client.get('/web/app.js')).status, 200);
    assert.equal((await client.get('/web/%2e%2e/server.mjs')).status, 404);
    assert.equal((await client.get('/web/../server.mjs')).status, 404);
  });
});

describe('sistem kontrolü ve öneri', () => {
  it('Docker, Compose, port ve varsayılanlar raporlanır', async () => {
    const { client, wizard, sandbox } = await boot();
    const r = (await client.get('/api/preflight')).json;
    const byId = Object.fromEntries(r.checks.map((c) => [c.id, c]));
    assert.equal(byId.files.status, 'ok');
    assert.equal(byId.docker.status, 'ok');
    assert.equal(byId.compose.status, 'ok');
    assert.equal(byId.memory.status, 'ok');
    assert.equal(r.ok, true);
    assert.equal(r.defaults.ports.ui, sandbox.defaultPorts.UI_PORT);
    assert.equal(r.defaults.profiles.restore, true);
    assert.equal(r.existing.running, 0);
    assert.equal(r.installerPort, wizard.port);
  });

  it('.env yokken önceki kurulumdan kalma Docker volume\'ları ve veri dizinleri uyarı olarak bildirilir', async () => {
    const { client, sandbox } = await boot({ FAKE_DOCKER_VOLUMES: 'qubesight_metadata_pgdata qubesight_restore_mysql_data' });
    fs.mkdirSync(path.join(sandbox.dir, 'clickhouse_data'));
    fs.writeFileSync(path.join(sandbox.dir, 'clickhouse_data', 'x'), '1');
    const r = (await client.get('/api/preflight')).json;
    const vol = r.checks.find((c) => c.id === 'leftover_volumes');
    assert.equal(vol.status, 'warn');
    assert.equal(vol.params.count, 2);
    assert.match(vol.params.names, /metadata_pgdata/);
    assert.equal(r.checks.find((c) => c.id === 'leftover_data').status, 'warn');
    assert.equal(r.ok, true, 'uyarı kurulumu engellemez');
  });

  it('Docker daemon\'a ulaşılamıyorsa kurulum engellenir (neden belirtilir)', async () => {
    const { client } = await boot({ FAKE_DOCKER_FAIL: 'info' }, ['--skip-engine-check']);
    const r = (await client.get('/api/preflight')).json;
    const docker = r.checks.find((c) => c.id === 'docker');
    assert.equal(docker.status, 'fail');
    assert.equal(docker.params.reason, 'unreachable');
    assert.equal(r.ok, false);
  });

  it('ön koşul eksikse sihirbaz hiç açılmaz ve neyin nasıl kurulacağını yazar (Docker yok / çalışmıyor / Compose v2 yok)', async () => {
    const { spawn } = await import('node:child_process');
    const server = path.join(path.dirname(new URL(import.meta.url).pathname), '..', 'server.mjs');
    const runServer = (sandbox, env) => new Promise((resolve) => {
      const child = spawn(process.execPath, [server, '--json', '--no-open', '--port', '0', '--repo', sandbox.dir, '--lang', 'tr'], { env: { ...sandbox.env, ...env } });
      let out = '';
      let err = '';
      child.stdout.on('data', (c) => (out += c));
      child.stderr.on('data', (c) => (err += c));
      child.on('close', (code) => resolve({ code, out, err }));
    });
    const sandbox = await makeSandbox();
    live.push(() => sandbox.cleanup());
    const down = await runServer(sandbox, { FAKE_DOCKER_FAIL: 'info' });
    assert.equal(down.code, 1, down.err);
    assert.match(down.err, /ön koşullar eksik/);
    assert.match(down.err, /Docker Engine çalışmıyor/);
    assert.doesNotMatch(down.out, /^\{/m, 'sihirbaz hazır satırı yazılmamalı');
    const noCompose = await runServer(sandbox, { FAKE_DOCKER_FAIL: 'compose' });
    assert.equal(noCompose.code, 1, noCompose.err);
    assert.match(noCompose.err, /Docker Compose v2 eklentisi yok/);
    // PATH with the node binary only: the directory of node itself may also hold a real docker (/usr/bin on a distribution package), and then the wizard would start and the test would hang.
    const nodeOnly = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-node-only-'));
    live.push(() => fs.rmSync(nodeOnly, { recursive: true, force: true }));
    fs.symlinkSync(process.execPath, path.join(nodeOnly, 'node'));
    const noDocker = await runServer(sandbox, { PATH: nodeOnly });
    assert.equal(noDocker.code, 1, noDocker.err);
    assert.match(noDocker.err, /Docker Engine kurulu değil/);
  });

  it('podman (docker uyumluluk katmanı) Docker Engine gibi tanınır: sürüm, bellek ve çekirdek okunur', async () => {
    const { client } = await boot({ FAKE_DOCKER_PODMAN: '1', FAKE_DOCKER_MEM: String(32 * 1024 ** 3), FAKE_DOCKER_NCPU: '8' });
    const r = (await client.get('/api/preflight')).json;
    const byId = Object.fromEntries(r.checks.map((c) => [c.id, c]));
    assert.equal(byId.docker.status, 'ok', JSON.stringify(byId.docker));
    assert.equal(byId.memory.status, 'ok');
    assert.equal(byId.memory.params.gib, 32);
  });

  it('az bellek uyarı olarak bildirilir', async () => {
    const { client } = await boot({ FAKE_DOCKER_MEM: String(4 * 1024 ** 3) });
    const mem = (await client.get('/api/preflight')).json.checks.find((c) => c.id === 'memory');
    assert.equal(mem.status, 'warn');
    assert.equal(mem.params.gib, 4);
  });

  it('dolu bir port bildirilir; sihirbazın kendi portu UI portu olarak çakışma sayılmaz', async () => {
    const { client, wizard } = await boot();
    const busy = net.createServer();
    await new Promise((r) => busy.listen(0, '0.0.0.0', r));
    live.push(() => busy.close());
    const busyPort = busy.address().port;
    const out = (await client.post('/api/ports/check', { ports: { api: busyPort, ui: wizard.port } })).json.ports;
    assert.equal(out.api.free, false);
    assert.equal(out.ui.free, true);
    assert.equal(out.ui.handover, true);
  });

  it('beklenen TPS için ortam önerisi aynı modelden gelir; geçersiz girdi reddedilir', async () => {
    const { client } = await boot();
    const ok = await client.get('/api/sizing?eps=5000&path=syslog&mix=simple');
    assert.equal(ok.status, 200);
    assert.equal(ok.json.plan.eps, 5000);
    assert.equal(ok.json.plan.worker.replicas, 1);
    assert.ok(ok.json.plan.env.WORKER_CPUS);
    assert.equal((await client.get('/api/sizing?eps=0&path=syslog&mix=simple')).status, 400);
    assert.equal((await client.get('/api/sizing?eps=100&path=evil&mix=simple')).status, 400);
  });
});

describe('kurulum akışı', () => {
  it('geçersiz seçenekler 400 ile ve alan/kod listesiyle reddedilir', async () => {
    const { client } = await boot();
    const opts = await validOptions({ adminUser: 'a b', passwordMode: 'custom', adminPassword: 'short', publicHost: 'bad host', ports: { api: 70000 } });
    const res = await client.post('/api/install/start', opts);
    assert.equal(res.status, 400);
    const codes = {};
    for (const e of res.json.errors) (codes[e.field] ||= []).push(e.code);
    assert.deepEqual(codes.adminUser, ['admin_user_invalid']);
    assert.ok(codes.adminPassword.includes('password_short'));
    assert.deepEqual(codes.publicHost, ['host_invalid']);
    assert.deepEqual(codes['ports.api'], ['port_invalid']);
  });

  it('tam kurulum: aşamalar sırayla tamamlanır, parola üretilir ve günlükte görünmez, .env yazılır', async () => {
    const { client, sandbox } = await boot();
    const opts = await validOptions({ profiles: { restore: true, updater: false }, sizing: { tps: 5000, ingestPath: 'syslog', sqlProfile: 'simple', apply: true } });
    const start = await client.post('/api/install/start', opts);
    assert.equal(start.status, 202, start.text);
    const state = await client.waitPhase('succeeded');
    assert.deepEqual(state.stages.map((s) => `${s.id}:${s.state}`), ['checks:ok', 'config:ok', 'sizing:ok', 'ports:ok', 'build:ok', 'start:ok', 'health:ok', 'verify:ok']);
    assert.equal(state.deferGateway, false);
    assert.equal(state.result.admin_user, 'opsadmin');
    assert.equal(state.result.ui_url, `https://10.1.2.3:${opts.ports.ui}`);
    assert.equal(state.result.tls, 'on');
    assert.equal(state.result.gateway, 'running');
    assert.equal(state.result.admin_login, '200');
    const pw = state.result.adminPassword;
    assert.ok(pw && pw.length >= 20, 'üretilen parola dönmeli');
    assert.equal(state.result.adminPasswordGenerated, true);
    assert.ok(!JSON.stringify(state.lines).includes(pw), 'parola günlüğe sızmamalı');
    const env = sandbox.readEnv();
    assert.match(env, new RegExp(`^UI_PORT=${opts.ports.ui}$`, 'm'));
    assert.match(env, /^BOOTSTRAP_ADMIN_USER=opsadmin$/m);
    assert.ok(env.includes(`BOOTSTRAP_ADMIN_PASSWORD=${pw}`));
    assert.match(env, /^COMPOSE_PROFILES=restore,updater,minio$/m, 'soğuk depo seçimi gönderilmedi: yeni kurulumda varsayılan yerel MinIO');
    assert.match(env, /^EXPECTED_TPS=5000$/m);
    assert.ok(sandbox.ran('up_gateway'), 'ön kapı sihirbaz portu kullanmadığından hemen başlamalı');
    assert.ok(state.lines.some((l) => /docker compose|Container|#\d/.test(l.text)), 'derleme/başlatma çıktısı günlükte olmalı');
    // a second install in the same process can start when the previous one finishes (existing install)
    assert.equal((await client.get('/api/preflight')).json.existing.running > 0, true);
  });

  it('soğuk depo: harici depo seçimi .env\'ye yazılır; gizli anahtar günlükte, durumda ve varsayılanlarda görünmez', async () => {
    const { client, sandbox } = await boot();
    const secret = 'Harici-Gizli-0123/+=';
    const opts = await validOptions({ cold: { mode: 'external', hotDays: 21, coldYears: 3, bucket: 'qs-worm', endpoint: 'https://10.9.9.9:9100', secure: false, accessKey: 'qs-writer', secretKey: secret } });
    const start = await client.post('/api/install/start', opts);
    assert.equal(start.status, 202, start.text);
    const state = await client.waitPhase('succeeded');
    assert.equal(state.result.cold_mode, 'external');
    assert.equal(state.result.hot_days, '21');
    const env = sandbox.readEnv();
    for (const line of ['QUBESIGHT_COLD_MODE=external', 'QUBESIGHT_HOT_DAYS=21', 'QUBESIGHT_COLD_YEARS=3', 'QUBESIGHT_COLD_S3_BUCKET=qs-worm', 'QUBESIGHT_COLD_S3_ENDPOINT=10.9.9.9:9100', 'QUBESIGHT_COLD_S3_SECURE=true', 'QUBESIGHT_COLD_S3_ACCESS_KEY=qs-writer', `QUBESIGHT_COLD_S3_SECRET_KEY=${secret}`]) {
      assert.ok(env.split('\n').includes(line), `${line.split('=')[0]} .env'de beklenen değerde değil`);
    }
    assert.doesNotMatch(env, /^COMPOSE_PROFILES=.*minio/m, 'harici depoda MinIO açılmaz');
    assert.ok(!JSON.stringify(state).includes(secret), 'gizli anahtar durumda/günlükte görünmemeli');
    assert.ok(!sandbox.calls().includes(secret), 'gizli anahtar docker çağrılarına geçmemeli');
    const pre = (await client.get('/api/preflight')).json;
    assert.equal(pre.defaults.cold.mode, 'external');
    assert.equal(pre.defaults.cold.hasSecret, true);
    assert.ok(!JSON.stringify(pre).includes(secret), 'gizli anahtar tarayıcıya gönderilmemeli');
    // An invalid choice is rejected with field/code.
    const bad = await client.post('/api/install/start', await validOptions({ cold: { mode: 'external', hotDays: 3, coldYears: 5, endpoint: 'qubesight_minio:9000', accessKey: 'qs-writer', secretKey: '' } }));
    assert.equal(bad.status, 400);
    assert.deepEqual(bad.json.errors.map((e) => e.code).sort(), ['cold_endpoint_underscore', 'hot_days_invalid'], 'kayıtlı harici depoda gizli anahtar boş olabilir');
  });

  it('kendi parolasını seçen kullanıcıda parola .env\'e yazılır ve sonuçta döner', async () => {
    const { client, sandbox } = await boot();
    const opts = await validOptions({ passwordMode: 'custom', adminPassword: 'Benim-Parolam-2026!' });
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    const state = await client.waitPhase('succeeded');
    assert.equal(state.result.adminPassword, 'Benim-Parolam-2026!');
    assert.equal(state.result.adminPasswordGenerated, false);
    assert.ok(sandbox.readEnv().includes('BOOTSTRAP_ADMIN_PASSWORD=Benim-Parolam-2026!'));
  });

  it('çalışırken ikinci başlatma 409 verir; günlük artımlı okunur', async () => {
    const { client } = await boot({ FAKE_DOCKER_DELAY: '0.3' });
    const opts = await validOptions();
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    assert.equal((await client.post('/api/install/start', opts)).status, 409);
    const mid = (await client.get('/api/install/state?since=0')).json;
    assert.equal(mid.phase, 'running');
    const done = await client.waitPhase('succeeded', { since: mid.next });
    assert.ok(done.lines.every((l) => l.seq > mid.next), 'since sonrası yalnızca yeni satırlar gelmeli');
  });

  it('derleme hatası: aşama başarısız, ipucu kodu ve hata iletisi döner; yeniden denenince tamamlanır', async () => {
    const { client } = await boot({ FAKE_DOCKER_FAIL_ONCE: 'build' });
    const opts = await validOptions();
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    const failed = await client.waitPhase('failed');
    assert.equal(failed.error.stage, 'build');
    assert.equal(failed.error.hint, 'build_failed');
    assert.match(failed.error.message, /derleme|build/i);
    assert.equal(failed.stages.find((s) => s.id === 'build').state, 'fail');
    assert.equal(failed.stages.find((s) => s.id === 'start').state, 'pending');
    const retry = await client.post('/api/install/start', opts);
    assert.equal(retry.status, 202);
    const ok = await client.waitPhase('succeeded');
    assert.equal(ok.error, null);
  });

  it('dolu bir port kurulum başlamadan 409 ile bildirilir', async () => {
    const { client } = await boot();
    const busy = net.createServer();
    await new Promise((r) => busy.listen(0, '0.0.0.0', r));
    live.push(() => busy.close());
    const opts = await validOptions({ ports: { syslog: busy.address().port } });
    const res = await client.post('/api/install/start', opts);
    assert.equal(res.status, 409);
    assert.deepEqual(res.json.busy.map((b) => b.key), ['syslog']);
  });

  it('iptal: süreç grubu sonlandırılır, faz "cancelled" olur; sonra yeniden başlatılabilir', async () => {
    const { client, sandbox } = await boot({ FAKE_DOCKER_DELAY: '1' });
    const opts = await validOptions();
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    await new Promise((r) => setTimeout(r, 700));
    assert.equal((await client.post('/api/install/cancel')).status, 202);
    const cancelled = await client.waitPhase('cancelled', { timeout: 20000 });
    assert.equal(cancelled.error, null);
    assert.equal(sandbox.ran('up_gateway'), false);
    assert.equal((await client.post('/api/install/cancel')).status, 409, 'çalışmayan kurulum iptal edilemez');
  });

  it('var olan kurulumda (yönetici tanımlı) kullanıcı/parola yok sayılır ve parola gösterilmez', async () => {
    const { client, sandbox } = await boot();
    const first = await validOptions({ passwordMode: 'custom', adminPassword: 'Ilk-Parola-2026!' });
    assert.equal((await client.post('/api/install/start', first)).status, 202);
    await client.waitPhase('succeeded');
    const again = await validOptions({ adminUser: '', passwordMode: 'generate', ports: first.ports });
    const res = await client.post('/api/install/start', { ...again, adminUser: 'baskasi' });
    assert.equal(res.status, 202, res.text);
    const state = await client.waitPhase('succeeded');
    assert.equal(state.result.adminPassword, '', 'var olan yönetici için parola gösterilmemeli');
    assert.match(sandbox.readEnv(), /^BOOTSTRAP_ADMIN_USER=opsadmin$/m, 'yönetici adı değişmemeli');
  });
});

describe('ön kapıya geçiş (sihirbaz portu = arayüz portu)', () => {
  it('ön kapı ertelenir; geçişte sihirbaz portu bırakır, ön kapı başlar ve süreç kapanır', async () => {
    const { client, sandbox, wizard } = await boot();
    const opts = await validOptions();
    opts.ports.ui = wizard.port;
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    const state = await client.waitPhase('succeeded');
    assert.equal(state.deferGateway, true);
    assert.equal(state.result.gateway, 'deferred');
    assert.equal(state.stages.find((s) => s.id === 'gateway').state, 'pending');
    assert.equal(sandbox.ran('up_gateway'), false, 'ön kapı geçişten önce başlamamalı');
    assert.equal(state.handover, null);
    assert.equal((await client.post('/api/finish')).status, 409, 'ön kapı başlamadan sihirbaz kapatılamaz (ürün arayüzsüz kalırdı)');
  });

  it('POST /api/handover: port boşalır, ön kapı başlatılır, sihirbaz sıfır koduyla çıkar', async () => {
    const { client, sandbox, wizard } = await boot();
    const opts = await validOptions();
    opts.ports.ui = wizard.port;
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    await client.waitPhase('succeeded');
    assert.equal((await client.post('/api/handover')).status, 202);
    assert.equal((await client.post('/api/handover')).status, 409, 'geçiş sürerken ikinci istek reddedilmeli');
    const exit = await wizard.waitExit(20000);
    assert.equal(exit.code, 0);
    assert.ok(sandbox.ran('up_gateway'), 'ön kapı başlatılmış olmalı');
    assert.equal(await tcpOpen(wizard.port), false, 'sihirbaz kapandıktan sonra port boş olmalı');
    assert.ok(sandbox.calls().includes('compose up -d gateway'));
  });

  it('ön kapı başlamazsa sihirbaz portu geri alır, hata ipucuyla gösterilir ve yeniden denenebilir', async () => {
    const { client, sandbox, wizard } = await boot({ FAKE_DOCKER_FAIL_ONCE: 'gateway' });
    const opts = await validOptions();
    opts.ports.ui = wizard.port;
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    await client.waitPhase('succeeded');
    assert.equal((await client.post('/api/handover')).status, 202);
    // the wizard comes back and reports the error
    let st;
    for (let i = 0; i < 100; i++) {
      await new Promise((r) => setTimeout(r, 150));
      try {
        st = (await client.get('/api/install/state')).json;
        if (st && st.handover && st.handover.phase === 'failed') break;
      } catch {
        /* port geçici olarak kapalı */
      }
    }
    assert.equal(st.handover.phase, 'failed');
    assert.equal(st.handover.error.hint, 'port_in_use');
    assert.equal(wizard.exited(), null, 'sihirbaz kapanmamalı');
    assert.equal(sandbox.ran('up_gateway'), false);
    // yeniden dene
    assert.equal((await client.post('/api/handover')).status, 202);
    const exit = await wizard.waitExit(20000);
    assert.equal(exit.code, 0);
    assert.ok(sandbox.ran('up_gateway'));
  });

  it('kurulum bitmiş ama devredilmemişse ve kimse ilgilenmezse (boşta) sihirbaz ön kapıyı başlatıp kapanır', async () => {
    const sandbox = await makeSandbox({ QS_INSTALLER_IDLE_MS: '3000', QS_INSTALLER_IDLE_CHECK_MS: '300' });
    const wizard = await startWizard(sandbox);
    live.push(() => wizard.stop(), () => sandbox.cleanup());
    const client = wizard.client;
    assert.equal((await client.login(wizard.token)).status, 200);
    const opts = await validOptions();
    opts.ports.ui = wizard.port;
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    // Never polled, as if the page were closed: the install finishes, the silence threshold passes, the wizard starts the front door and exits.
    const exit = await wizard.waitExit(40000);
    assert.equal(exit.code, 0);
    assert.ok(sandbox.ran('up_control-plane') && sandbox.ran('up_ui'), 'kurulum tamamlanmış olmalı');
    assert.ok(sandbox.ran('up_gateway'), 'ürün arayüzsüz bırakılmamalı: ön kapı başlatılmış olmalı');
  });

  it('geçiş yalnızca ertelenmiş ve tamamlanmış kurulumda kullanılabilir', async () => {
    const { client } = await boot();
    assert.equal((await client.post('/api/handover')).status, 409);
    const opts = await validOptions();
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    await client.waitPhase('succeeded');
    assert.equal((await client.post('/api/handover')).status, 409, 'ön kapı ertelenmediyse geçiş yok');
  });
});

describe('yedekten dön (felaketten dönüş)', () => {
  // Fake docker: "yedek-parolasi-123" is the correct backup password (test/fixtures/shim/docker).
  const PASS = 'yedek-parolasi-123';
  const S3_SECRET = 'S3-Gizli-Anahtar-0123/+=';
  const recoverOpts = async (recover, over = {}) => {
    const { adminUser, passwordMode, adminPassword, ...common } = await validOptions(over);
    return { ...common, installMode: 'recover', adminUser: 'yok-sayilir', cold: { mode: 'off', hotDays: 30 }, backupPassphrase: 'yok-sayilir-0000', recover };
  };
  const minio = (over = {}) => ({ source: 'minio', endpoint: '10.0.0.9:9400', bucket: 'qs-worm', secure: true, accessKey: 'qs-reader', secretKey: S3_SECRET, passphrase: PASS, hotDays: 30, ...over });

  it('kilitli depodan: yedek açılır, servisler başlar, ayarlar ve son günler geri yüklenir; gizli değerler hiçbir yerde görünmez; geçici parola gösterilmez', async () => {
    const { client, sandbox } = await boot();
    const opts = await recoverOpts(minio());
    const start = await client.post('/api/install/start', opts);
    assert.equal(start.status, 202, start.text);
    assert.equal(start.json.mode, 'recover');
    const state = await client.waitPhase('succeeded');
    assert.deepEqual(state.stages.map((x) => `${x.id}:${x.state}`), ['checks:ok', 'config:ok', 'ports:ok', 'build:ok', 'restore_keys:ok', 'restore_plan:ok', 'cluster_rejoin:skip', 'start:ok', 'health:ok', 'restore_data:ok', 'verify:ok']);
    assert.equal(state.result.adminPassword, '', 'geçici yönetici parolası gösterilmez');
    const argv = state.lines.find((l) => l.src === 'sys' && l.text.startsWith('install.sh ')).text;
    assert.match(argv, / --restore-from minio --restore-endpoint 10\.0\.0\.9:9400 --restore-bucket qs-worm --restore-secure --restore-hot-days 30/);
    for (const flag of ['--admin-user', '--cold-mode', '--skip-backup-passphrase']) assert.ok(!argv.includes(flag), `${flag} gönderilmemeli`);
    const env = sandbox.readEnv();
    assert.match(env, /^GUARDIUM_SECRET_KEY=restoredsecret123$/m, 'kaynak sunucunun anahtarı .env\'de');
    assert.doesNotMatch(env, /^BOOTSTRAP_ADMIN_USER=yok-sayilir$/m);
    const fake = path.join(sandbox.dir, '.fake-docker');
    assert.match(fs.readFileSync(path.join(fake, 'disaster_print_args'), 'utf8'), /--source minio --endpoint 10\.0\.0\.9:9400 --bucket qs-worm --secure/);
    assert.match(fs.readFileSync(path.join(fake, 'disaster_restore_args'), 'utf8'), /--yes --background --source minio .*--hot-days 30/);
    assert.ok(!fs.existsSync(path.join(fake, 'backup_pass.stdin')), 'yeni yedek parolası belirlenmez');
    const everything = `${JSON.stringify(state)}\n${env}\n${sandbox.calls()}`;
    for (const secret of [PASS, S3_SECRET, 'yok-sayilir-0000']) assert.ok(!everything.includes(secret), `${secret} sızmamalı`);
    assert.ok(!JSON.stringify((await client.get('/api/preflight')).json).includes(PASS));
  });

  it('yanlış parola: "Yedek açılıyor" aşamasında durur, ipucu parolayı söyler, kaynak anahtarları yazılmaz; düzeltip yeniden deneyince tamamlanır', async () => {
    const { client, sandbox } = await boot();
    const bad = await recoverOpts(minio({ passphrase: 'yanlis-parola-000' }));
    assert.equal((await client.post('/api/install/start', bad)).status, 202);
    const failed = await client.waitPhase('failed');
    assert.equal(failed.error.stage, 'restore_keys');
    assert.equal(failed.error.hint, 'restore_passphrase');
    assert.equal(failed.stages.find((x) => x.id === 'start').state, 'pending', 'servisler başlatılmaz');
    assert.doesNotMatch(sandbox.readEnv(), /restoredsecret123/);
    assert.ok(!JSON.stringify(failed).includes('yanlis-parola-000'));
    const retry = await client.post('/api/install/start', { ...bad, recover: minio() });
    assert.equal(retry.status, 202, retry.text);
    const ok = await client.waitPhase('succeeded');
    assert.equal(ok.error, null);
    assert.match(sandbox.readEnv(), /^GUARDIUM_SECRET_KEY=restoredsecret123$/m);
  });

  it('"Yedeği sına": yedek baştan sona okunur (--describe, bu sunucunun adresleriyle); yanıt kümedeki yeri ve yedekteki kurulum ayarlarını taşır; sırlar argümanda yok', async () => {
    const version = fs.readFileSync(path.join(path.dirname(new URL(import.meta.url).pathname), '..', '..', '..', 'VERSION'), 'utf8').trim();
    const described = { ok: true, backup: 'postgres/qubesight-pg-20261027-100000.qsb', source_version: '2.0.4', source_schema: 40, known_schema: 40,
      cluster: { mode: 'rejoin', node: 'node-1', layout: 'install', address: '192.0.2.10' },
      settings: { public_host: '192.0.2.10', bind_public: '0.0.0.0', timezone: 'Europe/Istanbul', restore: true, ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouse_http: 8123, clickhouse_native: 9002 } } };
    const { client, sandbox } = await boot({ FAKE_DOCKER_IMAGES: `qubesight/control-plane:${version}`, FAKE_DOCKER_CHECK_JSON: JSON.stringify(described) });
    const res = await client.post('/api/recover/check', minio());
    assert.equal(res.status, 200, res.text);
    assert.equal(res.json.ok, true);
    assert.equal(res.json.cluster.mode, 'rejoin');
    assert.equal(res.json.settings.ports.syslog, 5140);
    const fake = path.join(sandbox.dir, '.fake-docker');
    const args = fs.readFileSync(path.join(fake, 'check_args'), 'utf8');
    assert.match(args, /-disaster-restore --check --describe --host-addrs [^-]*--source minio --endpoint 10\.0\.0\.9:9400 --bucket qs-worm --secure/);
    assert.equal(fs.readFileSync(path.join(fake, 'check_env'), 'utf8').trim(), 'pass=set sftp= s3=set', 'parola ve anahtar yalnız ortam değişkeniyle');
    assert.ok(!`${args}${sandbox.calls()}`.includes(PASS) && !`${args}${sandbox.calls()}`.includes(S3_SECRET), 'sırlar komut satırında görünmez');

    // Backup with a newer schema: said before the install.
    const newer = await boot({ FAKE_DOCKER_IMAGES: `qubesight/control-plane:${version}`,
      FAKE_DOCKER_CHECK_JSON: JSON.stringify({ ok: false, code: 'schema_newer', required_version: '2.0.9', message: 'en az 2.0.9 sürümünün kurulum paketi gerekir' }) });
    const r2 = await newer.client.post('/api/recover/check', minio());
    assert.equal(r2.json.ok, false);
    assert.equal(r2.json.code, 'schema_newer');
    assert.equal(r2.json.required_version, '2.0.9');
  });

  it('SFTP: bayraklar install.sh\'a, parola ortam değişkeniyle gider; geçersiz alanlar 400 ile alan/kod listesi döner', async () => {
    const { client, sandbox } = await boot();
    const fp = `SHA256:${'Q'.repeat(43)}`;
    const invalid = await client.post('/api/install/start', await recoverOpts({ source: 'sftp', sftpHost: 'yedek.local', sftpUser: 'qs', sftpPath: 'goreli/yol', sftpHostKey: 'MD5:aa', sftpPassword: '', passphrase: '', hotDays: 3 }));
    assert.equal(invalid.status, 400);
    assert.deepEqual(invalid.json.errors.map((e) => e.code).sort(), ['recover_host_key_invalid', 'recover_hot_days_invalid', 'recover_sftp_password_invalid', 'recover_sftp_path_invalid']);
    const opts = await recoverOpts({ source: 'sftp', sftpHost: 'yedek.local', sftpPort: 2222, sftpUser: 'qs', sftpPath: '/srv/qs-yedek', sftpHostKey: fp, sftpPassword: 'Sftp-Parola-99', passphrase: PASS, hotDays: null });
    assert.equal((await client.post('/api/install/start', opts)).status, 202);
    const state = await client.waitPhase('succeeded');
    const printArgs = fs.readFileSync(path.join(sandbox.dir, '.fake-docker', 'disaster_print_args'), 'utf8');
    assert.match(printArgs, new RegExp(`--source sftp --sftp-host yedek\\.local --sftp-port 2222 --sftp-user qs --sftp-path /srv/qs-yedek --sftp-host-key ${fp.replace('+', '\\+')}`));
    assert.doesNotMatch(fs.readFileSync(path.join(sandbox.dir, '.fake-docker', 'disaster_restore_args'), 'utf8'), /--hot-days/, 'boş = yedekteki değer');
    assert.ok(!`${JSON.stringify(state)}${sandbox.calls()}${sandbox.readEnv()}`.includes('Sftp-Parola-99'));
  });

  // SEC-02 #12: on restore into the cluster the product SSH key in the backup is added only with the fingerprint approved in the wizard (install.sh
  // --trust-backup-ssh-key). getent is put at the head of PATH with a fake root home directory: the key can be written only there.
  it('kümeye geri katılım: onaylanan parmak izi install.sh\'a gider, anahtar yalnız aynıysa eklenir; onaysız ya da farklıysa kurulum durur', async () => {
    const { spawnSync } = await import('node:child_process');
    const os = await import('node:os');
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-trust-srv-'));
    live.push(() => fs.rmSync(dir, { recursive: true, force: true }));
    const keyOf = (name) => {
      assert.equal(spawnSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-C', 'qubesight-cluster', '-f', path.join(dir, name)]).status, 0);
      return { pub: fs.readFileSync(path.join(dir, `${name}.pub`), 'utf8').trim(), fp: spawnSync('ssh-keygen', ['-lf', path.join(dir, `${name}.pub`)], { encoding: 'utf8' }).stdout.split(' ')[1] };
    };
    const real = keyOf('k1');
    const other = keyOf('k2');
    const home = path.join(dir, 'root');
    const bin = path.join(dir, 'bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(path.join(bin, 'getent'), `#!/bin/sh\nprintf 'root:x:0:0::%s:/bin/sh\\n' '${home}'\n`, { mode: 0o755 });
    const plan = path.join(dir, 'plan');
    fs.writeFileSync(plan, `${['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', `QS_PLAN_PUBKEY_B64=${Buffer.from(real.pub).toString('base64')}`,
      'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40'].join('\n')}\n`);
    const keys = () => { try { return fs.readFileSync(path.join(home, '.ssh', 'authorized_keys'), 'utf8'); } catch { return ''; } };
    const attempt = async (trustProductKey) => {
      const { client } = await boot({ FAKE_DOCKER_PLAN_FILE: plan, PATH: `${bin}:${FAKE_BIN}:${process.env.PATH}` });
      const start = await client.post('/api/install/start', await recoverOpts(minio({ trustProductKey })));
      assert.equal(start.status, 202, start.text);
      const state = await client.waitPhase(['succeeded', 'failed']);
      const argv = state.lines.find((l) => l.src === 'sys' && l.text.startsWith('install.sh ')).text;
      return { state, argv };
    };
    for (const trust of ['', other.fp]) {
      const { state, argv } = await attempt(trust);
      assert.equal(state.phase, 'failed', trust);
      assert.equal(state.error.stage, 'restore_plan');
      assert.equal(argv.includes('--trust-backup-ssh-key'), Boolean(trust), argv);
      assert.equal(keys(), '', `anahtar eklenmemeli (${trust || 'onay yok'})`);
    }
    const ok = await attempt(real.fp);
    assert.equal(ok.state.phase, 'succeeded', JSON.stringify(ok.state.error));
    assert.ok(ok.argv.includes(`--trust-backup-ssh-key ${real.fp}`), ok.argv);
    assert.equal(keys().trim(), real.pub);
  });

  // SEC-02 review: in an online install "Test the backup" cannot read the backup (the control-plane image is not built yet: no_image), the fingerprint cannot be shown on the summary
  // screen. install.sh leaves the question to the progress screen; the operator approves or rejects the fingerprint they see there.
  it('çevrimiçi kurulum (imaj yok): parmak izi kurulum sırasında sorulur; yalnız onaylanırsa anahtar eklenir ve geri katılım sürer', async () => {
    const { spawnSync } = await import('node:child_process');
    const os = await import('node:os');
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-trust-live-'));
    live.push(() => fs.rmSync(dir, { recursive: true, force: true }));
    const keyOf = (name) => {
      assert.equal(spawnSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-C', 'qubesight-cluster', '-f', path.join(dir, name)]).status, 0);
      return { pub: fs.readFileSync(path.join(dir, `${name}.pub`), 'utf8').trim(), fp: spawnSync('ssh-keygen', ['-lf', path.join(dir, `${name}.pub`)], { encoding: 'utf8' }).stdout.split(' ')[1] };
    };
    const real = keyOf('k1');
    const other = keyOf('k2');
    const home = path.join(dir, 'root');
    const bin = path.join(dir, 'bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(path.join(bin, 'getent'), `#!/bin/sh\nprintf 'root:x:0:0::%s:/bin/sh\\n' '${home}'\n`, { mode: 0o755 });
    const plan = path.join(dir, 'plan');
    fs.writeFileSync(plan, `${['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', `QS_PLAN_PUBKEY_B64=${Buffer.from(real.pub).toString('base64')}`,
      'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40'].join('\n')}\n`);
    const keys = () => { try { return fs.readFileSync(path.join(home, '.ssh', 'authorized_keys'), 'utf8'); } catch { return ''; } };
    const waitConfirm = async (client) => {
      const deadline = Date.now() + 30000;
      while (Date.now() < deadline) {
        const st = (await client.get('/api/install/state?since=0')).json;
        if (st.confirm || st.phase !== 'running') return st;
        await new Promise((r) => setTimeout(r, 100));
      }
      throw new Error('onay sorusu beklenirken zaman aşımı');
    };
    const attempt = async (answer) => {
      const { client, wizard } = await boot({ FAKE_DOCKER_PLAN_FILE: plan, PATH: `${bin}:${FAKE_BIN}:${process.env.PATH}` });
      const check = await client.post('/api/recover/check', minio());
      assert.equal(check.json.code, 'no_image', 'çevrimiçi kurulumda sınama imajsızdır');
      assert.equal((await client.post('/api/install/confirm', { fingerprint: real.fp, accept: true })).status, 409, 'kurulum yokken onay yok');
      const start = await client.post('/api/install/start', await recoverOpts(minio({ profileFallback: true })));
      assert.equal(start.status, 202, start.text);
      const asked = await waitConfirm(client);
      assert.equal(asked.phase, 'running', JSON.stringify(asked.error));
      assert.deepEqual(asked.confirm, { kind: 'product_key', mode: 'rejoin', fingerprint: real.fp, comment: 'qubesight-cluster' });
      // A malformed answer, a request without CSRF and a fingerprint other than the one on screen are not accepted; the question waits.
      assert.equal((await client.post('/api/install/confirm', { fingerprint: real.fp, accept: 'evet' })).status, 400);
      const noCsrf = await httpRequest(`${wizard.base}/api/install/confirm`, { method: 'POST', headers: { cookie: client.cookie, 'content-type': 'application/json' },
        body: JSON.stringify({ fingerprint: real.fp, accept: true }), ca: wizard.certPem || undefined, fingerprint: wizard.fingerprint });
      assert.equal(noCsrf.status, 403);
      const mismatch = await client.post('/api/install/confirm', { fingerprint: other.fp, accept: true });
      assert.equal(mismatch.status, 409);
      assert.equal(mismatch.json.error, 'fingerprint_mismatch');
      assert.equal(keys(), '', 'yanıttan önce anahtar eklenmemeli');
      assert.equal((await client.post('/api/install/confirm', { fingerprint: real.fp, accept: answer })).status, 200);
      const state = await client.waitPhase(['succeeded', 'failed']);
      assert.equal(state.confirm, null);
      return state;
    };
    const no = await attempt(false);
    assert.equal(no.phase, 'failed');
    assert.equal(no.error.stage, 'restore_plan');
    assert.equal(keys(), '', 'reddedilen anahtar eklenmemeli');
    const yes = await attempt(true);
    assert.equal(yes.phase, 'succeeded', JSON.stringify(yes.error));
    assert.equal(keys().trim(), real.pub);
  });
});

describe('başlatıcı', () => {
  it('--json hazır satırını yazar ve --port 0 ile sistemin seçtiği portu kullanır', async () => {
    const sandbox = await makeSandbox();
    const wizard = await startWizard(sandbox);
    live.push(() => wizard.stop(), () => sandbox.cleanup());
    assert.ok(wizard.port > 0);
    assert.match(wizard.token, /^[0-9a-f]{64}$/);
    assert.equal((await wizard.client.get('/healthz')).status, 200);
    assert.equal(wizard.ready.scheme, 'https');
    assert.match(wizard.fingerprint, /^([0-9A-F]{2}:){31}[0-9A-F]{2}$/);
  });

  it('bilinmeyen seçenek 2 koduyla çıkar; --help yardımı yazar', async () => {
    const { spawnSync } = await import('node:child_process');
    const path = await import('node:path');
    const url = await import('node:url');
    const server = path.join(path.dirname(url.fileURLToPath(import.meta.url)), '..', 'server.mjs');
    const bad = spawnSync(process.execPath, [server, '--nope'], { encoding: 'utf8' });
    assert.equal(bad.status, 2);
    const help = spawnSync(process.execPath, [server, '--help', '--lang', 'tr'], { encoding: 'utf8' });
    assert.equal(help.status, 0);
    assert.match(help.stdout, /npm run setup/);
  });
});
