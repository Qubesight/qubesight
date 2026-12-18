// deploy/aws/packer/scripts/02-images.sh: after `docker load` of a signed archive the image under the name must be the signed image (qs_loaded_is_signed): equal ID, or on the
// containerd image store equal layer list. The function is cut out of the script and run with a fake docker and a real archive.
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const SCRIPT = 'deploy/aws/packer/scripts/02-images.sh';
const hex = (c) => c.repeat(64);

function fn() {
  const s = fs.readFileSync(path.join(REPO, SCRIPT), 'utf8');
  const i = s.indexOf('qs_loaded_is_signed() {');
  const j = s.indexOf('\nsigned_services=" "', i);
  assert.ok(i > 0 && j > i, 'function not found');
  return s.slice(i, j);
}

function setup({ configId = hex('1'), diffIds = [hex('a'), hex('b')] } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ami-id-'));
  fs.writeFileSync(path.join(dir, `${configId}.json`), JSON.stringify({ rootfs: { diff_ids: diffIds.map((d) => `sha256:${d}`) } }));
  fs.writeFileSync(path.join(dir, 'manifest.json'), JSON.stringify([{ Config: `${configId}.json`, RepoTags: ['qubesight/ui:1'], Layers: [] }]));
  execFileSync('tar', ['-cf', 'image.tar', `${configId}.json`, 'manifest.json'], { cwd: dir });
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'docker'), '#!/bin/sh\ncase "$*" in *RootFS.Layers*) printf "%s" "$FAKE_LAYERS" ;; *.Id*) printf "%s" "$FAKE_ID" ;; esac\n', { mode: 0o755 });
  return dir;
}
function check(dir, signedId, env) {
  const r = spawnSync('bash', ['-c', `${fn()}\nqs_loaded_is_signed qubesight/ui:1 "$1" "${dir}/image.tar"`, 'x', signedId], {
    env: { ...process.env, PATH: `${path.join(dir, 'bin')}:${process.env.PATH}`, ...env }, encoding: 'utf8',
  });
  return r.status;
}

describe('AMI build: the loaded signed image is the signed image', { skip: MISSING(SCRIPT) }, () => {
  it('equal ID (classic store, Podman form without prefix too): accepted', () => {
    const d = setup();
    assert.equal(check(d, `sha256:${hex('1')}`, { FAKE_ID: `sha256:${hex('1')}`, FAKE_LAYERS: '' }), 0);
    assert.equal(check(d, `sha256:${hex('1')}`, { FAKE_ID: hex('1'), FAKE_LAYERS: '' }), 0);
  });
  it('containerd store: another ID, equal layers: accepted', () => {
    const d = setup();
    assert.equal(check(d, `sha256:${hex('1')}`, { FAKE_ID: `sha256:${hex('9')}`, FAKE_LAYERS: `sha256:${hex('a')},sha256:${hex('b')},` }), 0);
  });
  it('another ID, other layers, no layers, unreadable ID, other config in the archive: refused', () => {
    const d = setup();
    assert.notEqual(check(d, `sha256:${hex('1')}`, { FAKE_ID: `sha256:${hex('9')}`, FAKE_LAYERS: `sha256:${hex('a')},sha256:${hex('c')},` }), 0);
    assert.notEqual(check(d, `sha256:${hex('1')}`, { FAKE_ID: `sha256:${hex('9')}`, FAKE_LAYERS: '' }), 0);
    assert.notEqual(check(d, `sha256:${hex('1')}`, { FAKE_ID: '', FAKE_LAYERS: '' }), 0);
    assert.notEqual(check(d, `sha256:${hex('2')}`, { FAKE_ID: `sha256:${hex('9')}`, FAKE_LAYERS: `sha256:${hex('a')},sha256:${hex('b')},` }), 0);
    const e = setup({ diffIds: [] });
    assert.notEqual(check(e, `sha256:${hex('1')}`, { FAKE_ID: `sha256:${hex('9')}`, FAKE_LAYERS: '' }), 0);
  });
  it('the script calls it after every signed load', () => {
    const s = fs.readFileSync(path.join(REPO, SCRIPT), 'utf8');
    assert.match(s, /docker load -i "\$SIGNED\/\$file"[\s\S]*qs_loaded_is_signed "\$ref" "\$id" "\$SIGNED\/\$file"/);
  });
});

// IMAGES.txt of the AMI lists the configuration digest read from the archive, never what `docker image inspect` says (the manifest digest on the containerd image store).
describe('AMI build: the ID IMAGES.txt lists comes from the archive', { skip: MISSING(SCRIPT) }, () => {
  const idFn = () => {
    const s = fs.readFileSync(path.join(REPO, SCRIPT), 'utf8');
    const i = s.indexOf('qs_archive_id() {');
    const j = s.indexOf('\nO=/opt/qubesight-images', i);
    assert.ok(i > 0 && j > i, 'function not found');
    return s.slice(i, j);
  };
  const run = (file) => {
    const bin = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ami-bin-'));
    fs.writeFileSync(path.join(bin, 'pigz'), '#!/bin/sh\nexec gzip "$@"\n', { mode: 0o755 }); // the packer host has pigz; the test host may not
    return spawnSync('bash', ['-c', `${idFn()}\nqs_archive_id "$1"`, 'x', file], { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` }, encoding: 'utf8' });
  };
  it('classic layout (config file named by its digest): the digest; OCI layout (blobs/sha256/<hex>): the digest too', () => {
    const d = setup({ configId: hex('7') });
    execFileSync('gzip', ['-kf', 'image.tar'], { cwd: d });
    assert.equal(run(path.join(d, 'image.tar.gz')).stdout.trim(), `sha256:${hex('7')}`);
    const o = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ami-oci-'));
    fs.mkdirSync(path.join(o, 'blobs/sha256'), { recursive: true });
    fs.writeFileSync(path.join(o, 'blobs/sha256', hex('8')), JSON.stringify({ rootfs: { diff_ids: [] } }));
    fs.writeFileSync(path.join(o, 'manifest.json'), JSON.stringify([{ Config: `blobs/sha256/${hex('8')}`, RepoTags: ['x:1'] }]));
    execFileSync('tar', ['-czf', 'image.tar.gz', 'blobs', 'manifest.json'], { cwd: o });
    assert.equal(run(path.join(o, 'image.tar.gz')).stdout.trim(), `sha256:${hex('8')}`);
  });
  it('an archive with two images, or none, is refused; the script does not use `image inspect` for the listed ID', () => {
    const o = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ami-two-'));
    fs.writeFileSync(path.join(o, 'manifest.json'), JSON.stringify([{ Config: `${hex('1')}.json` }, { Config: `${hex('2')}.json` }]));
    execFileSync('tar', ['-czf', 'image.tar.gz', 'manifest.json'], { cwd: o });
    assert.notEqual(run(path.join(o, 'image.tar.gz')).status, 0);
    const s = fs.readFileSync(path.join(REPO, SCRIPT), 'utf8');
    assert.doesNotMatch(s, /printf '%s %s %s\\n' "\$img" "\$\(docker image inspect/);
    assert.match(s, /id="\$\(qs_archive_id "\$O\/\$f"\)"/);
  });
});
