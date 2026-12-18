// Unit tests: access control (token/session/CSRF/Host), option validation, install.sh flag mapping, output parsing, error hints, .env defaults.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { chooseHost } from '../server.mjs';
import { localAddresses, localDesktopAvailable, parseArgs } from '../lib/config.mjs';
import { parseEnv, readDefaults } from '../lib/envfile.mjs';
import { InstallRunner, buildInstallArgs, hintFor, stagePlan, wantsLiveConfirm } from '../lib/runner.mjs';
import { COOKIE_NAME, createSecurity, hostnameOf, normalizeRemote } from '../lib/security.mjs';
import { generatePassword, passwordIssues, validateOptions } from '../lib/validate.mjs';
import { FAKE_BIN } from './helpers.mjs';

const fakeReq = (headers = {}, remote = '10.0.0.5') => ({ headers, socket: { remoteAddress: remote } });
const cookieOf = (setCookie) => setCookie.split(';')[0];

describe('security', () => {
  it('jeton bir kez, süresi içinde ve doğru olarak geçer; oturum çerezle ve sabitlenen adresle doğrulanır', () => {
    let now = 1_000_000;
    const sec = createSecurity({ now: () => now, allowedHosts: ['localhost'] });
    assert.equal(sec.tokenState(), 'valid');
    assert.equal(sec.exchange('', '10.0.0.5').error, 'token_required');
    assert.equal(sec.exchange('yanlis', '10.0.0.5').error, 'token_invalid');
    const ok = sec.exchange(sec.token, '::ffff:10.0.0.5');
    assert.equal(ok.ok, true);
    assert.match(ok.cookie, new RegExp(`^${COOKIE_NAME}=[0-9a-f]{64}; Path=/; Max-Age=\\d+; HttpOnly; SameSite=Strict$`));
    assert.equal(sec.tokenState(), 'used');
    assert.equal(sec.exchange(sec.token, '10.0.0.5').error, 'token_used');
    const good = fakeReq({ cookie: cookieOf(ok.cookie) }, '10.0.0.5');
    assert.equal(sec.authenticate(good).ok, true);
    assert.equal(sec.authenticate(fakeReq({ cookie: cookieOf(ok.cookie) }, '10.0.0.99')).error, 'client_mismatch', 'başka adresten çerez kullanılamaz');
    assert.equal(sec.authenticate(fakeReq({ cookie: `${COOKIE_NAME}=${'0'.repeat(64)}` })).error, 'unauthorized');
    assert.equal(sec.authenticate(fakeReq({})).error, 'unauthorized');
    now += 7 * 60 * 60 * 1000;
    assert.equal(sec.authenticate(good).error, 'session_expired');
  });

  it('jetonun 15 dakikası dolunca değişim reddedilir', () => {
    let now = 5_000;
    const sec = createSecurity({ now: () => now });
    now += 16 * 60 * 1000;
    assert.equal(sec.tokenState(), 'expired');
    assert.equal(sec.exchange(sec.token, '1.2.3.4').error, 'token_expired');
  });

  it('CSRF: başlık eşleşmeli, Origin Host ile aynı olmalı, içerik türü JSON olmalı', () => {
    const sec = createSecurity({});
    const ok = sec.exchange(sec.token, '10.0.0.5');
    const base = { cookie: cookieOf(ok.cookie), host: 'localhost:3000', 'content-type': 'application/json', 'x-qs-csrf': ok.csrf };
    assert.equal(sec.csrfOk(fakeReq(base)), true);
    assert.equal(sec.csrfOk(fakeReq({ ...base, 'x-qs-csrf': 'x' })), false);
    assert.equal(sec.csrfOk(fakeReq({ ...base, origin: 'http://localhost:3000' })), true);
    assert.equal(sec.csrfOk(fakeReq({ ...base, origin: 'http://evil.example' })), false);
    assert.equal(sec.csrfOk(fakeReq({ ...base, 'content-type': 'text/plain' })), false);
  });

  it('Host denetimi: yalnızca izin verilen adlar; bağlantı noktası yok sayılır', () => {
    const sec = createSecurity({ allowedHosts: ['localhost', '10.0.0.5', '[::1]'] });
    assert.equal(sec.hostAllowed('localhost:3000'), true);
    assert.equal(sec.hostAllowed('10.0.0.5:3000'), true);
    assert.equal(sec.hostAllowed('[::1]:3000'), true);
    assert.equal(sec.hostAllowed('evil.example'), false);
    assert.equal(sec.hostAllowed(''), false);
    assert.equal(hostnameOf('Example.COM:8080'), 'example.com');
    assert.equal(normalizeRemote('::ffff:1.2.3.4'), '1.2.3.4');
  });

  it('hatalı deneme sınırı 429 verir', () => {
    const sec = createSecurity({});
    let last;
    for (let i = 0; i < 10; i++) last = sec.exchange(`x${i}`, '9.9.9.9');
    assert.equal(last.status, 429);
    assert.equal(sec.exchange(sec.token, '8.8.8.8').ok, true, 'başka adresin denemesi etkilenmez');
  });
});

describe('validate', () => {
  const ok = () => ({
    adminUser: 'admin', passwordMode: 'generate', publicHost: '10.0.0.5', bindPublic: '0.0.0.0', timezone: 'Europe/Istanbul',
    ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouseHttp: 8123, clickhouseNative: 9002 },
    profiles: { restore: true, updater: true, minio: false }, sizing: { tps: 5000, ingestPath: 'kafka', sqlProfile: 'heavy', apply: false }, build: true,
  });

  it('geçerli seçenekler normalleştirilir', () => {
    const r = validateOptions(ok());
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.deepEqual(r.value.sizing, { tps: 5000, ingestPath: 'kafka', sqlProfile: 'heavy', apply: false });
    assert.equal(r.value.passwordMode, 'generate');
  });

  it('parola kuralları: uzunluk, sınıf sayısı ve .env için yasak karakterler', () => {
    assert.deepEqual(passwordIssues('Benim-Parolam-2026!'), []);
    assert.ok(passwordIssues('kisa').includes('password_short'));
    assert.ok(passwordIssues('hepsikucukharfler').includes('password_weak'));
    assert.ok(passwordIssues('Bosluk Iceren 2026!').includes('password_chars'));
    for (const c of ['$', '#', '"', "'", '`', '\\']) assert.ok(passwordIssues(`Parola-2026!${c}x`).includes('password_chars'), c);
    for (let i = 0; i < 50; i++) assert.deepEqual(passwordIssues(generatePassword()), [], 'üretilen parola kuralları sağlamalı');
    assert.notEqual(generatePassword(), generatePassword());
  });

  it('var olan yönetici varsa kullanıcı/parola doğrulanmaz', () => {
    const r = validateOptions({ ...ok(), adminUser: '??', passwordMode: 'custom', adminPassword: 'x' }, { existingAdmin: true });
    assert.equal(r.ok, true);
    assert.equal(r.value.passwordMode, 'existing');
  });

  it('port, adres, TPS ve saat dilimi hataları alan adıyla bildirilir; aynı protokolde yinelenen port reddedilir', () => {
    const bad = ok();
    bad.ports.api = 99999;
    bad.ports.kafka = 5140; // same as syslog (both TCP)
    bad.publicHost = 'kötü adres';
    bad.bindPublic = '999.1.1.1';
    bad.sizing.tps = 0;
    bad.timezone = 'Europe/Is tanbul';
    const r = validateOptions(bad);
    const fields = r.errors.map((e) => e.field).sort();
    assert.deepEqual(fields, ['bindPublic', 'ports.api', 'ports.kafka', 'ports.syslog', 'publicHost', 'sizing.tps', 'timezone'].sort());
    const udp = ok();
    udp.ports.snmp = 5140; // UDP: does not conflict with syslog (TCP)
    assert.equal(validateOptions(udp).ok, true);
  });
});

