// install.sh --reset-password (2.0.141): resetting a forgotten local account password from the server console. A fake docker is used (fixtures/shim/docker);
// no real container is touched. The command itself (control-plane -reset-password) is tested in the Go tests; here the wrapper: it finds the container,
// runs the right command, passes the exit code and standard output on as they are, and touches nothing else.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
const tmps = [];
afterEach(() => {
  while (boxes.length) boxes.pop().cleanup();
  while (tmps.length) fs.rmSync(tmps.pop(), { recursive: true, force: true });
});
async function box(env) {
  const b = await makeSandbox(env);
  boxes.push(b);
  return b;
}
const up = (b, svc = 'control-plane') => {
  fs.mkdirSync(path.join(b.dir, '.fake-docker'), { recursive: true });
  fs.writeFileSync(path.join(b.dir, '.fake-docker', `up_${svc}`), '');
};
// The last password recovery call (full command line) in the fake docker's call log; empty if there is none.
const resetArgs = (b) => b.calls().split('\n').filter((l) => l.includes('-reset-password')).pop() || '';

describe('install.sh --reset-password', () => {
  it('--help seçeneği ve çıkış kodlarını anlatır', async () => {
    const b = await box();
    const r = await runInstall(b, ['--help']);
    assert.equal(r.code, 0);
    for (const t of ['--reset-password USER', '--reset-mfa', 'I forgot my password', 'server console']) assert.ok(r.stdout.includes(t), `${t} yardımda yok`);
  });

  it('çalışan control-plane konteynerinde komutu çalıştırır; parola yalnız stdout\'a, komut satırında parola yok, kurulum/yapılandırma değişmez', async () => {
    const b = await box();
    up(b);
    const r = await runInstall(b, ['--reset-password', 'accessmgr'], { SUDO_USER: 'ops1' });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(r.stdout, 'Fake-Temp-Pa55w0rd!\n');
    assert.ok(!r.stderr.includes('Fake-Temp'), 'parola stderr\'e yazılmamalı');
    const args = resetArgs(b);
    assert.match(args, /^docker compose exec -T -e QS_RECOVERY_OPERATOR=ops1 control-plane \.\/control-plane -reset-password --user accessmgr$/);
    assert.ok(!/--reset-mfa|assword=|--password/.test(args), args);
    // only container lookup and the command: no install, .env, build or start
    const calls = b.calls();
    assert.ok(!/compose (up|build|down|stop|rm)\b/.test(calls), calls);
    assert.equal(b.readEnv(), '', '.env oluşturulmamalı');
    assert.ok(!fs.existsSync(path.join(b.dir, 'secrets')), 'secrets/ oluşturulmamalı');
  });

  it('--reset-mfa komuta iletilir', async () => {
    const b = await box();
    up(b);
    const r = await runInstall(b, ['--reset-password', 'accessmgr', '--reset-mfa']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(resetArgs(b), /-reset-password --user accessmgr --reset-mfa$/);
  });

  it('komutun çıkış kodları olduğu gibi aktarılır; denetim/MFA uyarıları yazılır', async () => {
    const b = await box();
    up(b);
    for (const rc of [1, 3, 4, 5, 6, 7]) {
      const r = await runInstall(b, ['--reset-password', 'accessmgr'], { FAKE_DOCKER_RESET_RC: String(rc) });
      assert.equal(r.code, rc, `çıkış ${rc}`);
      assert.equal(r.stdout, '', 'hata durumunda parola yazılmaz (sahte komut yazmaz)');
      if (rc === 4) assert.match(r.stderr, /denetim kaydı yazılamadı/);
      if (rc === 7) assert.match(r.stderr, /iki adımlı doğrulama sıfırlanamadı/);
      if (rc === 1) assert.match(r.stderr, /hiçbir şey değişmedi/);
    }
  });

  it('control-plane konteyneri çalışmıyorsa komutu çalıştırmadan anlaşılır hata verir ve doğrudan komutu gösterir', async () => {
    const b = await box();
    const r = await runInstall(b, ['--reset-password', 'accessmgr'], { QS_NODE_DIR: path.join(b.dir, 'yok') });
    assert.equal(r.code, 1);
    assert.match(r.stderr, /control-plane konteyneri bulunamadı/);
    assert.match(r.stderr, /docker compose exec -T control-plane \.\/control-plane -reset-password --user accessmgr/);
    assert.equal(resetArgs(b), '', 'konteyner yokken komut çalıştırılmamalı');
  });

  it('bu dizinde konteyner yoksa sihirbazla kurulmuş küme düğümü (qubesight-node) denenir', async () => {
    const b = await box({ FAKE_DOCKER_PS_ONLY_PROJ: 'qubesight-node' });
    up(b);
    const node = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-node-'));
    tmps.push(node);
    fs.writeFileSync(path.join(node, 'docker-compose.yml'), 'services: {}\n');
    const r = await runInstall(b, ['--reset-password', 'accessmgr'], { QS_NODE_DIR: node });
    assert.equal(r.code, 0, r.stderr);
    assert.match(resetArgs(b), /^docker compose -p qubesight-node exec -T -e QS_RECOVERY_OPERATOR=\S+ control-plane \.\/control-plane -reset-password --user accessmgr$/);
    // if the node directory does not exist, an error under the same condition
    const none = await runInstall(b, ['--reset-password', 'accessmgr'], { QS_NODE_DIR: path.join(node, 'yok') });
    assert.equal(none.code, 1);
  });

  it('geçersiz kullanım reddedilir ve hiçbir şey çalıştırılmaz', async () => {
    const b = await box();
    up(b);
    for (const [args, re] of [
      [['--reset-password'], /bir kullanıcı adı ister/],
      [['--reset-mfa'], /yalnız --reset-password/],
      [['--reset-password', 'accessmgr', '--yes'], /başka seçeneklerle birlikte kullanılmaz/],
      [['--yes', '--reset-password', 'accessmgr'], /başka seçeneklerle birlikte kullanılmaz/],
      [['--reset-password', 'a b'], /geçersiz kullanıcı adı/],
      [['--reset-password', 'x;rm -rf /'], /geçersiz kullanıcı adı/],
      [['--reset-password', 'ab'], /geçersiz kullanıcı adı/],
      [['--reset-password', '--reset-mfa'], /geçersiz kullanıcı adı|bir kullanıcı adı/],
    ]) {
      const r = await runInstall(b, args);
      assert.equal(r.code, 1, `${args.join(' ')} reddedilmeli`);
      assert.match(r.stderr, re, args.join(' '));
    }
    assert.equal(resetArgs(b), '');
    assert.equal(b.readEnv(), '');
  });
});
