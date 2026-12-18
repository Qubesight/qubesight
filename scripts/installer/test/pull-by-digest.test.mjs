// Online install: third-party images are pulled by the digest deploy/images.lock records and tagged to the compose name (install.sh pull_locked_images,
// docs/plans/VENDOR_IMAGES_2_0_141.md 6.3). A fake docker (fixtures/shim/docker) records "pull" and "tag".
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env, { lock = true } = {}) {
  const b = await makeSandbox(env);
  boxes.push(b);
  if (lock) {
    fs.mkdirSync(path.join(b.dir, 'deploy'), { recursive: true });
    fs.writeFileSync(path.join(b.dir, 'deploy', 'images.lock'), [
      '# comment',
      '# ref\tsource\tdigest\tid_amd64\tid_arm64\tversion\tchecked',
      `postgres:16-alpine\tdocker.io/library/postgres:16-alpine\tsha256:${'a'.repeat(64)}\tsha256:${'1'.repeat(64)}\tsha256:${'2'.repeat(64)}\t16.16\t2026-12-14`,
      `timberio/vector:0.64.0-alpine\tdocker.io/timberio/vector:0.64.0-alpine\tsha256:${'b'.repeat(64)}\tsha256:${'3'.repeat(64)}\t-\t0.64.0\t2026-12-14`,
      `registry.example:5000/team/x:1.2\tregistry.example:5000/team/x:1.2\tsha256:notadigest\tsha256:${'4'.repeat(64)}\t-\t1.2\t2026-12-14`,
      '',
    ].join('\n'));
  }
  return b;
}
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const state = (b, name) => { try { return fs.readFileSync(path.join(b.dir, '.fake-docker', name), 'utf8').split('\n').filter(Boolean); } catch { return []; } };
const IMAGES = 'postgres:16-alpine timberio/vector:0.64.0-alpine qubesight/ui:fake registry.example:5000/team/x:1.2 unlocked/thing:9';

describe('online kurulum: imajlar kilitli özetle çekilir', () => {
  it('eksik üçüncü taraf imajı name@digest ile çekilir ve compose adına etiketlenir; ürün imajı, kilitte olmayan ve geçersiz özetli satır çekilmez', async () => {
    const b = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.deepEqual(state(b, 'pulled').sort(), [
      `docker.io/library/postgres@sha256:${'a'.repeat(64)}`,
      `docker.io/timberio/vector@sha256:${'b'.repeat(64)}`,
    ]);
    assert.deepEqual(state(b, 'tagged').sort(), [
      `docker.io/library/postgres@sha256:${'a'.repeat(64)} postgres:16-alpine`,
      `docker.io/timberio/vector@sha256:${'b'.repeat(64)} timberio/vector:0.64.0-alpine`,
    ]);
    assert.match(r.stdout, /sabit özetiyle çekiliyor/);
  });

  it('sunucuda zaten bulunan imaj yeniden etiketlenmez (çalışan kurulumun imajı değişmez)', async () => {
    const b = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES, FAKE_DOCKER_IMAGES: 'postgres:16-alpine' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.deepEqual(state(b, 'pulled'), [`docker.io/timberio/vector@sha256:${'b'.repeat(64)}`]);
  });

  it('kilit dosyası yoksa (paket / bulut imajı / Community ağacı) hiçbir şey çekilmez', async () => {
    const b = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES }, { lock: false });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.deepEqual(state(b, 'pulled'), []);
  });

  it('kayıt defterine ulaşılamıyorsa çekmez', async () => {
    const b = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES, QS_TEST_ONLINE: '0' });
    await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.deepEqual(state(b, 'pulled'), []);
  });

  it('özetle çekme başarısızsa uyarır ve etiketle çekmeye bırakır; QUBESIGHT_REQUIRE_PINNED_IMAGES=1 ile kurulum durur', async () => {
    const b = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES, FAKE_DOCKER_PULL_FAIL: '1' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /sabit özetiyle çekilemedi.*etiketiyle çekilecek: postgres:16-alpine/);
    assert.deepEqual(state(b, 'tagged'), []);
    const c = await box({ FAKE_DOCKER_CONFIG_IMAGES: IMAGES, FAKE_DOCKER_PULL_FAIL: '1', QUBESIGHT_REQUIRE_PINNED_IMAGES: '1' });
    const r2 = await runInstall(c, ['--yes', ...setPorts(c)]);
    assert.notEqual(r2.code, 0);
    assert.match(r2.stderr, /QUBESIGHT_REQUIRE_PINNED_IMAGES=1/);
  });
});
