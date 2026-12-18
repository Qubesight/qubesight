// install.sh, offline bundle: after `docker load` the image under the name is compared with the ID IMAGES.txt lists (the configuration digest). On Docker with the
// containerd image store the runtime reports the manifest digest as the ID instead; there the image is accepted only when its layer list equals the diff_ids of the
// archive. A fake runtime (fixtures/shim/docker) reports what the archive's "fake-load" member declares: FAKE-ID, FAKE-LAYERS. The archives are real tar files.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import zlib from 'node:zlib';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const REF = 'qubesight/ui:fake';
const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex');
const hex = (c) => c.repeat(64);
const LAYERS = [hex('a'), hex('b')];
const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) {
  const b = await makeSandbox(env);
  boxes.push(b);
  return b;
}
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);

/**
 * Writes images/ with one gzipped `docker save`-like archive: manifest.json, <configId>.json (rootfs.diff_ids), fake-load (what the fake runtime reports).
 *   listedId: the ID IMAGES.txt lists; configId: the configuration the archive carries; reportedId / reportedLayers: what the runtime reports after the load;
 *   manifest: replaces manifest.json (an archive that cannot be read).
 */
function writeBundle(b, { listedId = hex('1'), configId = listedId, reportedId = `sha256:${listedId}`, reportedLayers = `${LAYERS.join(',')},`, diffIds = LAYERS, manifest } = {}) {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-idtar-'));
  try {
    fs.writeFileSync(path.join(work, `${configId}.json`), JSON.stringify({ architecture: 'amd64', rootfs: { type: 'layers', diff_ids: diffIds.map((d) => `sha256:${d}`) } }));
    fs.writeFileSync(path.join(work, 'manifest.json'), manifest ?? JSON.stringify([{ Config: `${configId}.json`, RepoTags: [`docker.io/${REF}`], Layers: ['l/layer.tar'] }]));
    fs.writeFileSync(path.join(work, 'fake-load'), `FAKE-IMAGE ${REF}\nFAKE-ID ${reportedId}\nFAKE-LAYERS ${reportedLayers}\n`);
    execFileSync('tar', ['-cf', 'image.tar', `${configId}.json`, 'manifest.json', 'fake-load'], { cwd: work });
    const data = zlib.gzipSync(fs.readFileSync(path.join(work, 'image.tar')));
    const dir = path.join(b.dir, 'images');
    fs.mkdirSync(dir, { recursive: true });
    const file = 'qubesight_ui_fake.tar.gz';
    fs.writeFileSync(path.join(dir, file), data);
    fs.writeFileSync(path.join(dir, 'IMAGES.txt'), `${REF} sha256:${listedId} ${file}\n`);
    fs.writeFileSync(path.join(dir, 'SHA256SUMS'), `${sha(data)}  ${file}\n`);
  } finally { fs.rmSync(work, { recursive: true, force: true }); }
}
const run = (b, extra = []) => runInstall(b, ['--yes', '--progress', ...setPorts(b), ...extra]);

describe('offline bundle: the loaded image is the image of the archive', () => {
  it('classic Docker store: the runtime reports the listed ID: accepted, nothing said about layers', async () => {
    const b = await box();
    writeBundle(b);
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    assert.doesNotMatch(r.stdout + r.stderr, /layer list/);
  });

  it('Podman: its ID has no sha256: prefix: accepted', async () => {
    const b = await box({ FAKE_DOCKER_NETWORK_BACKEND: 'cni' });
    writeBundle(b, { reportedId: hex('1') });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
  });

  it('containerd image store: another ID (manifest digest) but the layer list equals the archive\'s: accepted and said so', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}` });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /the runtime reports another image ID \(9{19}\); its layer list equals the archive's, so the image is accepted/);
  });

  it('another ID and another layer list: the installation stops and names the image (English)', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}`, reportedLayers: `${hex('a')},${hex('c')},` });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /The image under the name 'qubesight\/ui:fake' is not the image of the bundle \(ID 9{19}, expected 1{19}; its layer list does not equal the archive's either\)/);
    assert.match(r.stderr, /docker image rm qubesight\/ui:fake/);
  });

  it('the same refusal in Turkish', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}`, reportedLayers: `${hex('c')},` });
    const r = await run(b, ['--messages', 'tr']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /'qubesight\/ui:fake' adıyla duran imaj paketteki imaj değil/);
  });

  it('another ID and the runtime reports no layers: refused (an unreadable image is never trusted)', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}`, reportedLayers: '' });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /is not the image of the bundle/);
  });

  it('another ID and the archive states no layers: refused', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}`, diffIds: [] });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /is not the image of the bundle/);
  });

  it('the archive cannot be read to tell why the ID differs: refused', async () => {
    const b = await box();
    writeBundle(b, { reportedId: `sha256:${hex('9')}`, manifest: 'not json at all' });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /The image tagged qubesight\/ui:fake could not be read from images\/qubesight_ui_fake\.tar\.gz, so the loaded image is not trusted/);
  });

  it('the archive carries another image than IMAGES.txt declares: refused even when the layers would match', async () => {
    const b = await box();
    writeBundle(b, { listedId: hex('1'), configId: hex('2'), reportedId: `sha256:${hex('9')}` });
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /carries image 2{19}, but images\/IMAGES\.txt declares 1{19}/);
  });

  it('an OCI-style archive (config under blobs/sha256/) is read the same way', async () => {
    const b = await box();
    const work = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-idtar-'));
    try {
      const id = hex('1');
      fs.mkdirSync(path.join(work, 'blobs', 'sha256'), { recursive: true });
      fs.writeFileSync(path.join(work, 'blobs', 'sha256', id), JSON.stringify({ rootfs: { diff_ids: LAYERS.map((d) => `sha256:${d}`) } }));
      fs.writeFileSync(path.join(work, 'manifest.json'), JSON.stringify([{ Config: `blobs/sha256/${id}`, RepoTags: [REF], Layers: [] }]));
      fs.writeFileSync(path.join(work, 'fake-load'), `FAKE-IMAGE ${REF}\nFAKE-ID sha256:${hex('9')}\nFAKE-LAYERS ${LAYERS.join(',')},\n`);
      execFileSync('tar', ['-cf', 'image.tar', 'blobs', 'manifest.json', 'fake-load'], { cwd: work });
      const data = zlib.gzipSync(fs.readFileSync(path.join(work, 'image.tar')));
      const dir = path.join(b.dir, 'images');
      fs.mkdirSync(dir, { recursive: true });
      fs.writeFileSync(path.join(dir, 'qubesight_ui_fake.tar.gz'), data);
      fs.writeFileSync(path.join(dir, 'IMAGES.txt'), `${REF} sha256:${id} qubesight_ui_fake.tar.gz\n`);
      fs.writeFileSync(path.join(dir, 'SHA256SUMS'), `${sha(data)}  qubesight_ui_fake.tar.gz\n`);
    } finally { fs.rmSync(work, { recursive: true, force: true }); }
    const r = await run(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
  });
});
