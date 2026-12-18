// Message language of install.sh / uninstall.sh: English by default, Turkish with --messages tr or QS_INSTALL_LANG=tr.
// (helpers.mjs sets QS_INSTALL_LANG=tr for the other tests, so every other assertion proves the Turkish path unchanged; here the default is restored.)
// --language tr|en is a different switch (the product's default language) and must keep working in both message languages.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { EventEmitter } from 'node:events';
import { Readable } from 'node:stream';
import { makeSandbox, runInstall } from './helpers.mjs';
import { InstallRunner, hintFor } from '../lib/runner.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box() {
  const b = await makeSandbox();
  delete b.env.QS_INSTALL_LANG; // the default: no environment variable at all
  boxes.push(b);
  return b;
}
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const TURKISH_LETTERS = /[çğıöşüÇĞİÖŞÜ]/;
// Lines relayed from other programs are not install.sh's own text: [kafka-auth] comes from pipeline/redpanda/kafka-auth.sh, [küme]/[kasa] (older) and [cluster]/[vault] from the control-plane CLI.
const own = (out) => out.split('\n').filter((l) => !/^\[(kafka-auth|küme|kasa|cluster|vault)\]/.test(l)).join('\n');

function runUninstall(b, args, env = {}) {
  return new Promise((resolve) => {
    const child = spawn('bash', [path.join(b.dir, 'uninstall.sh'), ...args], { cwd: b.dir, env: { ...b.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (c) => (stdout += c));
    child.stderr.on('data', (c) => (stderr += c));
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });
}

describe('install.sh message language', () => {
  it('default is English: [install] prefix, no Turkish letters on a normal run (even on a Turkish server locale)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], { LANG: 'tr_TR.UTF-8', LC_ALL: 'tr_TR.UTF-8' });
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /\[install\] /);
    assert.doesNotMatch(r.stdout, /\[kurulum\]/);
    assert.match(r.stdout, /--no-start: the services were not started/);
    assert.doesNotMatch(r.stdout + r.stderr, TURKISH_LETTERS, 'English mode must not print Turkish letters');
  });

  it('a full run prints the English summary (no Turkish letters) and --messages tr the Turkish one', async () => {
    const b = await box();
    const en = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(en.code, 0, en.stderr);
    assert.match(en.stdout, /QubeSight installation is complete\./);
    assert.match(en.stdout, /Data retention +hot: /);
    assert.match(en.stdout, /Remove all +\.\/uninstall\.sh/);
    assert.doesNotMatch(own(en.stdout + en.stderr), TURKISH_LETTERS, 'English mode must not print Turkish letters');
    const tr = await runInstall(b, ['--messages', 'tr', '--yes', ...setPorts(b)]);
    assert.equal(tr.code, 0, tr.stderr);
    assert.match(tr.stdout, /QubeSight kurulumu tamamlandı\./);
    assert.match(tr.stdout, /Veri saklama +sıcak: /);
  });

  it('unknown option and a missing value fail with English text', async () => {
    const b = await box();
    const bad = await runInstall(b, ['--nope']);
    assert.equal(bad.code, 1);
    assert.match(bad.stderr, /\[error\] Unknown option: --nope \(use --help for help\)/);
    const missing = await runInstall(b, ['--public-host']);
    assert.equal(missing.code, 1);
    assert.match(missing.stderr, /\[error\] --public-host needs a value/);
    const range = await runInstall(b, ['--yes', '--no-start', '--hot-days', '3']);
    assert.equal(range.code, 1);
    assert.match(range.stderr, /--hot-days must be an integer between 7 and 3650/);
    assert.doesNotMatch(bad.stderr + missing.stderr + range.stderr, TURKISH_LETTERS);
  });

  it('--messages tr switches to Turkish; QS_INSTALL_LANG=tr does the same; the flag wins over the environment', async () => {
    const b = await box();
    const flag = await runInstall(b, ['--messages', 'tr', '--nope']);
    assert.match(flag.stderr, /\[hata\] Bilinmeyen seçenek: --nope \(yardım için --help\)/);
    const eq = await runInstall(b, ['--messages=tr', '--nope']);
    assert.match(eq.stderr, /\[hata\] Bilinmeyen seçenek/);
    const env = await runInstall(b, ['--nope'], { QS_INSTALL_LANG: 'tr' });
    assert.match(env.stderr, /\[hata\] Bilinmeyen seçenek/);
    const override = await runInstall(b, ['--messages', 'en', '--nope'], { QS_INSTALL_LANG: 'tr' });
    assert.match(override.stderr, /\[error\] Unknown option: --nope/);
    const run = await runInstall(b, ['--messages', 'tr', '--yes', '--no-start', ...setPorts(b)]);
    assert.equal(run.code, 0, run.stderr);
    assert.match(run.stdout, /\[kurulum\] /);
    assert.match(run.stdout, /--no-start: servisler başlatılmadı/);
  });

  it('a bad --messages value fails (an unusable environment value falls back to English)', async () => {
    const b = await box();
    const bad = await runInstall(b, ['--messages', 'de', '--yes']);
    assert.equal(bad.code, 1);
    assert.match(bad.stderr, /Invalid --messages value: de \(use tr or en\)/);
    const noValue = await runInstall(b, ['--messages']);
    assert.equal(noValue.code, 1);
    assert.match(noValue.stderr, /--messages needs tr or en/);
    const env = await runInstall(b, ['--nope'], { QS_INSTALL_LANG: 'fr' });
    assert.match(env.stderr, /\[error\] Unknown option: --nope/);
  });

  it('--language still sets the product language, independent of the message language', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--language', 'tr', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.readEnv(), /^QUBESIGHT_DEFAULT_LANGUAGE=tr$/m);
    assert.match(r.stdout, /\[install\] /);
    const bad = await runInstall(b, ['--language', 'de', '--yes', '--no-start']);
    assert.match(bad.stderr, /--language must be tr or en/);
  });

  it('##QS machine tokens do not change with the message language', async () => {
    const b = await box();
    const en = await runInstall(b, ['--yes', '--no-start', '--progress', ...setPorts(b)]);
    const tr = await runInstall(b, ['--messages', 'tr', '--yes', '--no-start', '--progress', ...setPorts(b)]);
    const stages = (o) => o.split('\n').filter((l) => /^##QS stage \S+ (start|ok|skip)\b/.test(l)).map((l) => l.replace(/\s+\S.*$/, '') && l.split(' ').slice(0, 4).join(' '));
    assert.ok(stages(en.stdout).length > 3);
    assert.deepEqual(stages(en.stdout), stages(tr.stdout));
  });

  it('generated boot scripts default to English when systemd starts them (no unit Environment line)', async () => {
    const b = await box();
    b.env.FAKE_DOCKER_NETWORK_BACKEND = 'netavark';
    const sh = fs.readFileSync(path.join(b.dir, 'install.sh'), 'utf8');
    assert.doesNotMatch(sh, /^Environment=QS_MSG_LANG/m);
    assert.match(sh, /^export QS_MSG_LANG/m);
    assert.match(sh, /^QS_MSG_LANG="\$\{QS_MSG_LANG:-en\}"/m);
  });
});

