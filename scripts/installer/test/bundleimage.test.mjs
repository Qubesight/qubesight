// If the control-plane image is missing for the tests before the install (SFTP backup location, vault, restore from backup) only that image is verified
// and loaded from the offline bundle (2.0.108; 2.0.107 cloud test: on a brand-new server "install bundle not loaded yet, could not be tested").
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import zlib from 'node:zlib';
import { describe, it } from 'node:test';
import { bundleEntry, ensureImageFromBundle } from '../lib/bundleimage.mjs';

const IMG = 'qubesight/control-plane:9.9.9';

function makeBundle({ corrupt = false } = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-bundleimg-'));
  const repo = path.join(root, 'qubesight-9.9.9-offline');
  fs.mkdirSync(path.join(repo, 'images'), { recursive: true });
  const payload = Buffer.from('fake docker image archive');
  const gz = zlib.gzipSync(payload);
  const file = 'qubesight_control-plane_9.9.9.tar.gz';
  fs.writeFileSync(path.join(repo, 'images', file), gz);
  fs.writeFileSync(path.join(repo, 'images', 'IMAGES.txt'), `qubesight/worker:9.9.9 sha256:aa qubesight_worker_9.9.9.tar.gz\n${IMG} sha256:bb ${file}\n`);
  const sha = corrupt ? 'f'.repeat(64) : crypto.createHash('sha256').update(gz).digest('hex');
  fs.writeFileSync(path.join(repo, 'images', 'SHA256SUMS'), `${sha}  ${file}\n`);
  // Fake docker: "load" writes its input to a file and counts the image as "present".
  const marker = path.join(root, 'loaded.bin');
  const docker = path.join(root, 'docker');
  fs.writeFileSync(docker, `#!/bin/sh\n[ "$1" = load ] || exit 2\ncat > "${marker}"\n`, { mode: 0o755 });
  const present = async () => fs.existsSync(marker);
  return { root, repo, docker, marker, payload, present };
}

describe('çevrimdışı paketten tek imaj yükleme (sınamalar için)', () => {
  it('imaj yoksa paketten doğrulanıp yüklenir; docker load\'a açılmış arşiv gider', async () => {
    const b = makeBundle();
    try {
      const r = await ensureImageFromBundle(IMG, { repo: b.repo, env: {}, docker: b.docker, present: b.present });
      assert.deepEqual(r, { ok: true, loaded: true });
      assert.deepEqual(fs.readFileSync(b.marker), b.payload);
      const again = await ensureImageFromBundle(IMG, { repo: b.repo, env: {}, docker: b.docker, present: b.present });
      assert.deepEqual(again, { ok: true, loaded: false }, 'varsa yeniden yüklenmez');
    } finally { fs.rmSync(b.root, { recursive: true, force: true }); }
  });

  it('SHA-256 uymazsa yüklenmez (bundle_corrupt)', async () => {
    const b = makeBundle({ corrupt: true });
    try {
      const r = await ensureImageFromBundle(IMG, { repo: b.repo, env: {}, docker: b.docker, present: b.present });
      assert.equal(r.ok, false);
      assert.equal(r.code, 'bundle_corrupt');
      assert.ok(!fs.existsSync(b.marker), 'docker load çağrılmamalı');
    } finally { fs.rmSync(b.root, { recursive: true, force: true }); }
  });

  it('paket yoksa ya da imaj pakette değilse no_bundle; dosya adı images/ dışına çıkamaz', async () => {
    const b = makeBundle();
    try {
      const none = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-nobundle-'));
      assert.equal((await ensureImageFromBundle(IMG, { repo: none, env: {}, docker: b.docker, present: async () => false })).code, 'no_bundle');
      assert.equal((await ensureImageFromBundle('qubesight/ui:9.9.9', { repo: b.repo, env: {}, docker: b.docker, present: async () => false })).code, 'no_bundle');
      fs.writeFileSync(path.join(b.repo, 'images', 'IMAGES.txt'), `${IMG} sha256:bb ../../etc/passwd\n`);
      assert.equal(bundleEntry(b.repo, IMG), null);
      fs.rmSync(none, { recursive: true, force: true });
    } finally { fs.rmSync(b.root, { recursive: true, force: true }); }
  });

  it('sihirbazın bütün ön sınamaları imajı önce paketten hazırlar', () => {
    const src = fs.readFileSync(new URL('../server.mjs', import.meta.url), 'utf8');
    assert.match(src, /async function checkVaultSSH[^\n]*\n\s*if \(!\(await checkImageReady\(image, repo\)\)\)/);
    assert.match(src, /async function runCPCheck[^\n]*\n\s*if \(!\(await checkImageReady\(image, repo\)\)\)/);
  });
});
