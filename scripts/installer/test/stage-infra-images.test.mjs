// install.sh --stage-infra-images (2.0.141): in the unpacked offline package, ONLY the images marked "infra" in images/IMAGES.txt are verified and loaded into the engine
// (the signed patch does not carry them). No container is started, stopped or recreated, and the "bundle loaded" stamp is not written. A fake runtime (fixtures/shim/docker)
// reports what each archive's "fake-load" member declares (FAKE-ID, FAKE-LAYERS); the archives are real tar files.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import zlib from 'node:zlib';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex');
const hex = (c) => c.repeat(64);
const LAYERS = [hex('a'), hex('b')];
const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) { const b = await makeSandbox(env); boxes.push(b); return b; }

/**
 * images/ with the given entries: { ref, id, file, flag, reportedId, reportedLayers }. flag === undefined writes a three-column line (a package older than 2.0.141).
 */
function writeBundle(b, entries) {
  const dir = path.join(b.dir, 'images');
  fs.mkdirSync(dir, { recursive: true });
  const lines = []; const sums = [];
  for (const e of entries) {
    const work = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-stage-'));
    try {
      const id = e.id;
      fs.writeFileSync(path.join(work, `${id}.json`), JSON.stringify({ architecture: 'amd64', rootfs: { type: 'layers', diff_ids: LAYERS.map((d) => `sha256:${d}`) } }));
      fs.writeFileSync(path.join(work, 'manifest.json'), JSON.stringify([{ Config: `${id}.json`, RepoTags: [e.ref], Layers: ['l/layer.tar'] }]));
      fs.writeFileSync(path.join(work, 'fake-load'), `FAKE-IMAGE ${e.ref}\nFAKE-ID ${e.reportedId ?? `sha256:${id}`}\nFAKE-LAYERS ${e.reportedLayers ?? `${LAYERS.join(',')},`}\n`);
      execFileSync('tar', ['-cf', 'image.tar', `${id}.json`, 'manifest.json', 'fake-load'], { cwd: work });
      const data = zlib.gzipSync(fs.readFileSync(path.join(work, 'image.tar')));
      fs.writeFileSync(path.join(dir, e.file), data);
      sums.push(`${sha(data)}  ${e.file}`);
      lines.push(`${e.ref} sha256:${id} ${e.file}${e.flag ? ` ${e.flag}` : ''}`);
    } finally { fs.rmSync(work, { recursive: true, force: true }); }
  }
  fs.writeFileSync(path.join(dir, 'IMAGES.txt'), `${lines.join('\n')}\n`);
  fs.writeFileSync(path.join(dir, 'SHA256SUMS'), `${sums.join('\n')}\n`);
}
const PRODUCT = { ref: 'qubesight/ui:fake', id: hex('1'), file: 'qubesight_ui_fake.tar.gz' };
const CH = { ref: 'clickhouse/clickhouse-server:fake', id: hex('2'), file: 'clickhouse_fake.tar.gz', flag: 'infra' };
const MINIO = { ref: 'qubesight/minio:fake', id: hex('3'), file: 'qubesight_minio_fake.tar.gz', flag: 'infra' };
const stage = (b, extra = []) => runInstall(b, ['--yes', '--progress', '--stage-infra-images', ...extra]);
const state = (b, name) => { try { return fs.readFileSync(path.join(b.dir, '.fake-docker', name), 'utf8'); } catch { return ''; } };

describe('--stage-infra-images: the infrastructure images of the offline package are placed, nothing else', () => {
  it('loads only the infra-marked images and says that no container was touched', async () => {
    const b = await box();
    writeBundle(b, [PRODUCT, CH, MINIO]);
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /2 of 2 images were loaded and verified, 0 were already on this server\. No container was touched\. Now run Update infrastructure/);
    const loaded = state(b, 'loaded_images');
    assert.match(loaded, /clickhouse\/clickhouse-server:fake/);
    assert.match(loaded, /qubesight\/minio:fake/);
    assert.doesNotMatch(loaded, /qubesight\/ui:fake/);
  });

  it('starts, stops, recreates and removes no container, reads no .env, writes no stamp', async () => {
    const b = await box();
    writeBundle(b, [PRODUCT, CH, MINIO]);
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    const calls = state(b, 'calls.log');
    assert.doesNotMatch(calls, /^docker (compose (?!version)|run|start|stop|restart|rm|kill|create|up|exec|container) /m);
    assert.equal(fs.existsSync(path.join(b.dir, '.qs-bundle-images')), false);
    assert.equal(fs.existsSync(path.join(b.dir, '.env')), false);
  });

  it('is idempotent: a second run finds the images already here and loads nothing', async () => {
    const b = await box();
    writeBundle(b, [CH, MINIO]);
    assert.equal((await stage(b, ['--messages', 'en'])).code, 0);
    const first = state(b, 'loaded_images').split('\n').filter(Boolean).length;
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /0 of 2 images were loaded and verified, 2 were already on this server/);
    assert.equal(state(b, 'loaded_images').split('\n').filter(Boolean).length, first);
  });

  it('containerd image store (another ID, equal layer list): accepted', async () => {
    const b = await box();
    writeBundle(b, [{ ...CH, reportedId: `sha256:${hex('9')}` }, MINIO]);
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /its layer list equals the archive's, so the image is accepted/);
  });

  it('another ID and another layer list: refused, the image is named', async () => {
    const b = await box();
    writeBundle(b, [{ ...CH, reportedId: `sha256:${hex('9')}`, reportedLayers: `${hex('c')},` }, MINIO]);
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /'clickhouse\/clickhouse-server:fake' is not the image of the bundle|under the name 'clickhouse\/clickhouse-server:fake' is not the image of the bundle/);
  });

  it('a package older than 2.0.141 (no infra column): refused with the reason, nothing loaded', async () => {
    const b = await box();
    writeBundle(b, [PRODUCT, { ...CH, flag: undefined }]);
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /marks no infrastructure image \(a package older than 2\.0\.141\)\. Use the 2\.0\.141 package/);
    assert.equal(state(b, 'loaded_images'), '');
  });

  it('run outside an offline package: refused and names the command', async () => {
    const b = await box();
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /images\/IMAGES\.txt was not found\. Unpack the package \(qubesight-<version>-offline\.tar\.gz\) and run \.\/install\.sh --stage-infra-images/);
  });

  it('a tampered archive (SHA-256 differs): refused', async () => {
    const b = await box();
    writeBundle(b, [CH]);
    fs.appendFileSync(path.join(b.dir, 'images', CH.file), 'x');
    const r = await stage(b, ['--messages', 'en']);
    assert.equal(r.code, 1);
    assert.equal(state(b, 'loaded_images'), '');
  });

  it('the Turkish text', async () => {
    const b = await box();
    writeBundle(b, [CH, MINIO]);
    const r = await stage(b, ['--messages', 'tr']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Hiçbir konteynere dokunulmadı/);
  });
});