describe('uninstall.sh message language', () => {
  it('default is English; --messages tr and QS_INSTALL_LANG=tr give Turkish; a bad value fails', async () => {
    const b = await box();
    const bad = await runUninstall(b, ['--nope']);
    assert.equal(bad.code, 2);
    assert.match(bad.stderr, /Unknown option: --nope \(\.\/uninstall\.sh --help\)/);
    const trFlag = await runUninstall(b, ['--messages', 'tr', '--nope']);
    assert.match(trFlag.stderr, /Bilinmeyen seçenek: --nope/);
    const trEnv = await runUninstall(b, ['--nope'], { QS_INSTALL_LANG: 'tr' });
    assert.match(trEnv.stderr, /Bilinmeyen seçenek: --nope/);
    const worse = await runUninstall(b, ['--messages', 'de']);
    assert.equal(worse.code, 2);
    assert.match(worse.stderr, /Invalid --messages value: de/);
  });

  it('a removal run prints English only, with the [uninstall] prefix', async () => {
    const b = await box();
    const inst = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(inst.code, 0, inst.stderr);
    const r = await runUninstall(b, ['--yes']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /This will remove the 'qubesight' installation/);
    assert.match(r.stdout, /\[uninstall\] Removing containers\.\.\./);
    assert.match(r.stdout, /\[uninstall\] Done: 'qubesight' was removed/);
    assert.doesNotMatch(r.stdout + r.stderr, TURKISH_LETTERS);
  });
});

describe('web wizard language -> install.sh message language', () => {
  const spawnProbe = (lang, inherited = {}) => {
    const seen = [];
    const spawnFn = (cmd, args, opts) => {
      seen.push(opts.env);
      const child = new EventEmitter();
      child.stdout = Readable.from([]);
      child.stderr = Readable.from([]);
      child.pid = 0;
      setTimeout(() => child.emit('close', 0, null), 5);
      return child;
    };
    const runner = new InstallRunner({ repo: '/nonexistent', installScript: 'install.sh', env: { PATH: '/usr/bin', ...inherited }, spawnFn, lang });
    return runner.startGateway().then(() => seen[0]);
  };

  it('the wizard language is passed to install.sh as QS_INSTALL_LANG', async () => {
    assert.equal((await spawnProbe('en')).QS_INSTALL_LANG, 'en');
    assert.equal((await spawnProbe('tr')).QS_INSTALL_LANG, 'tr');
    assert.equal((await spawnProbe('en', { QS_INSTALL_LANG: 'tr' })).QS_INSTALL_LANG, 'en', 'the wizard language wins over an inherited value');
    assert.equal((await spawnProbe('', { QS_INSTALL_LANG: 'tr' })).QS_INSTALL_LANG, 'tr', 'no wizard language: the inherited value stays');
  });

  it('error hints recognise install.sh failures in both message languages', () => {
    const pairs = [
      ['Şu portlar başka bir süreç tarafından kullanılıyor: 3000', 'These ports are in use by another process: 3000', 'port_in_use'],
      ['Süre doldu; hazır olmayan servisler: ui', 'Timed out; services that are not ready: ui', 'unhealthy'],
      ['docker compose build başarısız: x', 'docker compose build failed: x', 'build_failed'],
      ['Bu sunucu internete (Docker Hub) çıkamıyor: imajlar derlenemez', 'This server cannot reach the internet (Docker Hub): the images cannot be built', 'offline_images'],
      ['images/a.tar bozuk (SHA-256 uyuşmuyor: beklenen x)', 'images/a.tar is corrupt (SHA-256 does not match: expected x)', 'bundle_corrupt'],
    ];
    for (const [tr, en, hint] of pairs) {
      assert.equal(hintFor(tr), hint, tr);
      assert.equal(hintFor(en), hint, en);
    }
    assert.equal(hintFor('Yedek yeri', 'restore_data'), 'restore_failed');
    assert.equal(hintFor('The backup was taken with a newer version (schema): an installation package of version 2.0.1 or newer is needed.', 'restore_data'), 'restore_schema_newer');
    assert.equal(hintFor("The SFTP server's key was not approved (the server presented: SHA256:x).", 'restore_data'), 'restore_host_key');
  });
});
