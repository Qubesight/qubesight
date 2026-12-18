// The wizard's HTTPS: dependency-free certificate generation (lib/tls.mjs), persistence rules and the server's TLS/redirect behaviour.
//   node --test scripts/installer/test/tls.test.mjs

import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import tls from 'node:tls';
import { afterEach, describe, it } from 'node:test';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { defaultHosts, ensureCertificate, generateSelfSigned, ipBytes, isOurs, normalizeHosts, prepareDirs, tlsDir, RENEW_BEFORE_DAYS, VALIDITY_DAYS } from '../lib/tls.mjs';
import { buildInstallArgs } from '../lib/runner.mjs';
import { httpRequest, makeSandbox, runInstall, startWizard, validOptions } from './helpers.mjs';

const DAY = 24 * 60 * 60 * 1000;
const tmpDirs = [];
const live = [];
afterEach(() => {
  while (live.length) {
    try {
      live.pop()();
    } catch {
      /* zaten kapalı */
    }
  }
  while (tmpDirs.length) fs.rmSync(tmpDirs.pop(), { recursive: true, force: true });
});
const tmp = () => {
  const d = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-tls-'));
  tmpDirs.push(d);
  return d;
};

describe('lib/tls.mjs — sertifika üretimi', () => {
  it('sunucu sertifikası: SAN, anahtar kullanımı, ömür, imza ve anahtar eşleşmesi Node\'un kendi ayrıştırıcısıyla doğrulanır', () => {
    const g = generateSelfSigned({ hosts: ['QS.Example.test', '10.1.2.3', '::1', '2001:db8::7', 'qs.example.test', 'bad host!'] });
    const x = new crypto.X509Certificate(g.certPem);
    assert.equal(x.ca, false, 'sunucu sertifikası CA değildir');
    assert.equal(x.subject, 'O=QubeSight\nCN=qs.example.test');
    assert.equal(x.issuer, x.subject, 'kendinden imzalı');
    assert.deepEqual(x.keyUsage, ['1.3.6.1.5.5.7.3.1'], 'serverAuth');
    assert.equal(x.publicKey.asymmetricKeyDetails.namedCurve, 'prime256v1');
    assert.ok(x.verify(x.publicKey), 'imza kendi anahtarıyla doğrulanır');
    assert.ok(x.checkPrivateKey(crypto.createPrivateKey(g.keyPem)));
    assert.equal(x.checkHost('qs.example.test'), 'qs.example.test');
    assert.equal(x.checkHost('other.example.test'), undefined);
    for (const ip of ['10.1.2.3', '::1', '2001:db8::7']) assert.ok(x.checkIP(ip), `${ip} kapsanmalı`);
    assert.equal(x.checkIP('10.1.2.4'), undefined);
    assert.deepEqual(g.hosts, ['qs.example.test', '10.1.2.3', '::1', '2001:db8::7']);
    const days = (new Date(x.validTo) - new Date(x.validFrom)) / DAY;
    assert.ok(days > VALIDITY_DAYS - 0.1 && days < VALIDITY_DAYS + 0.1, `ömür ${days} gün`);
    assert.match(g.fingerprint, /^([0-9A-F]{2}:){31}[0-9A-F]{2}$/);
    assert.equal(g.fingerprint, x.fingerprint256);
    assert.equal(crypto.createHash('sha256').update(x.raw).digest('hex').toUpperCase().match(/../g).join(':'), g.fingerprint);
  });

  it('adlar: geçersizler atılır, çok fazla ad reddedilir, ad verilmezse makinenin adları kullanılır', () => {
    assert.throws(() => generateSelfSigned({ hosts: ['bad host!', '-x.example'] }), /no valid host/);
    const many = Array.from({ length: 60 }, (_, i) => `h${i}.example`);
    assert.throws(() => generateSelfSigned({ hosts: many }), /at most 50/);
    const g = generateSelfSigned({ hosts: [] });
    assert.ok(g.hosts.includes('localhost') && g.hosts.includes('127.0.0.1'));
    // CN is at most 64 characters (RFC 5280); a longer name appears only in the SAN
    const long = `${'a'.repeat(60)}.${'b'.repeat(60)}.example`;
    const x = new crypto.X509Certificate(generateSelfSigned({ hosts: [long] }).certPem);
    assert.equal(x.subject, 'O=QubeSight\nCN=QubeSight');
    assert.equal(x.checkHost(long), long);
  });

  it('ipBytes: IPv4 ve IPv6 biçimleri doğru bayt dizisine çevrilir', () => {
    assert.deepEqual([...ipBytes('10.1.2.3')], [10, 1, 2, 3]);
    assert.deepEqual([...ipBytes('::1')], [...Array(15).fill(0), 1]);
    assert.deepEqual([...ipBytes('2001:db8::7')], [0x20, 0x01, 0x0d, 0xb8, ...Array(10).fill(0), 0, 7]);
    assert.deepEqual([...ipBytes('::ffff:1.2.3.4')], [...Array(10).fill(0), 0xff, 0xff, 1, 2, 3, 4]);
    assert.deepEqual([...ipBytes('fe80::1%en0')], [0xfe, 0x80, ...Array(12).fill(0), 0, 1]);
    assert.deepEqual([...ipBytes('1:2:3:4:5:6:7:8')], [0, 1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6, 0, 7, 0, 8]);
    assert.equal(ipBytes('not-an-ip'), null);
    assert.equal(ipBytes('999.1.1.1'), null);
  });

  it('normalizeHosts / defaultHosts', () => {
    const { dns, ips } = normalizeHosts(['A.Example, b.example ', '[::1]', '10.0.0.1', '10.0.0.1', 'a.example', '*.wild.example', 'x_y.example', 'bad host', '']);
    assert.deepEqual(dns, ['a.example', 'b.example', '*.wild.example', 'x_y.example']);
    assert.deepEqual(ips, ['::1', '10.0.0.1']);
    const hosts = defaultHosts({
      allowHosts: ['qs.lab.example', '10.0.0.9'],
      hostname: 'MyServer',
      interfaces: {
        lo0: [{ family: 'IPv4', address: '127.0.0.1', internal: true }],
        en0: [{ family: 'IPv4', address: '192.168.1.7', internal: false }, { family: 'IPv6', address: 'fe80::1', internal: false }, { family: 'IPv6', address: '2001:db8::5', internal: false }],
        docker0: [{ family: 'IPv4', address: '172.17.0.1', internal: false }],
      },
    });
    for (const want of ['localhost', 'myserver', 'myserver.local', 'qs.lab.example', '127.0.0.1', '::1', '192.168.1.7', '2001:db8::5', '172.17.0.1', '10.0.0.9']) assert.ok(hosts.includes(want), `${want} listede yok: ${hosts}`);
    assert.ok(!hosts.includes('fe80::1'), 'bağlantı-yerel IPv6 adresi sertifikaya konmaz');
    assert.equal(new Set(hosts).size, hosts.length);
  });
});

