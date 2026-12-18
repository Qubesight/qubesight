// setup.sh (prerequisite check): language (--lang, QS_INSTALL_LANG, default English; the locale is not used) and Podman detection (2.0.138 EC2 P5, P6) and the Podman boot service's
// --check-only report (P1). A fake docker/podman/systemctl is used; only --check-only is run (nothing is installed, the wizard is not opened).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { after, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { REPO } from './helpers.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const FX = path.join(HERE, 'fixtures');
// Real docker/podman must not be on PATH: a directory carrying only node + system tools.
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-setup-sh-'));
const nodeBin = path.join(tmp, 'bin');
fs.mkdirSync(nodeBin);
fs.symlinkSync(process.execPath, path.join(nodeBin, 'node'));
const npm = path.join(path.dirname(process.execPath), 'npm');
if (fs.existsSync(npm)) fs.symlinkSync(npm, path.join(nodeBin, 'npm'));
// System tools without any container engine: a CI runner has a real docker in /usr/bin, which must not be visible to these tests.
const sysBin = path.join(tmp, 'sysbin');
fs.mkdirSync(sysBin);
for (const d of ['/usr/bin', '/bin']) {
  let names = [];
  try { names = fs.readdirSync(d); } catch { /* directory missing */ }
  for (const n of names) {
    if (/^(docker|podman|docker-compose|podman-compose)/.test(n)) continue;
    try { fs.symlinkSync(path.join(d, n), path.join(sysBin, n)); } catch { /* same name already linked */ }
  }
}
after(() => fs.rmSync(tmp, { recursive: true, force: true }));

function setup(args, { env = {}, dirs = ['shim'] } = {}) {
  const PATH = [...dirs.map((d) => path.join(FX, d)), nodeBin, sysBin].join(':');
  const r = spawnSync('bash', [path.join(REPO, 'setup.sh'), ...args], {
    env: { PATH, HOME: tmp, FAKE_DOCKER_STATE: path.join(tmp, 'fd'), FAKE_SYSTEMCTL_STATE: path.join(tmp, 'sd'), ...env },
    encoding: 'utf8',
  });
  return { code: r.status, out: r.stdout + r.stderr };
}

describe('setup.sh dili (P5)', () => {
  it('varsayılan İngilizce (yerel ayar Türkçe olsa da); --lang ve QS_INSTALL_LANG Türkçe seçer; --lang env\'i ezer', () => {
    assert.match(setup(['--check-only']).out, /Checking the QubeSight installation prerequisites[\s\S]*All prerequisites are met/);
    assert.match(setup(['--check-only'], { env: { LANG: 'en_US.UTF-8' } }).out, /All prerequisites are met/);
    assert.match(setup(['--check-only'], { env: { LANG: 'C.UTF-8' } }).out, /All prerequisites are met/);
    // 2.0.141: the server locale no longer selects Turkish (same rule as install.sh)
    assert.match(setup(['--check-only'], { env: { LANG: 'tr_TR.UTF-8' } }).out, /All prerequisites are met/);
    assert.match(setup(['--check-only'], { env: { LC_ALL: 'tr_TR.UTF-8', LANG: 'tr_TR.UTF-8' } }).out, /All prerequisites are met/);
    assert.match(setup(['--check-only', '--lang', 'tr'], { env: { LANG: 'en_US.UTF-8' } }).out, /ön koşulları denetleniyor[\s\S]*Tüm ön koşullar tamam/);
    assert.match(setup(['--check-only'], { env: { QS_INSTALL_LANG: 'tr' } }).out, /Tüm ön koşullar tamam/);
    assert.match(setup(['--check-only'], { env: { QS_INSTALL_LANG: 'en' } }).out, /All prerequisites are met/);
    assert.match(setup(['--check-only', '--lang', 'en'], { env: { QS_INSTALL_LANG: 'tr' } }).out, /All prerequisites are met/);
    assert.match(setup(['--check-only', '--lang', 'tr'], { env: { QS_INSTALL_LANG: 'en' } }).out, /Tüm ön koşullar tamam/);
    assert.equal(setup(['--check-only', '--lang', 'de']).code, 2);
    assert.equal(setup(['--check-only'], { env: { QS_INSTALL_LANG: 'de' } }).code, 2);
  });

  it('eksik motor iletisi de dile uyar', () => {
    const en = setup(['--check-only'], { dirs: [] });
    assert.equal(en.code, 1);
    assert.match(en.out, /Docker Engine is not installed/);
    assert.match(en.out, /Prerequisites are missing/);
    const tr = setup(['--check-only'], { dirs: [], env: { QS_INSTALL_LANG: 'tr' } });
    assert.match(tr.out, /Docker Engine kurulu değil/);
  });
});

describe('setup.sh Podman (P6) ve açılış servisi raporu (P1)', () => {
  const podman = { FAKE_DOCKER_NETWORK_BACKEND: 'netavark' };
  it('çalışan Podman "Docker Engine çalışmıyor" denmeden kabul edilir; kurulu olmayan açılış birimi raporlanır', () => {
    const r = setup(['--check-only'], { dirs: ['podman', 'systemd', 'shim'], env: podman });
    assert.equal(r.code, 0, r.out);
    assert.match(r.out, /✓ Podman 5\.8\.2, Compose 5\.5\.1/);
    assert.doesNotMatch(r.out, /not running|çalışmıyor/);
    assert.match(r.out, /the installation \(as root\) writes the boot unit \(qubesight-podman-start@<project>\.service\)/);
    assert.doesNotMatch(r.out, /podman-restart\.service/); // not the mechanism that starts the product containers (2.0.141)
  });

  it('kurulu açılış birimi "installed" olarak raporlanır (Türkçe: --lang tr)', () => {
    const sysd = path.join(tmp, 'units');
    fs.mkdirSync(sysd, { recursive: true });
    fs.writeFileSync(path.join(sysd, 'qubesight-podman-start@.service'), '[Unit]\n');
    const en = setup(['--check-only'], { dirs: ['podman', 'systemd', 'shim'], env: { ...podman, QS_SYSTEMD_DIR: sysd } });
    const tr = setup(['--check-only', '--lang', 'tr'], { dirs: ['podman', 'systemd', 'shim'], env: { ...podman, QS_SYSTEMD_DIR: sysd } });
    fs.rmSync(sysd, { recursive: true, force: true });
    assert.equal(en.code, 0, en.out);
    assert.match(en.out, /Podman boot unit \(qubesight-podman-start@\.service\) is installed/);
    assert.match(tr.out, /Podman açılış birimi \(qubesight-podman-start@\.service\) kurulu/);
  });

  it('podman info hata verirse Podman çalışmıyor denir (Docker değil)', () => {
    const r = setup(['--check-only'], { dirs: ['podman', 'shim'], env: { ...podman, FAKE_PODMAN_FAIL: '1' } });
    assert.equal(r.code, 1);
    assert.match(r.out, /Podman is installed but does not work \('podman info' failed: Error: unable to connect/);
  });

  it('Podman var, docker komutu yok: podman-docker kurulması söylenir', () => {
    const r = setup(['--check-only'], { dirs: ['podman'] });
    assert.equal(r.code, 1);
    assert.match(r.out, /no 'docker' command: install the podman-docker package/);
  });

  it('Docker motorunda açılış servisi satırı yazılmaz', () => {
    const r = setup(['--check-only'], { dirs: ['systemd', 'shim'] });
    assert.equal(r.code, 0, r.out);
    assert.match(r.out, /✓ Docker 29\.0\.0-fake/);
    assert.doesNotMatch(r.out, /podman-restart/);
  });
});