describe('runner', () => {
  const value = {
    adminUser: 'ops', passwordMode: 'generate', adminPassword: '', publicHost: '10.0.0.5', bindPublic: '0.0.0.0', timezone: 'UTC',
    ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouseHttp: 8123, clickhouseNative: 9002 },
    profiles: { restore: true, updater: false, minio: true }, sizing: { tps: 2000, ingestPath: 'syslog', sqlProfile: 'simple', apply: false }, build: false,
  };

  it('seçenekler install.sh bayraklarına çevrilir; parola argüman olarak geçmez', () => {
    const args = buildInstallArgs(value, { deferGateway: true });
    assert.deepEqual(args.slice(0, 4), ['--yes', '--progress', '--public-host', '10.0.0.5']);
    for (const a of ['--admin-user', 'ops', '--with-restore', '--with-updater', '--with-minio', '--expected-tps', '2000', '--no-apply-sizing', '--no-build', '--defer-gateway', 'UI_PORT=3000', 'SNMP_TRAP_PORT=162', 'BIND_PUBLIC=0.0.0.0', 'TZ=UTC']) assert.ok(args.includes(a), a);
    assert.ok(!args.some((a) => /parola|password/i.test(a)));
    const existing = buildInstallArgs({ ...value, passwordMode: 'existing', sizing: { tps: null } }, {});
    assert.ok(!existing.includes('--admin-user'));
    assert.ok(!existing.includes('--expected-tps') && !existing.includes('--defer-gateway'));
  });

  it('sihirbazın dili ürünün varsayılan dili olarak --language ile geçer (yalnız yeni kurulumda gönderilir; 2.0.108)', () => {
    const en = buildInstallArgs({ ...value, language: 'en' });
    assert.equal(en[en.indexOf('--language') + 1], 'en');
    assert.ok(!buildInstallArgs({ ...value, language: '' }).includes('--language'));
    const app = fs.readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
    assert.match(app, /language: S\.pre && S\.pre\.defaults && S\.pre\.defaults\.envExists \? '' : getLang\(\)/);
  });

  it('sanal IP --vip ile geçer; alan boşaltıldıysa --no-vip; aşama planına eklenir', () => {
    const withVip = buildInstallArgs({ ...value, vip: '10.0.0.200/24' });
    assert.equal(withVip[withVip.indexOf('--vip') + 1], '10.0.0.200/24');
    assert.ok(buildInstallArgs({ ...value, vip: '', vipClear: true }).includes('--no-vip'));
    assert.ok(!buildInstallArgs(value).some((a) => /vip/.test(a)));
    assert.deepEqual(stagePlan({ ...value, vip: '10.0.0.200/24' }, false), ['checks', 'config', 'sizing', 'ports', 'start', 'health', 'vip', 'verify']);
  });

  it('gömülü dil modeli: --with-assistant / --no-assistant; seçim yoksa bayrak yok; model aşaması yalnız açıkken', () => {
    const on = { ...value, profiles: { ...value.profiles, assistant: true } };
    const off = { ...value, profiles: { ...value.profiles, assistant: false } };
    assert.ok(buildInstallArgs(on).includes('--with-assistant'));
    assert.ok(buildInstallArgs(off).includes('--no-assistant'));
    assert.ok(!buildInstallArgs(value).some((a) => /assistant/.test(a)), 'seçim yoksa var olan kurulumun seçimi değişmemeli');
    assert.ok(stagePlan(on, false).includes('assistant_model'));
    assert.ok(stagePlan(on, false).indexOf('assistant_model') > stagePlan(on, false).indexOf('health'));
    assert.ok(!stagePlan(off, false).includes('assistant_model'));
    assert.equal(validateOptions({ ...value, ports: { ...value.ports }, profiles: { restore: true } }).value.profiles.assistant, null);
    assert.equal(validateOptions({ ...value, ports: { ...value.ports }, profiles: { assistant: true } }).value.profiles.assistant, true);
  });

  it('sanal IP doğrulanır: biçim, sunucunun kendi adresi, bütün adreslere bağlama', () => {
    const base = { ...value, ports: { ...value.ports } };
    const codes = (o) => validateOptions(o).errors.filter((e) => e.field === 'vip').map((e) => e.code);
    assert.deepEqual(codes({ ...base, vip: '10.0.0.300' }), ['vip_invalid']);
    assert.deepEqual(codes({ ...base, vip: '10.0.0.200/31' }), ['vip_invalid']);
    assert.deepEqual(codes({ ...base, vip: '10.0.0.5/24' }), ['vip_self']);
    assert.deepEqual(codes({ ...base, vip: '10.0.0.200/24', bindPublic: '127.0.0.1' }), ['vip_bind']);
    const ok = validateOptions({ ...base, vip: ' 10.0.0.200/24 ' });
    assert.deepEqual(ok.errors.filter((e) => e.field === 'vip'), []);
    assert.equal(ok.value.vip, '10.0.0.200/24');
  });

  it('aşama planı seçeneklere göre kurulur', () => {
    assert.deepEqual(stagePlan(value, true), ['checks', 'config', 'sizing', 'ports', 'start', 'health', 'verify', 'gateway']);
    assert.deepEqual(stagePlan({ ...value, build: true, sizing: { tps: null } }, false), ['checks', 'config', 'ports', 'build', 'start', 'health', 'verify']);
  });

  it('hata ipuçları tipik Docker/ağ/disk iletilerinden çıkarılır', () => {
    const cases = {
      port_in_use: ['Bind for 0.0.0.0:3000 failed: port is already allocated', 'Şu portlar başka bir süreç tarafından kullanılıyor: UI_PORT(3000/tcp)'],
      disk_full: ['write /var/lib/docker/x: no space left on device'],
      docker_permission: ['permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: Got permission denied'],
      pull_denied: ['pull access denied for qubesight/ui', 'toomanyrequests: You have reached your pull rate limit'],
      network: ['Get "https://registry-1.docker.io/v2/": net/http: TLS handshake timeout'],
      dns: ['dial tcp: lookup registry-1.docker.io: no such host', 'Temporary failure in name resolution'],
      out_of_memory: ['process killed: out of memory', 'exit code: 137'],
      container_name: ['Conflict. The container name "/qubesight_clickhouse" is already in use by container abc'],
      unhealthy: ['Süre doldu; hazır olmayan servisler: clickhouse=starting'],
      build_failed: ['docker compose build başarısız (yukarıdaki derleme çıktısına bakın)', 'failed to solve: process did not complete successfully'],
      generic: ['bilinmeyen bir şey oldu'],
    };
    for (const [hint, samples] of Object.entries(cases)) for (const s of samples) assert.equal(hintFor(s), hint, s);
  });

  it('bağlantı adresleri konteyner köprülerini (podman/CNI, Docker, libvirt) içermez; LAN ve Tailscale kalır', () => {
    const v4 = (address) => [{ family: 'IPv4', internal: false, address }];
    const got = localAddresses({
      lo: [{ family: 'IPv4', internal: true, address: '127.0.0.1' }],
      tailscale0: v4('100.64.0.7'),
      'cni-podman1': v4('10.89.0.1'), 'cni-podman2': v4('10.89.1.1'), 'cni-podman3': v4('10.89.2.1'),
      podman0: v4('10.88.0.1'), docker0: v4('172.17.0.1'), 'br-3f2a9c1d0e4b': v4('172.18.0.1'), virbr0: v4('192.168.122.1'),
      eth0: v4('192.0.2.10'),
    });
    assert.deepEqual(got, [{ name: 'eth0', address: '192.0.2.10' }, { name: 'tailscale0', address: '100.64.0.7' }]);
  });

  it('günlük tarayıcı kapansa da kalsın diye sunucuda dosyaya da (maskelenmiş, yalnız sahibine açık) yazılır', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-log-'));
    const logFile = path.join(dir, 'install.log');
    const runner = new InstallRunner({ repo: dir, installScript: '/dev/null', logFile });
    runner.secrets = ['Gizli-Parola-1!'];
    runner.feed(Buffer.from('dial tcp 192.0.2.183:9400: i/o timeout\nparola Gizli-Parola-1!\n##QS stage checks start\n'), 'err');
    const body = fs.readFileSync(logFile, 'utf8');
    assert.match(body, /err dial tcp 192\.0\.2\.183:9400: i\/o timeout/);
    assert.match(body, /parola ••••••••/);
    assert.ok(!body.includes('Gizli-Parola-1!'), 'gizli değer dosyaya yazılmamalı');
    assert.equal(fs.statSync(logFile).mode & 0o777, 0o600);
    const ro = new InstallRunner({ repo: dir, installScript: '/dev/null', logFile: path.join(dir, 'yok', 'install.log') });
    ro.feed(Buffer.from('satır\n'), 'out');
    assert.equal(ro.logs.length, 1, 'dosya yazılamazsa kurulum günlüğü bellekte sürer');
    fs.rmSync(dir, { recursive: true, force: true });
  });

  it('##QS satırları aşamaları, ayrıntıyı ve sonucu günceller; parola çıktıda maskelenir; ANSI ve \\r ayıklanır', () => {
    const runner = new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null' });
    runner.state.stages = stagePlan({ ...value, build: true }, false).map((id) => ({ id, state: 'pending', detail: '', startedAt: null, endedAt: null }));
    runner.secrets = ['Gizli-Parola-1!'];
    runner.feed(Buffer.from('##QS stage checks start\n##QS stage checks ok\r\n##QS stage build start\n\u001b[32m[kurulum]\u001b[0m derleniyor Gizli-Parola-1!\n#4 [ui] RUN npm ci\r#5 done\n##QS detail build adım 3/9\n'), 'out');
    assert.equal(runner.stage('checks').state, 'ok');
    assert.equal(runner.stage('build').state, 'running');
    assert.equal(runner.stage('build').detail, 'adım 3/9');
    const texts = runner.logs.map((l) => l.text);
    assert.ok(texts.includes('[kurulum] derleniyor ••••••••'), texts.join('|'));
    assert.ok(texts.includes('#4 [ui] RUN npm ci') && texts.includes('#5 done'), '\\r satır ayırıcıdır');
    runner.feed(Buffer.from('##QS result ui_url=http://h:3000 admin_login=200 gateway=running\n##QS stage build fail docker compose build başarısız'), 'out');
    runner.feed(Buffer.from('\n'), 'out');
    assert.equal(runner.state.result.ui_url, 'http://h:3000');
    assert.equal(runner.stage('build').state, 'fail');
    assert.equal(runner.lastFail, 'docker compose build başarısız');
    assert.equal(runner.logs.every((l) => !l.text.startsWith('##QS')), true, 'işaret satırları günlüğe girmez');
  });
});