describe('lib/tls.mjs — kalıcılık kuralları', () => {
  const HOSTS = ['qs.example.test', '10.1.2.3'];
  const files = (dir) => ({ crt: path.join(dir, 'server.crt'), key: path.join(dir, 'server.key') });
  const mode = (f) => fs.statSync(f).mode & 0o777;

  it('ilk çağrıda üretir ve yazar (sertifika 0644, anahtar 0600); sonra aynısını kullanır', () => {
    const dir = path.join(tmp(), 'tls');
    const a = ensureCertificate({ dir, hosts: HOSTS });
    assert.equal(a.source, 'generated');
    assert.equal(a.persisted, true);
    const { crt, key } = files(dir);
    assert.equal(mode(crt), 0o644);
    assert.equal(mode(key), 0o600, 'anahtar, install.sh 0644 yapana kadar yalnızca sahibinin');
    assert.equal(fs.readFileSync(crt, 'utf8'), a.certPem);
    const b = ensureCertificate({ dir, hosts: HOSTS });
    assert.equal(b.source, 'reused');
    assert.equal(b.fingerprint, a.fingerprint);
    assert.equal(fs.readdirSync(dir).filter((f) => f.endsWith('.tmp')).length, 0, 'yarım dosya kalmamalı');
  });

  it('bizim sertifikamız, gereken bir adı kapsamıyorsa ya da ömrü azaldıysa yenilenir', () => {
    const dir = tmp();
    const a = ensureCertificate({ dir, hosts: HOSTS });
    const more = ensureCertificate({ dir, hosts: [...HOSTS, 'new.example.test'] });
    assert.equal(more.source, 'generated');
    assert.notEqual(more.fingerprint, a.fingerprint);
    assert.ok(new crypto.X509Certificate(fs.readFileSync(files(dir).crt)).checkHost('new.example.test'));
    const later = new Date(Date.now() + (VALIDITY_DAYS - RENEW_BEFORE_DAYS + 1) * DAY);
    const renewed = ensureCertificate({ dir, hosts: [...HOSTS, 'new.example.test'], now: later });
    assert.equal(renewed.source, 'generated', 'son 30 günde yenilenir');
    assert.notEqual(renewed.fingerprint, more.fingerprint);
    assert.equal(ensureCertificate({ dir, hosts: [...HOSTS, 'new.example.test'], now: later }).source, 'reused');
  });

  it('BAŞKASININ sertifikası (kurumsal) asla ezilmez: kullanılabilirse olduğu gibi kullanılır, ad kapsamasa bile', () => {
    const dir = tmp();
    const foreign = generateSelfSigned({ hosts: ['corp.example'], organization: 'Customer Corp' });
    fs.writeFileSync(files(dir).crt, foreign.certPem);
    fs.writeFileSync(files(dir).key, foreign.keyPem, { mode: 0o600 });
    assert.equal(isOurs(new crypto.X509Certificate(foreign.certPem)), false);
    const before = [fs.readFileSync(files(dir).crt), fs.readFileSync(files(dir).key)];
    const r = ensureCertificate({ dir, hosts: HOSTS });
    assert.equal(r.source, 'existing');
    assert.equal(r.fingerprint, foreign.fingerprint);
    assert.equal(r.persisted, true);
    assert.deepEqual([fs.readFileSync(files(dir).crt), fs.readFileSync(files(dir).key)], before, 'dosyalar bayt bayt aynı kalmalı');
  });

  it('kullanılamayan yabancı sertifika (süresi dolmuş), anahtarı uyuşmayan, eksik ya da okunamayan dosyalar ezilmez: bellekte geçici sertifika kullanılır', () => {
    const cases = {
      'süresi dolmuş': (dir) => {
        const f = generateSelfSigned({ hosts: ['corp.example'], organization: 'Customer Corp', now: new Date(Date.now() - 800 * DAY) });
        fs.writeFileSync(files(dir).crt, f.certPem);
        fs.writeFileSync(files(dir).key, f.keyPem);
        return 'existing_unusable';
      },
      'anahtar uyuşmuyor': (dir) => {
        const f = generateSelfSigned({ hosts: ['corp.example'], organization: 'Customer Corp' });
        fs.writeFileSync(files(dir).crt, f.certPem);
        fs.writeFileSync(files(dir).key, generateSelfSigned({ hosts: ['other.example'] }).keyPem);
        return 'existing_unusable';
      },
      'yalnız anahtar var': (dir) => {
        fs.writeFileSync(files(dir).key, generateSelfSigned({ hosts: ['corp.example'] }).keyPem);
        return 'existing_incomplete';
      },
      'sertifika dosyası okunamıyor': (dir) => {
        fs.writeFileSync(files(dir).crt, 'this is not a certificate');
        fs.writeFileSync(files(dir).key, generateSelfSigned({ hosts: ['corp.example'] }).keyPem);
        return 'existing_incomplete';
      },
    };
    for (const [name, setup] of Object.entries(cases)) {
      const dir = tmp();
      const note = setup(dir);
      const snapshot = fs.readdirSync(dir).map((f) => [f, fs.readFileSync(path.join(dir, f), 'utf8')]);
      const r = ensureCertificate({ dir, hosts: HOSTS });
      assert.equal(r.persisted, false, name);
      assert.equal(r.note, note, name);
      assert.ok(r.certPem && r.keyPem, `${name}: yine de çalışan bir sertifika dönmeli`);
      assert.deepEqual(fs.readdirSync(dir).map((f) => [f, fs.readFileSync(path.join(dir, f), 'utf8')]), snapshot, `${name}: dosyalara dokunulmamalı`);
    }
  });

  it('dizin yazılabilir değilse sertifika bellekte kalır (persisted=false)', () => {
    if (process.platform === 'win32' || (process.getuid && process.getuid() === 0)) return;
    const dir = tmp();
    fs.chmodSync(dir, 0o500);
    try {
      const r = ensureCertificate({ dir: path.join(dir, 'tls'), hosts: HOSTS });
      assert.equal(r.persisted, false);
      assert.equal(r.note, 'not_writable');
      assert.ok(new crypto.X509Certificate(r.certPem).checkHost('qs.example.test'));
    } finally {
      fs.chmodSync(dir, 0o700);
    }
  });

  it('prepareDirs: secrets 0700, secrets/tls 0755 (install.sh ile aynı)', () => {
    const repo = tmp();
    prepareDirs(repo);
    assert.equal(mode(path.join(repo, 'secrets')), 0o700);
    assert.equal(mode(tlsDir(repo)), 0o755);
    prepareDirs(repo); // yinelenebilir
  });
});

