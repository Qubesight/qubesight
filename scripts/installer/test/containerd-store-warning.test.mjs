// install.sh warns (once, before anything is changed) when Docker uses the containerd image store and the installed version is older than the package: the update service of
// 2.0.140 and earlier cannot install the signed 2.0.141 patch on that store. No warning on the classic store, on Podman, on a new installation or when the versions are equal.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) { const b = await makeSandbox(env); boxes.push(b); return b; }
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const pkgVersion = (b) => fs.readFileSync(path.join(b.dir, 'VERSION'), 'utf8').trim();
function installed(b, version, extra = '') {
  fs.writeFileSync(path.join(b.dir, '.env'), `QUBESIGHT_VERSION=${version}\n${extra}`);
}
const run = (b, lang) => runInstall(b, ['--yes', '--progress', '--messages', lang, '--reset-password', 'nobody-here', ...setPorts(b)]);
const WARNED = /uses the containerd image store/;

describe('install.sh: the containerd image store and an older installed version', () => {
  it('containerd store + installed 2.0.140: warns, names the cause and the procedure that works (English)', async () => {
    const b = await box({ FAKE_DOCKER_CONTAINERD_STORE: '1' });
    installed(b, '2.0.140');
    const r = await run(b, 'en');
    assert.match(r.stderr, WARNED);
    assert.match(r.stderr, /installed version \(2\.0\.140\) CANNOT install the signed .* patch on this store/);
    assert.match(r.stderr, /rolled back at 'load_images'/);
    // not managed by patches: this package's install.sh in the installation directory is a way (application moves, infrastructure kept); another directory is not
    assert.match(r.stderr, /unpack the package OVER the installation directory and run \.\/install\.sh there/);
    assert.match(r.stderr, /keeps every infrastructure service .* on the version it runs now/);
    assert.match(r.stderr, /Do NOT run it in another directory/);
    assert.doesNotMatch(r.stderr, /moves the infrastructure images/);
    assert.match(r.stderr, /docker load\)/);
    assert.match(r.stderr, /UPDATER_IMAGE=qubesight\/updater:/);
    assert.match(r.stderr, /docker compose up -d --no-deps updater/);
  });

  it('an installation managed by patches: a plain install.sh does not move the application, the update-service procedure is the way', async () => {
    const b = await box({ FAKE_DOCKER_CONTAINERD_STORE: '1' });
    installed(b, '2.0.140', 'QUBESIGHT_RELEASE=2.0.140\n');
    const r = await run(b, 'en');
    assert.match(r.stderr, WARNED);
    assert.match(r.stderr, /managed by patches a plain \.\/install\.sh does not move the application/);
    assert.doesNotMatch(r.stderr, /unpack the package OVER the installation directory/);
    assert.match(r.stderr, /The update service way: unpack this package in a separate directory/);
  });

  it('the same warning in Turkish', async () => {
    const b = await box({ FAKE_DOCKER_CONTAINERD_STORE: '1' });
    installed(b, '2.0.140');
    const r = await run(b, 'tr');
    assert.match(r.stderr, /containerd imaj deposunu kullanıyor/);
    assert.match(r.stderr, /'load_images' adımında geri alınır/);
  });

  it('no warning on the classic store', async () => {
    const b = await box();
    installed(b, '2.0.140');
    assert.doesNotMatch((await run(b, 'en')).stderr, WARNED);
  });

  it('no warning on a new installation (no .env yet)', async () => {
    const b = await box({ FAKE_DOCKER_CONTAINERD_STORE: '1' });
    assert.doesNotMatch((await run(b, 'en')).stderr, WARNED);
  });

  it('no warning when the installed version is the package version or newer', async () => {
    const b = await box({ FAKE_DOCKER_CONTAINERD_STORE: '1' });
    installed(b, pkgVersion(b));
    assert.doesNotMatch((await run(b, 'en')).stderr, WARNED);
    fs.writeFileSync(path.join(b.dir, '.env'), 'QUBESIGHT_VERSION=99.0.0\n');
    assert.doesNotMatch((await run(b, 'en')).stderr, WARNED);
  });

  it('no warning on Podman (its docker compatibility layer has no containerd store)', async () => {
    const b = await box({ FAKE_DOCKER_PODMAN: '1', FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    installed(b, '2.0.140');
    assert.doesNotMatch((await run(b, 'en')).stderr, WARNED);
  });
});