describe('config', () => {
  it('seçenekler ayrıştırılır; hatalı değerler reddedilir', () => {
    const o = parseArgs(['--port', '3100', '--host', '0.0.0.0', '--no-open', '--lang', 'en', '--allow-host', 'Setup.Example', '--local-only'], {});
    assert.equal(o.port, 3100);
    assert.equal(o.host, '0.0.0.0');
    assert.equal(o.open, false);
    assert.equal(o.lang, 'en');
    assert.deepEqual(o.allowHosts, ['setup.example']);
    assert.equal(o.localOnly, true);
    assert.throws(() => parseArgs(['--port', '99999'], {}), /--port/);
    assert.throws(() => parseArgs(['--lang', 'de'], {}), /--lang/);
    assert.throws(() => parseArgs(['--port'], {}), /değer/);
    assert.deepEqual(parseArgs(['--nope'], {}).unknown, ['--nope']);
    assert.equal(parseArgs([], { LANG: 'tr_TR.UTF-8' }).lang, 'tr');
    assert.equal(parseArgs([], { LANG: 'en_US.UTF-8' }).lang, 'en');
  });

  it('varsayılan adres: masaüstünde loopback, SSH/başsız sunucuda tüm arayüzler; --local-only ve --host önceliklidir', () => {
    assert.equal(localDesktopAvailable({}, 'darwin'), true);
    assert.equal(localDesktopAvailable({ SSH_CONNECTION: '1.2.3.4 1 5.6.7.8 22' }, 'darwin'), false);
    assert.equal(localDesktopAvailable({}, 'linux'), false);
    assert.equal(localDesktopAvailable({ DISPLAY: ':0' }, 'linux'), true);
    assert.equal(chooseHost({ host: null, localOnly: false }, {}, 'darwin'), '127.0.0.1');
    assert.equal(chooseHost({ host: null, localOnly: false }, { SSH_CONNECTION: 'x' }, 'linux'), '0.0.0.0');
    assert.equal(chooseHost({ host: null, localOnly: true }, { SSH_CONNECTION: 'x' }, 'linux'), '127.0.0.1');
    assert.equal(chooseHost({ host: '192.168.1.5', localOnly: true }, {}, 'linux'), '192.168.1.5');
  });
});