describe('runner — ek sertifika adı', () => {
  it('buildInstallArgs: geçerli ek adlar --set GATEWAY_TLS_EXTRA_HOSTS ile verilir, geçersizler atılır', async () => {
    const value = (await import('../lib/validate.mjs')).validateOptions(await validOptions(), { existingAdmin: false }).value;
    assert.ok(!buildInstallArgs(value).some((a) => a.startsWith('GATEWAY_TLS_EXTRA_HOSTS')));
    const args = buildInstallArgs(value, { tlsExtraHosts: ['qs.lab.example', 'bad host', '10.9.8.7', 'x;rm -rf /'] });
    const i = args.indexOf('GATEWAY_TLS_EXTRA_HOSTS=qs.lab.example,10.9.8.7');
    assert.ok(i > 0 && args[i - 1] === '--set', args.join(' '));
  });
});

// ------------------------------------------------------------------------------------------------ server

async function boot(envExtra = {}, args = [], prepare = () => {}) {
  const sandbox = await makeSandbox(envExtra);
  prepare(sandbox);
  const wizard = await startWizard(sandbox, args, { QS_INSTALLER_SNIFF_MS: '400' });
  live.push(() => wizard.stop(), () => sandbox.cleanup());
  return { sandbox, wizard };
}

const rawSocket = (port, bytes, { waitMs = 3000 } = {}) =>
  new Promise((resolve) => {
    const s = net.connect(port, '127.0.0.1');
    const chunks = [];
    const t0 = Date.now();
    const timer = setTimeout(() => { s.destroy(); resolve({ data: Buffer.concat(chunks).toString('utf8'), closedByServer: false, ms: Date.now() - t0 }); }, waitMs);
    s.on('connect', () => { if (bytes) s.write(bytes); });
    s.on('data', (c) => chunks.push(c));
    s.on('close', () => { clearTimeout(timer); resolve({ data: Buffer.concat(chunks).toString('utf8'), closedByServer: true, ms: Date.now() - t0 }); });
    s.on('error', () => {});
  });

describe('sunucu — HTTPS', () => {
  it('TLS 1.2+ ve HTTP/1.1 ile sunar; sertifikanın parmak izi hazır satırında, oturum bilgisinde ve el sıkışmada aynıdır; çerez Secure', async () => {
    const { wizard } = await boot();
    assert.equal(wizard.scheme, 'https');
    const login = await wizard.client.login(wizard.token);
    assert.equal(login.status, 200);
    assert.ok(['TLSv1.2', 'TLSv1.3'].includes(login.tls.protocol), login.tls.protocol);
    assert.equal(login.tls.fingerprint, wizard.fingerprint);
    assert.equal(login.json.info.tls.fingerprint, wizard.fingerprint, 'arayüz de parmak izini gösterebilmeli');
    assert.equal(login.json.info.tls.source, 'generated');
    const cookie = login.headers.get('set-cookie');
    assert.match(cookie, /HttpOnly/);
    assert.match(cookie, /SameSite=Strict/);
    assert.match(cookie, /; Secure/, 'HTTPS üzerinden verilen oturum çerezi Secure olmalı');
    // the certificate file and the served one are the same
    assert.equal(new crypto.X509Certificate(wizard.certPem).fingerprint256, wizard.fingerprint);
    // TLS 1.1 and below are rejected
    const old = await new Promise((resolve) => {
      const s = tls.connect({ host: '127.0.0.1', port: wizard.port, rejectUnauthorized: false, maxVersion: 'TLSv1.1' }, () => { s.destroy(); resolve(true); });
      s.on('error', () => resolve(false));
    });
    assert.equal(old, false, 'TLS 1.1 ile bağlanılamamalı');
  });

  it('aynı porttaki düz HTTP, https adresine yönlendirilir; yalnızca /healthz düz yanıt verir; yabancı Host reddedilir', async () => {
    const { wizard } = await boot();
    const plain = `http://127.0.0.1:${wizard.port}`;
    const r = await httpRequest(`${plain}/web/app.js?x=1&y=%C3%BC`);
    assert.equal(r.status, 307);
    assert.equal(r.headers.location, `https://127.0.0.1:${wizard.port}/web/app.js?x=1&y=%C3%BC`);
    assert.equal(r.headers['cache-control'], 'no-store');
    const post = await httpRequest(`${plain}/api/install/start`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: '{}' });
    assert.equal(post.status, 307, 'düz POST yönlendirilir; hiçbir API düz HTTP ile çalışmaz');
    assert.equal((await httpRequest(`${plain}/healthz`)).status, 200);
    assert.equal((await httpRequest(`${plain}/`, { headers: { host: 'evil.example' } })).status, 421);
    // an absolute-form request target and an invalid Host cannot change the redirect target
    const abs = await rawSocket(wizard.port, `GET http://evil.example/ HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n`);
    assert.match(abs.data, /^HTTP\/1\.1 400/);
    const bad = await rawSocket(wizard.port, `GET / HTTP/1.1\r\nHost: 127.0.0.1/evil\r\nConnection: close\r\n\r\n`);
    assert.match(bad.data, /^HTTP\/1\.1 (400|421)/);
    // the token fragment (#t=...) never goes to the server, so it is not in the redirect either
    assert.ok(!JSON.stringify(r.headers).includes(wizard.token));
  });

  it('sessiz bağlantı bir süre sonra kapatılır, çöp veri düz HTTP sayılıp 400 alır, bozuk TLS el sıkışması sunucuyu düşürmez', async () => {
    const { wizard } = await boot();
    const silent = await rawSocket(wizard.port, null, { waitMs: 5000 });
    assert.equal(silent.closedByServer, true, 'ilk baytı göndermeyen bağlantı kapatılmalı');
    assert.ok(silent.ms >= 300 && silent.ms < 4000, `süre ${silent.ms} ms`);
    const junk = await rawSocket(wizard.port, 'NOT-HTTP\r\n\r\n');
    assert.match(junk.data, /^HTTP\/1\.1 400/);
    const broken = await rawSocket(wizard.port, Buffer.from([0x16, 0x03, 0x01, 0x00, 0x05, 0x61, 0x62, 0x63, 0x64, 0x65]));
    assert.equal(broken.closedByServer, true);
    assert.equal((await wizard.client.get('/healthz')).status, 200, 'sunucu çalışmaya devam eder');
  });

  it('sertifika yeniden başlatmada aynı kalır; secrets/tls izinleri: dizin 0755, sertifika 0644, anahtar 0600; sertifika makinenin adlarını kapsar', async () => {
    const sandbox = await makeSandbox();
    live.push(() => sandbox.cleanup());
    const first = await startWizard(sandbox, [], { QS_INSTALLER_SNIFF_MS: '400' });
    const fp = first.fingerprint;
    const sec = path.join(sandbox.dir, 'secrets');
    assert.equal(fs.statSync(sec).mode & 0o777, 0o700);
    assert.equal(fs.statSync(path.join(sec, 'tls')).mode & 0o777, 0o755);
    assert.equal(fs.statSync(path.join(sec, 'tls', 'server.crt')).mode & 0o777, 0o644);
    assert.equal(fs.statSync(path.join(sec, 'tls', 'server.key')).mode & 0o777, 0o600);
    const x = new crypto.X509Certificate(first.certPem);
    for (const name of ['localhost']) assert.ok(x.checkHost(name), name);
    for (const ip of ['127.0.0.1', '::1']) assert.ok(x.checkIP(ip), ip);
    first.child.kill('SIGKILL');
    await first.waitExit();
    const second = await startWizard(sandbox, [], { QS_INSTALLER_SNIFF_MS: '400' });
    live.push(() => second.stop());
    assert.equal(second.fingerprint, fp, 'aynı kurulum dizininde aynı sertifika kullanılmalı (tarayıcı uyarısı bir kez onaylanır)');
  });

  it('--allow-host adı sertifikaya da eklenir ve Host denetimini geçer', async () => {
    const { wizard } = await boot({}, ['--allow-host', 'qs.lab.example']);
    assert.ok(new crypto.X509Certificate(wizard.certPem).checkHost('qs.lab.example'));
    await wizard.client.login(wizard.token);
    const r = await httpRequest(`${wizard.base}/healthz`, { headers: { host: 'qs.lab.example' }, ca: wizard.certPem, fingerprint: wizard.fingerprint });
    assert.equal(r.status, 200);
  });

  it('secrets/tls içinde başkasının sertifikası varsa o sunulur ve dosyalar değişmez', async () => {
    const foreign = generateSelfSigned({ hosts: ['corp.example', '127.0.0.1', 'localhost'], organization: 'Customer Corp' });
    let snapshot;
    const { wizard, sandbox } = await boot({}, [], (sb) => {
      const dir = path.join(sb.dir, 'secrets', 'tls');
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(path.join(dir, 'server.crt'), foreign.certPem);
      fs.writeFileSync(path.join(dir, 'server.key'), foreign.keyPem, { mode: 0o600 });
      snapshot = [foreign.certPem, foreign.keyPem];
    });
    assert.equal(wizard.fingerprint, foreign.fingerprint);
    const login = await wizard.client.login(wizard.token);
    assert.equal(login.json.info.tls.source, 'existing');
    assert.deepEqual([fs.readFileSync(path.join(sandbox.dir, 'secrets', 'tls', 'server.crt'), 'utf8'), fs.readFileSync(path.join(sandbox.dir, 'secrets', 'tls', 'server.key'), 'utf8')], snapshot);
  });

  it('--http yalnızca yerel kullanımdır: --local-only olmadan reddedilir; verilince düz HTTP sunar (çerez Secure değil, sertifika yok)', async () => {
    const dir = path.dirname(fileURLToPath(import.meta.url));
    const server = path.join(dir, '..', 'server.mjs');
    const sandbox = await makeSandbox();
    live.push(() => sandbox.cleanup());
    const bad = spawnSync(process.execPath, [server, '--http', '--host', '0.0.0.0', '--repo', sandbox.dir, '--no-open', '--lang', 'tr'], { encoding: 'utf8', env: sandbox.env }); // the sandbox's stand-in docker: the refusal must not depend on a running engine on the test machine
    assert.equal(bad.status, 2);
    assert.match(bad.stderr, /--http yalnızca yerel/);
    assert.ok(!fs.existsSync(path.join(sandbox.dir, 'secrets', 'tls', 'server.crt')), 'reddedilince sertifika üretilmemeli');
    const wizard = await startWizard(sandbox, ['--http', '--local-only']);
    live.push(() => wizard.stop());
    assert.equal(wizard.scheme, 'http');
    assert.equal(wizard.fingerprint, '');
    const login = await wizard.client.login(wizard.token);
    assert.equal(login.status, 200);
    assert.ok(!/; Secure/.test(login.headers.get('set-cookie')), 'düz HTTP çerezi Secure olamaz');
    assert.equal(login.json.info.tls, null);
    assert.equal((await wizard.client.get('/api/preflight')).status, 200, 'yönlendirme yok');
  });
});