describe('saat dilimi önerisi (2.0.108)', () => {
  it('ön denetim sunucunun saat dilimini verir; sihirbaz onu (tarayıcınınkini değil) önerir', async () => {
    const { hostTimeZone } = await import('../lib/preflight.mjs');
    assert.equal(hostTimeZone(), Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
    const app = fs.readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
    const line = app.split('\n').find((l) => /^\s*timezone: /.test(l));
    assert.ok(line && line.includes('pre.host.timezone'), line);
    assert.doesNotMatch(line, /resolvedOptions/, 'tarayıcının saat dilimi önerilmemeli');
  });
});

describe('envfile', () => {
  it('.env ayrıştırma: yorumlar atlanır, son değer kazanır; varsayılanlar .env ya da şablondan gelir', () => {
    assert.deepEqual(parseEnv('# yorum\nA=1\n\nB = 2 \nA=3\nbozuk\n'), { A: '3', B: '2' });
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-env-'));
    try {
      fs.writeFileSync(path.join(dir, '.env.example'), 'UI_PORT=3000\nAPI_PORT=8085\nCOMPOSE_PROFILES=restore,updater\nTZ=Europe/Istanbul\nBOOTSTRAP_ADMIN_USER=admin\nEXPECTED_INGEST_PATH=syslog\nEXPECTED_SQL_PROFILE=simple\n');
      let d = readDefaults(dir);
      assert.equal(d.envExists, false);
      assert.equal(d.ports.ui, 3000);
      assert.deepEqual(d.profiles, { restore: true, updater: true, minio: false, assistant: null }, 'yeni kurulum: gömülü model kararı ön denetimde (kaynağa göre)');
      assert.equal(d.adminBootstrapped, false);
      assert.equal(d.timezone, '', 'yeni kurulum: şablonun Europe/Istanbul\'u önerilmez; sihirbaz sunucunun saat dilimini önerir (2.0.108)');
      fs.writeFileSync(path.join(dir, '.env'), 'UI_PORT=3100\nCOMPOSE_PROFILES=auth\nBOOTSTRAP_ADMIN_PASSWORD=Gizli\nQUBESIGHT_PUBLIC_HOST=10.1.1.1\nEXPECTED_TPS=7000\n');
      d = readDefaults(dir);
      assert.equal(d.envExists, true);
      assert.equal(d.ports.ui, 3100);
      assert.deepEqual(d.profiles, { restore: false, updater: false, minio: false, assistant: false }, 'eski "auth" profili artık tanınmaz');
      assert.equal(d.adminBootstrapped, true);
      assert.equal(d.publicHost, '10.1.1.1');
      assert.equal(d.expected.tps, 7000);
      assert.equal(d.timezone, 'Europe/Istanbul', 'var olan kurulum: .env\'de TZ yoksa şablondaki değer (çalışan kurulumun değeri) korunur');
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe('yedek yeri (web sihirbazı)', () => {
  const base = () => ({
    adminUser: 'admin', passwordMode: 'generate', publicHost: '10.0.0.5', bindPublic: '0.0.0.0', timezone: 'UTC',
    ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouseHttp: 8123, clickhouseNative: 9002 },
    profiles: { restore: true, updater: true, minio: false }, sizing: { tps: null }, build: true,
    cold: { mode: 'local', hotDays: 30, coldYears: 5, bucket: 'qubesight-worm' },
  });
  const FP = `SHA256:${'Z'.repeat(43)}`;
  const PW = 'Sftp "Parola" 99';
  const sftp = (over = {}) => ({ location: 'sftp', sftpHost: '192.0.2.128', sftpPort: 2222, sftpUser: 'qsyedek', sftpPath: '/srv/qubesight-yedek', sftpHostKey: `${FP}=`, sftpPassword: PW, ...over });
  const codes = (backup, cold) => validateOptions({ ...base(), backup, ...(cold ? { cold } : {}) }).errors.map((e) => `${e.field}:${e.code}`).sort();

  it('seçim yoksa null; kilitli depo kilit süresini, SFTP sunucu ve anahtarı taşır (parmak izi dolgusu atılır)', () => {
    assert.equal(validateOptions(base()).value.backup, null);
    assert.deepEqual(validateOptions({ ...base(), backup: { location: 'minio', lockDays: 45 } }).value.backup, { location: 'minio', lockDays: 45 });
    const r = validateOptions({ ...base(), backup: sftp() });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.deepEqual(r.value.backup, { location: 'sftp', sftpHost: '192.0.2.128', sftpPort: 2222, sftpUser: 'qsyedek', sftpPath: '/srv/qubesight-yedek', sftpHostKey: FP, sftpPassword: PW });
    assert.deepEqual(validateOptions({ ...base(), backup: { location: 'none' } }).value.backup, { location: 'none' });
  });

  it('hatalar alan adıyla: kilitli depo soğuk depo ister; SFTP alanları denetlenir', () => {
    assert.deepEqual(codes({ location: 'ftp' }), ['backup.location:backup_location_invalid']);
    assert.deepEqual(codes({ location: 'minio' }, { mode: 'off', hotDays: 30 }), ['backup.location:backup_location_needs_cold']);
    assert.deepEqual(codes({ location: 'minio', lockDays: 0 }), ['backup.lockDays:backup_lock_days_invalid']);
    assert.deepEqual(codes(sftp({ sftpHost: 'kötü ad', sftpPort: 0, sftpUser: '-oProxy', sftpPassword: '' })),
      ['backup.sftpHost:backup_sftp_host_invalid', 'backup.sftpPassword:backup_sftp_password_invalid', 'backup.sftpPort:backup_sftp_port_invalid', 'backup.sftpUser:backup_sftp_user_invalid']);
    for (const p of ['srv/x', '/', '/srv/../etc', '/srv/q s']) assert.deepEqual(codes(sftp({ sftpPath: p })), ['backup.sftpPath:backup_sftp_path_invalid'], p);
    assert.deepEqual(codes(sftp({ sftpHostKey: 'MD5:aa' })), ['backup.sftpHostKey:backup_sftp_host_key_invalid']);
    assert.deepEqual(codes(sftp(), { mode: 'off', hotDays: 30 }), [], 'SFTP soğuk depo olmadan da seçilir');
  });

  it('install.sh bayrakları: SFTP parolası argümanlarda yok, ortam değişkeniyle gider ve günlükte maskelenir; aşama planına SFTP kaydı eklenir', async () => {
    const value = validateOptions({ ...base(), backup: sftp() }).value;
    const args = buildInstallArgs(value);
    const at = (flag) => args[args.indexOf(flag) + 1];
    assert.equal(at('--backup-location'), 'sftp');
    assert.equal(at('--backup-sftp-host'), '192.0.2.128');
    assert.equal(at('--backup-sftp-port'), '2222');
    assert.equal(at('--backup-sftp-host-key'), FP);
    assert.ok(!args.includes('--backup-lock-days'), 'SFTP\'de kilit süresi yok');
    assert.ok(!args.join(' ').includes(PW));
    assert.ok(stagePlan(value, false).includes('backup_dest'));
    assert.ok(!stagePlan(validateOptions(base()).value, false).includes('backup_dest'));
    const m = buildInstallArgs(validateOptions({ ...base(), backup: { location: 'minio', lockDays: 45 } }).value);
    assert.equal(m[m.indexOf('--backup-location') + 1], 'minio');
    assert.equal(m[m.indexOf('--backup-lock-days') + 1], '45');
    assert.equal(m.filter((x) => x === '--backup-lock-days').length, 1);
    let seen;
    const runner = new InstallRunner({ repo: os.tmpdir(), spawnFn: (cmd, a, opts) => { seen = opts.env; return { pid: 1, stdout: { on() {} }, stderr: { on() {} }, on() {} }; } });
    runner.start(value);
    assert.equal(seen.QUBESIGHT_BACKUP_SFTP_PASSWORD, PW);
    assert.ok(runner.secrets.includes(PW), 'günlükte maskelenir');
  });
});

describe('sıcak/soğuk veri (web sihirbazı)', () => {
  const base = () => ({
    adminUser: 'admin', passwordMode: 'generate', publicHost: '10.0.0.5', bindPublic: '0.0.0.0', timezone: 'UTC',
    ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouseHttp: 8123, clickhouseNative: 9002 },
    profiles: { restore: true, updater: true, minio: false }, sizing: { tps: null }, build: true,
  });
  const ext = (over = {}) => ({ mode: 'external', hotDays: 14, coldYears: 7, bucket: 'qs-worm', endpoint: 'https://worm.example.local:9100/', secure: false, accessKey: 'qs-writer', secretKey: 'Ext-Secret-0123/+=', ...over });
  const codes = (cold, ctx) => validateOptions({ ...base(), cold }, ctx).errors.map((e) => `${e.field}:${e.code}`).sort();

  it('seçim yoksa null (install.sh mevcut seçimi korur); yerel ve kapalı kip normalleştirilir', () => {
    assert.equal(validateOptions(base()).value.cold, null);
    const local = validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5, bucket: ' ', endpoint: 'yok-sayilir', accessKey: 'x', secretKey: 'y' } });
    assert.equal(local.ok, true, JSON.stringify(local.errors));
    assert.deepEqual(local.value.cold, { mode: 'local', hotDays: 30, hotMode: 'disk', hotDiskPercent: 85, backupLockDays: 30, coldYears: 5, bucket: 'qubesight-worm' }, 'yerel kipte adres/anahtar taşınmaz');
    assert.deepEqual(validateOptions({ ...base(), cold: { mode: 'off', hotDays: 9 } }).value.cold, { mode: 'off', hotDays: 9, hotMode: 'disk', hotDiskPercent: 85 });
  });

  it('harici depo: https:// adresten çıkarılır ve HTTPS açılır; anahtarlar korunur', () => {
    const r = validateOptions({ ...base(), cold: ext() });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.deepEqual(r.value.cold, { mode: 'external', hotDays: 14, hotMode: 'disk', hotDiskPercent: 85, backupLockDays: 30, coldYears: 7, bucket: 'qs-worm', endpoint: 'worm.example.local:9100', secure: true, accessKey: 'qs-writer', secretKey: 'Ext-Secret-0123/+=' });
    assert.equal(validateOptions({ ...base(), cold: ext({ endpoint: '10.0.0.9:9100', secure: true }) }).value.cold.secure, true);
    assert.equal(validateOptions({ ...base(), cold: ext({ endpoint: '[fd00::9]:9100' }) }).ok, true);
  });

  it('aralık, bucket, adres (alt çizgi dahil) ve anahtar hataları alan adıyla bildirilir', () => {
    assert.deepEqual(codes({ mode: 'cloud', hotDays: 30 }), ['cold.mode:cold_mode_invalid']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 6, coldYears: 31, bucket: 'Bad_Bucket' }), ['cold.bucket:cold_bucket_invalid', 'cold.coldYears:cold_years_invalid', 'cold.hotDays:hot_days_invalid']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 3651, coldYears: 0 }), ['cold.coldYears:cold_years_invalid', 'cold.hotDays:hot_days_invalid']);
    assert.deepEqual(codes(ext({ endpoint: 'qubesight_minio:9000' })), ['cold.endpoint:cold_endpoint_underscore']);
    assert.deepEqual(codes(ext({ endpoint: '10.0.0.9' })), ['cold.endpoint:cold_endpoint_invalid']);
    assert.deepEqual(codes(ext({ endpoint: '10.0.0.9:70000' })), ['cold.endpoint:cold_endpoint_invalid']);
    assert.deepEqual(codes(ext({ accessKey: 'a b' })), ['cold.accessKey:cold_access_key_invalid']);
    assert.deepEqual(codes(ext({ secretKey: 'kisa' })), ['cold.secretKey:cold_secret_key_invalid']);
    assert.deepEqual(codes(ext({ secretKey: 'Gizli$Anahtar123' })), ['cold.secretKey:cold_secret_key_invalid']);
    assert.deepEqual(codes(ext({ secretKey: '' })), ['cold.secretKey:cold_secret_key_required']);
    assert.deepEqual(codes(ext({ secretKey: '' }), { existingColdMode: 'external' }), [], 'kayıtlı harici depoda gizli anahtar boş bırakılabilir');
  });

  it('install.sh bayraklarına çevrilir; gizli anahtar argümanlarda yoktur, ortam değişkeniyle verilir ve günlükte maskelenir', async () => {
    const value = validateOptions({ ...base(), cold: ext() }).value;
    const args = buildInstallArgs(value);
    const at = (flag) => args[args.indexOf(flag) + 1];
    assert.equal(at('--cold-mode'), 'external');
    assert.equal(at('--hot-days'), '14');
    assert.equal(at('--cold-years'), '7');
    assert.equal(at('--cold-bucket'), 'qs-worm');
    assert.equal(at('--cold-endpoint'), 'worm.example.local:9100');
    assert.equal(at('--cold-secure'), 'true');
    assert.equal(at('--cold-access-key'), 'qs-writer');
    assert.ok(!args.includes('--cold-secret-key') && !args.some((a) => a.includes('Ext-Secret')), args.join(' '));
    const local = buildInstallArgs(validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5 } }).value);
    assert.ok(!local.includes('--cold-endpoint') && !local.includes('--cold-access-key') && local.includes('--cold-years'));
    const off = buildInstallArgs(validateOptions({ ...base(), cold: { mode: 'off', hotDays: 30 } }).value);
    assert.ok(off.includes('--cold-mode') && !off.includes('--cold-years') && !off.includes('--cold-bucket'));
    assert.ok(!buildInstallArgs(validateOptions(base()).value).some((a) => a.startsWith('--cold') || a === '--hot-days'), 'seçim yoksa bayrak da yok');

    // Process environment: the secret key is in QUBESIGHT_COLD_S3_SECRET_KEY, not in the arguments; if it shows up in the output it is masked.
    let spawned;
    const fakeChild = () => {
      const listeners = {};
      const stream = () => ({ on: (ev, fn) => { listeners[`s:${ev}`] = fn; } });
      return { pid: 1, stdout: { on: (ev, fn) => { listeners[`out:${ev}`] = fn; } }, stderr: stream(), on: (ev, fn) => { listeners[ev] = fn; }, listeners };
    };
    const runner = new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: { PATH: '/bin', QUBESIGHT_COLD_S3_SECRET_KEY: 'miras-kalan' }, spawnFn: (cmd, argv, opts) => { spawned = { argv, env: opts.env, child: fakeChild() }; return spawned.child; } });
    runner.start(value, { password: 'Yonetici-Parola-1!' });
    assert.equal(spawned.env.QUBESIGHT_COLD_S3_SECRET_KEY, 'Ext-Secret-0123/+=');
    assert.ok(!spawned.argv.some((a) => a.includes('Ext-Secret')));
    spawned.child.listeners['out:data'](Buffer.from('bir satır Ext-Secret-0123/+= içeriyor\n'));
    assert.ok(runner.logs.some((l) => l.text === 'bir satır •••••••• içeriyor'), runner.logs.map((l) => l.text).join('|'));
    const runner2 = new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: { PATH: '/bin', QUBESIGHT_COLD_S3_SECRET_KEY: 'miras-kalan' }, spawnFn: (cmd, argv, opts) => { spawned = { env: opts.env, child: fakeChild() }; return spawned.child; } });
    runner2.start(validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5 } }).value, {});
    assert.equal(spawned.env.QUBESIGHT_COLD_S3_SECRET_KEY, undefined, 'üst süreçten kalan değer install.sh\'a geçmemeli');
  });

  it('sıcak veri disk kipi, yedek kilit süresi ve yedek parolası: parola argümanlarda yoktur, ortam değişkeniyle verilir ve maskelenir', () => {
    const codes = (cold, extra = {}) => validateOptions({ ...base(), cold, ...extra }).errors.map((e) => `${e.field}:${e.code}`).sort();
    assert.deepEqual(codes({ mode: 'local', hotDays: 30, coldYears: 5, hotMode: 'size' }), ['cold.hotMode:hot_mode_invalid']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 30, coldYears: 5, hotMode: 'disk', hotDiskPercent: 99 }), ['cold.hotDiskPercent:hot_disk_percent_invalid']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 30, coldYears: 5, backupLockDays: 0 }), ['cold.backupLockDays:backup_lock_days_invalid']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 30, coldYears: 5 }, { backupPassphrase: 'kisa' }), ['backupPassphrase:backup_passphrase_short']);
    assert.deepEqual(codes({ mode: 'local', hotDays: 30, coldYears: 5 }, { backupPassphrase: ' bosluklu-parola-123' }), ['backupPassphrase:backup_passphrase_space']);
    const value = validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5, hotMode: 'disk', hotDiskPercent: 88, backupLockDays: 45 }, backupPassphrase: 'Yedek-Parolasi-2026' }).value;
    const args = buildInstallArgs(value);
    const at = (flag) => args[args.indexOf(flag) + 1];
    assert.equal(at('--hot-mode'), 'disk');
    assert.equal(at('--hot-disk-percent'), '88');
    assert.equal(at('--backup-lock-days'), '45');
    assert.ok(!args.includes('--skip-backup-passphrase') && !args.some((a) => a.includes('Yedek-Parolasi')), args.join(' '));
    assert.ok(buildInstallArgs(validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5 } }).value).includes('--skip-backup-passphrase'), 'parola verilmediyse install.sh sormamalı');
    assert.ok(!buildInstallArgs(validateOptions({ ...base(), cold: { mode: 'off', hotDays: 30 } }).value).includes('--backup-lock-days'), 'soğuk depo yokken kilit süresi yok');
    let spawned;
    const listeners = {};
    const child = { pid: 1, stdout: { on: (ev, fn) => { listeners[`out:${ev}`] = fn; } }, stderr: { on: () => {} }, on: () => {} };
    const runner = new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: { PATH: '/bin', QUBESIGHT_BACKUP_PASSPHRASE: 'miras-kalan-parola' }, spawnFn: (cmd, argv, opts) => { spawned = { argv, env: opts.env }; return child; } });
    runner.start(value, {});
    assert.equal(spawned.env.QUBESIGHT_BACKUP_PASSPHRASE, 'Yedek-Parolasi-2026');
    assert.ok(runner.state.stages.some((st) => st.id === 'backup_key'), 'parola verildiyse aşama listede olmalı');
    listeners['out:data'](Buffer.from('parola Yedek-Parolasi-2026 sızdı\n'));
    assert.ok(runner.logs.some((l) => l.text === 'parola •••••••• sızdı'), runner.logs.map((l) => l.text).join('|'));
    const runner2 = new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: { PATH: '/bin', QUBESIGHT_BACKUP_PASSPHRASE: 'miras-kalan-parola' }, spawnFn: (cmd, argv, opts) => { spawned = { env: opts.env }; return child; } });
    runner2.start(validateOptions({ ...base(), cold: { mode: 'local', hotDays: 30, coldYears: 5 } }).value, {});
    assert.equal(spawned.env.QUBESIGHT_BACKUP_PASSPHRASE, undefined, 'üst süreçten kalan parola install.sh\'a geçmemeli');
  });

  it('.env varsayılanları: seçim, yeni/eski kurulum varsayılanı; gizli anahtar ve yerel erişim anahtarı tarayıcıya gitmez', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-env-cold-'));
    try {
      fs.writeFileSync(path.join(dir, '.env.example'), 'UI_PORT=3000\n');
      let d = readDefaults(dir);
      assert.equal(d.cold.mode, '');
      assert.equal(d.cold.defaultMode, 'local', 'yeni kurulum: yerel MinIO');
      fs.writeFileSync(path.join(dir, '.env'), 'UI_PORT=3000\n');
      assert.equal(readDefaults(dir).cold.defaultMode, 'off', 'soğuk depo öncesi kurulum: kapalı kalır');
      fs.writeFileSync(path.join(dir, '.env'), 'QUBESIGHT_COLD_MODE=local\nQUBESIGHT_HOT_DAYS=45\nQUBESIGHT_COLD_YEARS=3\nQUBESIGHT_COLD_S3_ENDPOINT=minio:9000\nQUBESIGHT_COLD_S3_ACCESS_KEY=qsminioabc\nQUBESIGHT_COLD_S3_SECRET_KEY=yerel-gizli\n');
      d = readDefaults(dir);
      assert.deepEqual(d.cold, { mode: 'local', defaultMode: 'local', hotDays: 45, hotMode: 'disk', hotDiskPercent: 85, backupLockDays: 30, coldYears: 3, bucket: 'qubesight-worm', endpoint: '', secure: false, accessKey: '', hasSecret: false });
      fs.writeFileSync(path.join(dir, '.env'), 'QUBESIGHT_COLD_MODE=external\nQUBESIGHT_COLD_S3_ENDPOINT=10.0.0.9:9100\nQUBESIGHT_COLD_S3_SECURE=true\nQUBESIGHT_COLD_S3_BUCKET=qs-worm\nQUBESIGHT_COLD_S3_ACCESS_KEY=qs-writer\nQUBESIGHT_COLD_S3_SECRET_KEY=harici-gizli\n');
      d = readDefaults(dir);
      assert.deepEqual(d.cold, { mode: 'external', defaultMode: 'external', hotDays: 365, hotMode: 'disk', hotDiskPercent: 85, backupLockDays: 30, coldYears: 5, bucket: 'qs-worm', endpoint: '10.0.0.9:9100', secure: true, accessKey: 'qs-writer', hasSecret: true });
      assert.ok(!JSON.stringify(d).includes('harici-gizli'));
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe('yedekten dön (web sihirbazı)', () => {
  const base = () => ({
    installMode: 'recover', publicHost: '10.0.0.5', bindPublic: '0.0.0.0', timezone: 'UTC',
    ports: { ui: 3000, api: 8085, syslog: 5140, kafka: 9092, snmp: 162, clickhouseHttp: 8123, clickhouseNative: 9002 },
    profiles: { restore: false, updater: true, minio: false }, sizing: { tps: null }, build: true,
  });
  const PASS = 'Yedek-Parolasi-2026';
  const FP = `SHA256:${'A'.repeat(20)}+/${'b'.repeat(21)}`; // 43 karakter
  const minio = (over = {}) => ({ source: 'minio', endpoint: '10.0.0.9:9400', bucket: '', secure: false, accessKey: 'qs-reader', secretKey: 'S3-Gizli-Anahtar/+=', passphrase: PASS, hotDays: null, ...over });
  const sftp = (over = {}) => ({ source: 'sftp', sftpHost: 'backup.example.local', sftpPort: 2222, sftpUser: 'qsbackup', sftpPath: '/srv/qs-yedek', sftpHostKey: FP, sftpPassword: 'Sftp Parola $#"1', passphrase: PASS, hotDays: 30, ...over });
  const codes = (recover, extra = {}) => validateOptions({ ...base(), ...extra, recover }).errors.map((e) => `${e.field}:${e.code}`).sort();

  it('kilitli depo: adres normalleştirilir, bucket varsayılanı gelir; yönetici, soğuk depo ve yeni yedek parolası yok sayılır', () => {
    const r = validateOptions({ ...base(), adminUser: '??', passwordMode: 'custom', adminPassword: 'x', cold: { mode: 'cloud' }, backupPassphrase: 'kisa', recover: minio({ endpoint: 'https://worm.example.local:9100/' }) });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.equal(r.value.mode, 'recover');
    assert.equal(r.value.passwordMode, 'recover');
    assert.equal(r.value.adminUser, '');
    assert.equal(r.value.cold, null);
    assert.equal(r.value.backupPassphrase, '');
    assert.deepEqual(r.value.recover, { source: 'minio', endpoint: 'worm.example.local:9100', secure: true, bucket: 'qubesight-worm', accessKey: 'qs-reader', secretKey: 'S3-Gizli-Anahtar/+=', trustProductKey: '', passphrase: PASS, hotDays: null, profileFallback: false, changed: [] });
    assert.equal(validateOptions({ ...base(), installMode: undefined, adminUser: 'admin', passwordMode: 'generate' }).value.mode, 'new', 'tür verilmezse yeni kurulum');
    assert.equal(validateOptions({ ...base(), installMode: undefined, adminUser: 'admin', passwordMode: 'generate' }).value.recover, null);
    assert.deepEqual(validateOptions({ ...base(), installMode: 'dr' }).errors.filter((e) => e.field === 'installMode').map((e) => e.code), ['install_mode_invalid']);
  });

  it('SFTP: parmak izinin dolgusu atılır; .env karakter yasağı yok (parola ortam değişkeniyle geçer)', () => {
    const r = validateOptions({ ...base(), recover: sftp({ sftpHostKey: ` sha256:${FP.slice(7)}= ` }) });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.deepEqual(r.value.recover, { source: 'sftp', sftpHost: 'backup.example.local', sftpPort: 2222, sftpUser: 'qsbackup', sftpPath: '/srv/qs-yedek', sftpHostKey: FP, sftpPassword: 'Sftp Parola $#"1', trustProductKey: '', passphrase: PASS, hotDays: 30, profileFallback: false, changed: [] });
    assert.equal(validateOptions({ ...base(), recover: sftp({ sftpPort: '' }) }).value.recover.sftpPort, 22, 'boş port = 22');
    assert.equal(validateOptions({ ...base(), recover: sftp({ sftpHost: '[fd00::9]' }) }).value.recover.sftpHost, 'fd00::9');
  });

  it('alan hataları alan adı ve kodla bildirilir', () => {
    assert.deepEqual(codes({ source: 'ftp', passphrase: PASS }), ['recover.source:recover_source_invalid']);
    assert.deepEqual(codes(minio({ endpoint: 'qubesight_minio:9000' })), ['recover.endpoint:recover_endpoint_underscore']);
    assert.deepEqual(codes(minio({ endpoint: '10.0.0.9' })), ['recover.endpoint:recover_endpoint_invalid']);
    assert.deepEqual(codes(minio({ endpoint: '10.0.0.9:70000' })), ['recover.endpoint:recover_endpoint_invalid']);
    assert.deepEqual(codes(minio({ bucket: 'Bad_Bucket' })), ['recover.bucket:recover_bucket_invalid']);
    assert.deepEqual(codes(minio({ accessKey: ' ', secretKey: '' })), ['recover.accessKey:recover_access_key_invalid', 'recover.secretKey:recover_secret_key_invalid']);
    assert.deepEqual(codes(minio({ secretKey: 'satir\nsonu' })), ['recover.secretKey:recover_secret_key_invalid'], 'denetim karakteri reddedilir');
    assert.deepEqual(codes(sftp({ sftpHost: 'kötü ad', sftpPort: 0, sftpUser: '-oProxyCommand', sftpPassword: '' })),
      ['recover.sftpHost:recover_sftp_host_invalid', 'recover.sftpPassword:recover_sftp_password_invalid', 'recover.sftpPort:recover_sftp_port_invalid', 'recover.sftpUser:recover_sftp_user_invalid']);
    for (const p of ['srv/qs', '/', '/srv//qs', '/srv/qs/', '/srv/../etc', '/srv/./qs', '/srv/q\ts']) assert.deepEqual(codes(sftp({ sftpPath: p })), ['recover.sftpPath:recover_sftp_path_invalid'], p);
    for (const k of ['', 'MD5:aa:bb', `SHA256:${'A'.repeat(42)}`, `SHA256:${'A'.repeat(42)}!`]) assert.deepEqual(codes(sftp({ sftpHostKey: k })), ['recover.sftpHostKey:recover_host_key_invalid'], k);
    assert.deepEqual(codes(minio({ passphrase: '' })), [], 'boş parola: varsayılan parola denenir');
    assert.deepEqual(codes(minio({ passphrase: 'kisa-parola' })), ['recover.passphrase:recover_passphrase_format'], 'install.sh 12 karakterden kısa parolayı reddeder');
    assert.deepEqual(codes(minio({ passphrase: ` ${PASS}` })), ['recover.passphrase:recover_passphrase_format']);
    for (const d of [6, 3651, 1.5, 'x']) assert.deepEqual(codes(minio({ hotDays: d })), ['recover.hotDays:recover_hot_days_invalid'], String(d));
    for (const d of [7, 3650, '45', '', null]) assert.deepEqual(codes(minio({ hotDays: d })), [], String(d));
    assert.deepEqual(codes(undefined), ['recover.source:recover_source_invalid']);
  });

  it('install.sh bayrakları: yalnız yeri tarif eden bayraklar; gizli değer, yönetici, soğuk depo ve --skip-backup-passphrase yok', () => {
    const m = buildInstallArgs(validateOptions({ ...base(), recover: minio({ endpoint: 'https://10.0.0.9:9400', bucket: 'qs-worm', hotDays: 30 }) }).value);
    const tail = (args) => args.slice(args.indexOf('--restore-from'));
    assert.deepEqual(tail(m), ['--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400', '--restore-bucket', 'qs-worm', '--restore-secure', '--restore-hot-days', '30', '--build']);
    const s = buildInstallArgs(validateOptions({ ...base(), recover: sftp() }).value, { deferGateway: true });
    assert.deepEqual(tail(s), ['--restore-from', 'sftp', '--restore-sftp-host', 'backup.example.local', '--restore-sftp-port', '2222', '--restore-sftp-user', 'qsbackup', '--restore-sftp-path', '/srv/qs-yedek', '--restore-sftp-host-key', FP, '--restore-hot-days', '30', '--build', '--defer-gateway']);
    for (const args of [m, s]) {
      assert.ok(!args.some((a) => a.includes(PASS) || a.includes('S3-Gizli') || a.includes('Sftp Parola') || a.includes('qs-reader')), args.join(' '));
      for (const flag of ['--admin-user', '--skip-backup-passphrase', '--cold-mode', '--hot-days', '--cold-secret-key']) assert.ok(!args.includes(flag), flag);
    }
    assert.ok(!buildInstallArgs(validateOptions({ ...base(), recover: minio() }).value).includes('--restore-hot-days'), 'boş = yedekteki değer');
    assert.ok(!buildInstallArgs(validateOptions({ ...base(), recover: minio() }).value).includes('--restore-secure'));
  });

  // SEC-02 #12: the product SSH key in the backup is added only with the fingerprint the operator approved; without approval the flag is not given (install.sh does not add it).
  it('onaylanan ürün SSH anahtarı parmak izi --trust-backup-ssh-key olarak verilir; onay yoksa verilmez; biçimsiz değer reddedilir', () => {
    const r = validateOptions({ ...base(), recover: minio({ trustProductKey: ` sha256:${FP.slice(7)}= ` }) });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.equal(r.value.recover.trustProductKey, FP, 'dolgu ve boşluk atılır');
    const args = buildInstallArgs(r.value);
    assert.deepEqual(args.slice(args.indexOf('--trust-backup-ssh-key'), args.indexOf('--trust-backup-ssh-key') + 2), ['--trust-backup-ssh-key', FP]);
    for (const none of [undefined, null, '']) {
      const v = validateOptions({ ...base(), recover: minio({ trustProductKey: none }) });
      assert.equal(v.ok, true, JSON.stringify(v.errors));
      assert.ok(!buildInstallArgs(v.value).includes('--trust-backup-ssh-key'), `onay yok (${none}): bayrak verilmez`);
    }
    for (const bad of ['yes', 'true', 'MD5:aa:bb', `SHA256:${'A'.repeat(42)}`, `${FP} --no-tls`]) {
      assert.deepEqual(codes(minio({ trustProductKey: bad })), ['recover.trustProductKey:recover_trust_key_invalid'], bad);
    }
  });

  it('"Yedeği sına" yedeği okuyamadıysa (imaj yok) yalnız kullanıcının değiştirdikleri verilir: kalanlar için install.sh yedekteki ayarları uygular', () => {
    const full = buildInstallArgs(validateOptions({ ...base(), recover: minio() }).value);
    for (const a of ['--public-host', 'SYSLOG_PORT=5140', 'BIND_PUBLIC=0.0.0.0', 'TZ=UTC', '--no-restore']) assert.ok(full.includes(a), `yedek okunduysa hepsi verilir: ${a}`);
    const r = validateOptions({ ...base(), recover: minio({ profileFallback: true, changed: ['ports.kafka', 'timezone', 'ports.yok', 'adminUser', 'timezone'] }) });
    assert.equal(r.ok, true, JSON.stringify(r.errors));
    assert.deepEqual(r.value.recover.changed, ['ports.kafka', 'timezone'], 'bilinmeyen alanlar atılır');
    const fb = buildInstallArgs(r.value);
    for (const a of ['KAFKA_PORT=9092', 'TZ=UTC', 'UI_PORT=3000']) assert.ok(fb.includes(a), `değiştirilen (ve ön kapı devri için arayüz portu) verilir: ${a}`);
    for (const a of ['--public-host', 'SYSLOG_PORT=5140', 'API_PORT=8085', 'BIND_PUBLIC=0.0.0.0', '--no-restore', '--with-restore']) assert.ok(!fb.includes(a), `değiştirilmeyen verilmez: ${a}`);
    assert.ok(fb.includes('--restore-from') && fb.includes('--with-updater'));
    const all = buildInstallArgs(validateOptions({ ...base(), recover: minio({ profileFallback: true, changed: ['publicHost', 'bindPublic', 'restore', 'ports.syslog'] }) }).value);
    for (const a of ['--public-host', '10.0.0.5', 'BIND_PUBLIC=0.0.0.0', '--no-restore', 'SYSLOG_PORT=5140']) assert.ok(all.includes(a), a);
  });

  it('aşama planı: yedek açma servislerden önce, geri yükleme sağlıktan sonra; yeni yedek parolası aşaması yok', () => {
    const v = validateOptions({ ...base(), recover: minio() }).value;
    assert.deepEqual(stagePlan(v, false), ['checks', 'config', 'ports', 'build', 'restore_keys', 'restore_plan', 'cluster_rejoin', 'start', 'health', 'restore_data', 'verify']);
    assert.ok(!stagePlan({ ...v, mode: 'new', recover: null }, false).some((id) => id.startsWith('restore_')));
  });

  // SEC-02 review: if "Test the backup" could not read the backup (online install, no image) the fingerprint is asked during the install. The reply channel
  // (file descriptor 3) opens only in that case; an inherited QS_CONFIRM_FD does not pass; the answer is given only to the pending fingerprint.
  it('kurulum sırasında onay: kanal yalnız yedek okunamadıysa ve onay verilmediyse açılır; soru ##QS confirm satırından, yanıt yalnız aynı parmak izine', () => {
    const written = [];
    const fake = () => {
      const listeners = {};
      const ch = { destroyed: false, writable: true, write: (x) => written.push(x), on() {}, destroy() { ch.destroyed = true; } };
      return { pid: 1, stdout: { on: (ev, fn) => { listeners[`out:${ev}`] = fn; } }, stderr: { on: () => {} }, on: (ev, fn) => { listeners[ev] = fn; }, listeners, ch };
    };
    let spawned;
    const make = () => new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: { PATH: '/bin', QS_CONFIRM_FD: '3' }, spawnFn: (cmd, argv, opts) => {
      const child = fake();
      if (opts.stdio[3] === 'pipe') child.stdio = [null, null, null, child.ch];
      spawned = { opts, child };
      return child;
    } });
    for (const [recover, want] of [[minio({ profileFallback: true }), true], [minio(), false], [minio({ profileFallback: true, trustProductKey: FP }), false]]) {
      const v = validateOptions({ ...base(), recover });
      assert.equal(wantsLiveConfirm(v.value), want, JSON.stringify(recover));
      make().start(v.value, {});
      assert.equal(spawned.opts.stdio.length, want ? 4 : 3);
      assert.equal(spawned.opts.env.QS_CONFIRM_FD, want ? '3' : undefined, 'mirastan gelen değer geçmez');
    }
    // If a line arrives while there is no channel the question is not shown.
    const closed = make();
    closed.start(validateOptions({ ...base(), recover: minio() }).value, {});
    spawned.child.listeners['out:data'](Buffer.from(`##QS confirm product_key rejoin ${FP} yorum\n`));
    assert.equal(closed.state.confirm, null);

    const runner = make();
    runner.start(validateOptions({ ...base(), recover: minio({ profileFallback: true }) }).value, {});
    const other = `SHA256:${'Q'.repeat(43)}`;
    assert.deepEqual(runner.answer(FP, true), { ok: false, error: 'no_pending_confirm' });
    for (const bad of [`##QS confirm product_key rejoin MD5:aa yorum`, `##QS confirm baska_soru rejoin ${FP}`, `##QS confirm product_key hepsi ${FP}`]) {
      spawned.child.listeners['out:data'](Buffer.from(`${bad}\n`));
      assert.equal(runner.state.confirm, null, bad);
    }
    spawned.child.listeners['out:data'](Buffer.from(`##QS confirm product_key rejoin ${FP} qubesight cluster\n`));
    assert.deepEqual(runner.state.confirm, { kind: 'product_key', mode: 'rejoin', fingerprint: FP, comment: 'qubesight cluster' });
    assert.deepEqual(runner.answer(other, true), { ok: false, error: 'fingerprint_mismatch' });
    assert.deepEqual(written, []);
    assert.deepEqual(runner.answer(FP, true), { ok: true });
    assert.deepEqual(written, [`${FP}\n`]);
    assert.equal(runner.state.confirm, null);
    assert.deepEqual(runner.answer(FP, true), { ok: false, error: 'no_pending_confirm' }, 'bir soruya bir yanıt');
    spawned.child.listeners['out:data'](Buffer.from(`##QS confirm product_key first ${FP}\n`));
    assert.deepEqual(runner.answer(FP, false), { ok: true });
    assert.deepEqual(written, [`${FP}\n`, 'no\n']);
    // If the question is left unanswered and install.sh moves to the next stage (timeout) the question goes away.
    spawned.child.listeners['out:data'](Buffer.from(`##QS confirm product_key first ${FP}\n##QS stage restore_plan ok\n`));
    assert.equal(runner.state.confirm, null);
  });

  it('süreç ortamı: parola ve anahtarlar yalnız ortam değişkeninde; miras kalanlar silinir; günlükte maskelenir; bitince bellekten silinir ve geçici parola gösterilmez', () => {
    const fake = () => {
      const listeners = {};
      return { pid: 1, stdout: { on: (ev, fn) => { listeners[`out:${ev}`] = fn; } }, stderr: { on: () => {} }, on: (ev, fn) => { listeners[ev] = fn; }, listeners };
    };
    const inherited = { PATH: '/bin', QUBESIGHT_BACKUP_PASSPHRASE: 'miras', QS_RESTORE_S3_ACCESS_KEY: 'miras', QS_RESTORE_S3_SECRET_KEY: 'miras', QS_RESTORE_SFTP_PASSWORD: 'miras', QUBESIGHT_ADMIN_PASSWORD: 'miras' };
    let spawned;
    const make = () => new InstallRunner({ repo: os.tmpdir(), installScript: '/dev/null', env: inherited, spawnFn: (cmd, argv, opts) => { spawned = { argv, env: { ...opts.env }, child: fake() }; return spawned.child; } });

    const value = validateOptions({ ...base(), recover: minio() }).value;
    const runner = make();
    runner.start(value, { password: 'Gecici-Parola-2026!' });
    assert.equal(spawned.env.QUBESIGHT_BACKUP_PASSPHRASE, PASS, 'yedeği açan parola');
    assert.equal(spawned.env.QS_RESTORE_S3_ACCESS_KEY, 'qs-reader');
    assert.equal(spawned.env.QS_RESTORE_S3_SECRET_KEY, 'S3-Gizli-Anahtar/+=');
    assert.equal(spawned.env.QS_RESTORE_SFTP_PASSWORD, undefined, 'kilitli depoda SFTP parolası yok (miras kalan da geçmez)');
    assert.equal(spawned.env.QUBESIGHT_ADMIN_PASSWORD, 'Gecici-Parola-2026!');
    assert.ok(!spawned.argv.some((a) => /Yedek-Parolasi|S3-Gizli|Gecici-Parola/.test(a)), spawned.argv.join(' '));
    assert.ok(!runner.logs.some((l) => /Yedek-Parolasi|S3-Gizli/.test(l.text)), 'komut satırı günlüğünde gizli değer yok');
    assert.equal(runner.state.mode, 'recover');
    spawned.child.listeners['out:data'](Buffer.from(`hata: ${PASS} ve S3-Gizli-Anahtar/+= sızdı\n##QS result ui_url=https://h:3000 admin_user=admin admin_login=401\n`));
    assert.ok(runner.logs.some((l) => l.text === 'hata: •••••••• ve •••••••• sızdı'), runner.logs.map((l) => l.text).join('|'));
    spawned.child.listeners.close(0, null);
    assert.equal(runner.state.phase, 'succeeded');
    assert.equal(runner.state.result.adminPassword, '', 'geçici parola gösterilmez');
    assert.equal(value.recover.passphrase, '', 'süreç bitince parola bellekte tutulmaz');
    assert.equal(value.recover.secretKey, '');

    const sv = validateOptions({ ...base(), recover: sftp() }).value;
    make().start(sv, {});
    assert.equal(spawned.env.QS_RESTORE_SFTP_PASSWORD, 'Sftp Parola $#"1');
    assert.equal(spawned.env.QS_RESTORE_S3_ACCESS_KEY, undefined);
    assert.equal(spawned.env.QS_RESTORE_S3_SECRET_KEY, undefined);

    // On a new install the restore-from-backup variables never pass.
    make().start(validateOptions({ ...base(), installMode: 'new', adminUser: 'admin', passwordMode: 'generate' }).value, {});
    for (const k of ['QUBESIGHT_BACKUP_PASSPHRASE', 'QS_RESTORE_S3_ACCESS_KEY', 'QS_RESTORE_S3_SECRET_KEY', 'QS_RESTORE_SFTP_PASSWORD']) assert.equal(spawned.env[k], undefined, k);
  });

  it('yedekten dönüş aşamalarında ipucu gerçek nedenden çıkarılır (install.sh\'ın genel cümlesi yanıltmaz)', () => {
    const generic = 'Yedek açılamadı: parola yanlış, yedek yerine ulaşılamıyor ya da (SFTP) sunucu anahtarı onaylanmamış. Çıktıya bakın.';
    const cases = {
      restore_passphrase: ['2026/10/24 10:00:00 yedek parolası yanlış (bu yedeğin anahtarıyla eşleşmiyor)'],
      restore_host_key: ['SFTP sunucusunun anahtarı henüz onaylanmadı: parmak izi SHA256:abc\nSunucu doğruysa --sftp-host-key SHA256:abc ile yeniden çalıştırın.', // older binary
        'SFTP sunucusunun anahtarı henüz onaylanmadı: parmak izi SHA256:abc\nIf the server is the right one, run again with --sftp-host-key SHA256:abc.'],
      restore_unreachable: ['yedek yerine bağlanılamadı: x', 'could not connect to the backup location: x', 'SFTP sunucusuna bağlanılamadı (10.0.0.9:22): dial tcp 10.0.0.9:22: connect: connection refused', 'Access Denied.'],
      restore_no_backup: ['yedek yerinde ayar yedeği yok (postgres/*.qsb)', 'anahtar tanımı (keys/ab.json) yedek yerinde yok: bu yedek parola belirlenmeden alınmış olabilir'],
      restore_open: [''],
    };
    for (const [hint, samples] of Object.entries(cases)) for (const s of samples) assert.equal(hintFor(`${generic}\n${s}`, 'restore_keys'), hint, s);
    assert.equal(hintFor('Geri yükleme tamamlanamadı: {}', 'restore_data'), 'restore_failed');
    assert.equal(hintFor('dial tcp: lookup registry-1.docker.io: no such host', 'build'), 'dns', 'diğer aşamalarda eski ipuçları');
    assert.equal(hintFor('pinging container registry registry-1.docker.io: Get "https://registry-1.docker.io/v2/": dial tcp: lookup registry-1.docker.io on [fd7a:115c:a1e0::53]:53: dial udp [fd7a:115c:a1e0::53]:53: connect: cannot assign requested address', 'build'), 'dns', 'podman: DNS sunucusu adı çözemedi');
    assert.equal(hintFor('Get "https://registry-1.docker.io/v2/": dial tcp 54.1.2.3:443: i/o timeout', 'build'), 'network', 'ad çözüldü, bağlantı kurulamadı');
  });
});

describe('kasa aşaması ipuçları', () => {
  it('parola, host anahtarı, erişim ve genel hata ayrılır', () => {
    const fail = '[hata] Kasa kurulamadı (yukarıdaki [kasa] satırlarına bakın).';
    assert.equal(hintFor(`${fail}\n[kasa] kasa kurulamadı: parola ile yetkilendirilemedi: parolayla bağlanılamadı: ssh: handshake failed: ssh: unable to authenticate`, 'vault'), 'vault_auth');
    assert.equal(hintFor(`${fail}\n[kasa] sunucunun SSH host anahtarı onaylanan parmak iziyle eşleşmiyor (beklenen A, gelen B)`, 'vault'), 'vault_host_key');
    assert.equal(hintFor(`${fail}\n[kasa] sunucu anahtarı okunamadı: dial tcp 192.0.2.183:22: i/o timeout`, 'vault'), 'vault_unreachable');
    assert.equal(hintFor(`${fail}\n[kasa] kasa 60 sn içinde sağlıklı olmadı`, 'vault'), 'vault_failed');
    // Current control-plane output: English text and the [vault] prefix.
    const failEn = '[error] The vault could not be set up (see the [vault] lines above).';
    assert.equal(hintFor(`${failEn}\n[vault] could not set up the vault: ssh: handshake failed: ssh: unable to authenticate`, 'vault'), 'vault_auth');
    assert.equal(hintFor(`${failEn}\n[vault] could not set up the vault: something else`, 'vault'), 'vault_failed');
  });
});