describe('sunucu — kurulum ve ön kapı sertifikası', () => {
  it('kurulum, tarayıcıya bağlanılan adı ön kapı sertifikasına ekler; sertifika dosyaları install.sh ile ön kapının okuyabileceği 0644 olur', async () => {
    const { wizard, sandbox } = await boot({}, ['--allow-host', 'qs.lab.example']);
    await wizard.client.login(wizard.token);
    const opts = await validOptions({ profiles: { restore: false, updater: false } });
    // as if connected with a foreign Host: the wizard should add the name in the request header to the front-door certificate
    const res = await wizard.client.raw('POST', '/api/install/start', { body: opts, headers: { host: 'qs.lab.example' } });
    assert.equal(res.status, 202, res.text);
    const st = await wizard.client.waitPhase('succeeded', { timeout: 60000 });
    assert.equal(st.result.tls, 'on');
    assert.equal(st.result.tls_source, 'self-signed', 'sahte ön kapı self-signed bildirir');
    assert.match(st.result.ui_url, /^https:\/\//);
    const env = sandbox.readEnv();
    assert.match(env, /^GATEWAY_TLS=on$/m);
    assert.match(env, /^GATEWAY_TLS_EXTRA_HOSTS=qs\.lab\.example$/m);
    const hosts = env.match(/^GATEWAY_TLS_HOSTS=(.*)$/m)[1].split(',');
    assert.ok(hosts.includes('10.1.2.3') && hosts.includes('qs.lab.example'), hosts.join(','));
    for (const f of ['server.crt', 'server.key']) assert.equal(fs.statSync(path.join(sandbox.dir, 'secrets', 'tls', f)).mode & 0o777, 0o644, `${f}: ön kapı (uid 65534) okuyabilmeli`);
    assert.equal(fs.statSync(path.join(sandbox.dir, 'secrets')).mode & 0o777, 0o700, 'üst dizin kapalı kalır');
    assert.equal(new crypto.X509Certificate(fs.readFileSync(path.join(sandbox.dir, 'secrets', 'tls', 'server.crt'))).fingerprint256, wizard.fingerprint, 'ön kapının içe aktaracağı dosya, sihirbazın sunduğu sertifikadır');
    // the password, key and token must not leak into the log
    const all = JSON.stringify(st.lines);
    assert.ok(!all.includes('PRIVATE KEY') && !all.includes(wizard.token));
  });

  it('web arayüzü: parmak izi ve sertifika açıklaması iki dilde tanımlı', async () => {
    const { wizard } = await boot();
    await wizard.client.login(wizard.token);
    const i18n = (await wizard.client.get('/web/i18n.js')).text;
    for (const key of ['tls.chip', 'tls.help', 'done.certificate', 'done.certificate.note', 'done.certificate.off']) {
      assert.equal((i18n.match(new RegExp(`'${key.replace(/\./g, '\\.')}'`, 'g')) || []).length >= 2, true, `${key} TR ve EN'de tanımlı olmalı`);
    }
  });
});

// install.sh also makes the same files 0644 when running alone (without the wizard)
describe('install.sh — secrets/tls', () => {
  it('sihirbazın bıraktığı 0600 anahtarı ön kapının okuyabilmesi için 0644 yapar', async () => {
    const sandbox = await makeSandbox();
    live.push(() => sandbox.cleanup());
    const dir = path.join(sandbox.dir, 'secrets', 'tls');
    fs.mkdirSync(dir, { recursive: true, mode: 0o755 });
    const g = generateSelfSigned({ hosts: ['qs.example.test'] });
    fs.writeFileSync(path.join(dir, 'server.crt'), g.certPem, { mode: 0o644 });
    fs.writeFileSync(path.join(dir, 'server.key'), g.keyPem, { mode: 0o600 });
    const r = await runInstall(sandbox, ['--yes', '--no-start', ...Object.entries(sandbox.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`])]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(fs.statSync(path.join(dir, 'server.key')).mode & 0o777, 0o644);
  });
});