describe('port denetimi: kurulumun kendi portları', () => {
  it('kendi çalışan konteynerinin tuttuğu port dolu sayılmaz; başkasının tuttuğu dolu sayılır', async () => {
    const { checkPorts } = await import('../lib/preflight.mjs');
    const net = await import('node:net');
    const srv = net.createServer();
    await new Promise((r) => srv.listen(0, '0.0.0.0', r));
    const port = srv.address().port;
    try {
      const busy = await checkPorts({ syslog: port }, 0);
      assert.equal(busy.syslog.free, false, 'başkasının portu dolu');
      const own = await checkPorts({ syslog: port }, 0, new Set([`${port}/tcp`]));
      assert.equal(own.syslog.free, true);
      assert.equal(own.syslog.own, true);
    } finally {
      srv.close();
    }
  });
});

describe('gömülü dil modeli: ön denetim varsayılanı (2.0.98)', () => {
  it('yeni kurulum: Docker ≥ 11 GiB ve ≥ 4 çekirdek → açık, altı → kapalı; QS_ASSISTANT_AUTO=0 → kapalı; var olan kurulumda .env\'deki seçim', async () => {
    const { runPreflight, assistantFits, ASSISTANT_MIN_MEMORY_GIB, ASSISTANT_MIN_CPUS } = await import('../lib/preflight.mjs');
    const GIB = 1024 ** 3;
    assert.equal(assistantFits(11 * GIB, 4), true);
    assert.equal(assistantFits(11 * GIB - 1, 8), false);
    assert.equal(assistantFits(64 * GIB, 3), false);
    assert.equal(ASSISTANT_MIN_MEMORY_GIB, 11);
    assert.equal(ASSISTANT_MIN_CPUS, 4);
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-pre-asst-'));
    const keys = ['PATH', 'FAKE_DOCKER_STATE', 'FAKE_DOCKER_MEM', 'FAKE_DOCKER_NCPU', 'QS_ASSISTANT_AUTO'];
    const saved = Object.fromEntries(keys.map((k) => [k, process.env[k]]));
    const pre = async (env) => {
      Object.assign(process.env, { PATH: `${FAKE_BIN}:${saved.PATH}`, FAKE_DOCKER_STATE: path.join(dir, '.fake-docker') }, env);
      return runPreflight({ repo: dir, installerPort: 0 });
    };
    try {
      fs.writeFileSync(path.join(dir, '.env.example'), 'COMPOSE_PROFILES=restore,updater\n');
      delete process.env.QS_ASSISTANT_AUTO;
      let p = await pre({ FAKE_DOCKER_MEM: String(16 * GIB), FAKE_DOCKER_NCPU: '8' });
      assert.equal(p.defaults.profiles.assistant, true);
      assert.deepEqual({ fits: p.assistant.fits, minGib: p.assistant.minGib, minCpu: p.assistant.minCpu }, { fits: true, minGib: 11, minCpu: 4 });
      p = await pre({ FAKE_DOCKER_MEM: String(8 * GIB), FAKE_DOCKER_NCPU: '8' });
      assert.equal(p.defaults.profiles.assistant, false);
      assert.equal(p.assistant.fits, false);
      p = await pre({ FAKE_DOCKER_MEM: String(16 * GIB), FAKE_DOCKER_NCPU: '8', QS_ASSISTANT_AUTO: '0' });
      assert.equal(p.defaults.profiles.assistant, false);
      delete process.env.QS_ASSISTANT_AUTO;
      fs.writeFileSync(path.join(dir, '.env'), 'COMPOSE_PROFILES=updater,assistant\n');
      p = await pre({ FAKE_DOCKER_MEM: String(8 * GIB), FAKE_DOCKER_NCPU: '2' });
      assert.equal(p.defaults.profiles.assistant, true, 'var olan kurulumun seçimi kaynağa göre değişmez');
    } finally {
      for (const [k, v] of Object.entries(saved)) if (v === undefined) delete process.env[k]; else process.env[k] = v;
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe('bash sürümü ve yedekten dönüş ipuçları (2.0.4)', () => {
  it('bash sürümü yerelden bağımsız okunur (Türkçe yerelde "sürüm"); sistem kontrolü boş sürüm göstermez', async () => {
    const { parseBashVersion, runPreflight } = await import('../lib/preflight.mjs');
    assert.equal(parseBashVersion('4.4.20(1)-release'), '4.4.20');
    assert.equal(parseBashVersion('GNU bash, sürüm 4.4.20(1)-release (x86_64-redhat-linux-gnu)\nTelif hakkı (C) 2016'), '4.4.20');
    assert.equal(parseBashVersion('GNU bash, version 5.2.15(1)-release (aarch64-apple-darwin23)'), '5.2.15');
    assert.equal(parseBashVersion('GNU bash, Version 3.2'), '3.2');
    assert.equal(parseBashVersion(''), '');
    // Real bash, even in a Turkish locale: the version is filled.
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-pre-'));
    const saved = { LANG: process.env.LANG, LC_ALL: process.env.LC_ALL };
    try {
      process.env.LANG = 'tr_TR.UTF-8';
      process.env.LC_ALL = 'tr_TR.UTF-8';
      const pre = await runPreflight({ repo: dir, installerPort: 0 });
      const bash = pre.checks.find((c) => c.id === 'bash');
      assert.equal(bash.status, 'ok');
      assert.match(bash.params.version, /^\d+\.\d+/);
    } finally {
      for (const [k, v] of Object.entries(saved)) if (v === undefined) delete process.env[k]; else process.env[k] = v;
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it('yedek yeni bir sürümle alınmışsa ipucu gereken kurulum paketini söyler (yedek bilgilerini düzeltmek işe yaramaz)', () => {
    const msg = 'Yedek bu kurulum paketinden daha yeni bir sürümle alınmış (yedeğin şema sürümü 41, bu paketin bildiği en yeni şema 40): en az 2.0.9 sürümünün kurulum paketi gerekir.';
    assert.equal(hintFor(msg, 'restore_plan'), 'restore_schema_newer');
    assert.equal(hintFor('Yedekteki küme kaydı okunamadı. Çıktıya bakın.\nyedek parolası yanlış', 'restore_plan'), 'restore_passphrase');
  });
});
