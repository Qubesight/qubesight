// 2.0.141: a re-run of the new package's install.sh on an EXISTING installation never changes the image of an infrastructure service that has data (ClickHouse, Redpanda,
// PostgreSQL, Vector, MinIO, the restore and init helpers). The application moves; the infrastructure keeps what it runs and moves only through "Update infrastructure".
// Found on a real host (docs/testing/2.0.141/aws-docker29, step b2): the package's install.sh over a 2.0.140 installation moved Redpanda 23.2 to 26.2 on the old data. Fake docker.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { REPO, makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) { const b = await makeSandbox(env); boxes.push(b); return b; }
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const pkgVersion = (b) => fs.readFileSync(path.join(b.dir, 'VERSION'), 'utf8').trim();
const MINIO = (n) => `qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs${n}`;

// What an installation made by the 2.0.140 package runs.
const IMG140 = {
  redpanda: 'docker.redpanda.com/redpandadata/redpanda:v23.2.28',
  clickhouse: 'clickhouse/clickhouse-server:24.3',
  'metadata-db': 'postgres:16-alpine',
  vector: 'timberio/vector:0.38.0-alpine',
  minio: MINIO(1),
  'minio-init': MINIO(1),
  'restore-mysql': 'mysql:8.4',
  'data-init': 'alpine:3.20',
};
// data-init (alpine one-shot, no data) is not kept: it follows the package
const KEPT_SERVICES = Object.keys(IMG140).filter((k) => k !== 'data-init');
const images = (m) => Object.entries(m).map(([k, v]) => `${k}=${v}`).join(' ');

/** Service blocks of a compose file: name -> [start, end) line range (services section, two-space indent). */
function blocks(text) {
  const lines = text.split('\n');
  const out = {};
  let ins = false; let cur = null;
  lines.forEach((l, i) => {
    if (/^services:/.test(l)) { ins = true; return; }
    if (/^[^ #]/.test(l)) { ins = false; cur = null; return; }
    const m = ins && l.match(/^  ([A-Za-z0-9_.-]+):\s*$/);
    if (m) { if (cur) out[cur].end = i; cur = m[1]; out[cur] = { start: i, end: lines.length }; }
  });
  if (cur) out[cur].end = lines.length;
  return { lines, out };
}
function imageOf(text, svc) {
  const { lines, out } = blocks(text);
  const b = out[svc];
  if (!b) return '';
  for (let i = b.start + 1; i < b.end; i++) {
    const m = lines[i].match(/^    image:\s*(.*?)\s*(#.*)?$/);
    if (m) return m[1].replace(/["']/g, '');
  }
  return '';
}
function hasBuild(text, svc) {
  const { lines, out } = blocks(text);
  const b = out[svc];
  return !!b && lines.slice(b.start + 1, b.end).some((l) => /^    build:/.test(l));
}
/** The package's compose file with the given services pinned to the given images and their build: blocks removed (the reference for what install.sh must write). */
function pinned(text, map) {
  const { lines, out } = blocks(text);
  const drop = new Set();
  for (const [svc, img] of Object.entries(map)) {
    const b = out[svc];
    if (!b) continue;
    for (let i = b.start + 1; i < b.end; i++) {
      if (/^    image:/.test(lines[i])) lines[i] = `    image: ${img}`;
      if (/^    build:/.test(lines[i])) { drop.add(i); for (let j = i + 1; j < b.end && (/^      /.test(lines[j]) || /^\s*$/.test(lines[j])); j++) drop.add(j); }
    }
  }
  return lines.filter((_, i) => !drop.has(i)).join('\n');
}
const composeOf = (b) => fs.readFileSync(path.join(b.dir, 'docker-compose.yml'), 'utf8');
const envKey = (b, k) => (b.readEnv().match(new RegExp(`^${k}=(.*)$`, 'm')) || [])[1];
function up(b, services) { fs.mkdirSync(path.join(b.dir, '.fake-docker'), { recursive: true }); for (const s of services) fs.writeFileSync(path.join(b.dir, '.fake-docker', `up_${s}`), ''); }
const ALL = ['data-init', 'metadata-db', 'clickhouse', 'redpanda', 'control-plane', 'worker', 'snmp-trap', 'ui', 'gateway', 'vector', 'updater', 'restore-mysql', 'minio', 'minio-init'];
const upCalls = (b) => b.calls().split('\n').filter((l) => /^docker compose .*\bup\b/.test(l) || /^docker .*\bcompose\b.* up /.test(l));

/** An installation made by 2.0.140: .env of 140 (its version, the -qs1 MinIO), every container up on the 140 images, the package's (141) files copied over it. */
async function existing140(extra = {}) {
  const b = await box();
  assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
  let env = b.readEnv()
    .replace(/^QUBESIGHT_VERSION=.*$/m, 'QUBESIGHT_VERSION=2.0.140')
    .replace(/^MINIO_IMAGE=.*$/m, `MINIO_IMAGE=${MINIO(1)}`)
    .replace(/^MINIO_MC_IMAGE=.*$/m, `MINIO_MC_IMAGE=${MINIO(1)}`);
  env += 'KAFKA_SASL_ENABLED=true\n'; // a 2.0.140 installation runs with Kafka authentication on
  if (extra.release) env += `QUBESIGHT_RELEASE=${extra.release}\n`;
  fs.writeFileSync(path.join(b.dir, '.env'), env);
  up(b, ALL);
  const state = path.join(b.dir, '.fake-docker', 'calls.log');
  fs.rmSync(state, { force: true });
  return b;
}
const run = (b, extra = [], env = {}) => runInstall(b, ['--yes', '--progress', '--messages', 'en', ...setPorts(b), ...extra], { FAKE_DOCKER_INFRA_IMAGES: images(IMG140), ...env });

describe('install.sh over an existing 2.0.140 installation keeps every infrastructure image', () => {
  it('application moves to the package version; the seven infrastructure services keep their images (the one-shot data-init follows the package); one line names the screen', async () => {
    const b = await existing140();
    const pkgCompose = composeOf(b);
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(envKey(b, 'QUBESIGHT_VERSION'), pkgVersion(b), 'the application version moves');
    // compose: exactly the package file with the infrastructure image lines pinned (and the build: blocks of the derived images removed), nothing else
    const want = { ...IMG140 }; delete want.minio; delete want['minio-init']; delete want['data-init'];
    assert.equal(composeOf(b), pinned(pkgCompose, want));
    for (const [svc, img] of Object.entries(want)) assert.equal(imageOf(composeOf(b), svc), img, svc);
    for (const svc of ['metadata-db', 'clickhouse', 'restore-mysql']) assert.ok(!hasBuild(composeOf(b), svc), `${svc}: no build block that could re-create the image under the old name`);
    // MinIO is pinned through .env (its compose image is "${MINIO_IMAGE:-default}")
    assert.equal(envKey(b, 'MINIO_IMAGE'), MINIO(1));
    assert.equal(envKey(b, 'MINIO_MC_IMAGE'), MINIO(1));
    assert.match(envKey(b, 'QS_INFRA_KEPT') || '', /redpanda\|docker\.redpanda\.com\/redpandadata\/redpanda:v26\.2\.8/);
    // the line
    const line = (r.stdout + r.stderr).split('\n').filter((l) => /Infrastructure kept on the versions it runs now/.test(l));
    assert.equal(line.length, 1, 'said once');
    assert.match(line[0], /redpanda \(docker\.redpanda\.com\/redpandadata\/redpanda:v23\.2\.28\)/);
    assert.match(line[0], /Platform → Settings → Patch Management → Update → Update infrastructure/);
    assert.match(r.stdout, /##QS detail infra_kept /);
    // the start: kept services are only started (never recreated), nothing is force-recreated, the others converge without dragging the kept ones back in
    const calls = b.calls();
    assert.match(calls, /compose up -d --no-recreate --no-deps (\S+ )*redpanda\b/);
    assert.doesNotMatch(calls, /--force-recreate (\S+ )*(redpanda|clickhouse|metadata-db|vector|minio)/);
    const phase2 = upCalls(b).filter((l) => !/--no-recreate/.test(l)).pop() || '';
    for (const app of ['control-plane', 'worker', 'ui', 'gateway', 'updater']) assert.match(phase2, new RegExp(`\\b${app}\\b`), `${app} converges`);
    for (const k of KEPT_SERVICES) assert.doesNotMatch(phase2, new RegExp(`\\b${k}\\b`), `${k} is not in the converging start`);
    assert.match(phase2, /--no-deps/);
    assert.ok(fs.existsSync(path.join(b.dir, 'docker-compose.yml.qs-pkg')), "the package's own file is kept for support");
  });

  it('a second run changes nothing more (idempotent): same compose, same .env, no recreate', async () => {
    const b = await existing140();
    assert.equal((await run(b)).code, 0);
    const compose1 = composeOf(b); const env1 = b.readEnv();
    fs.rmSync(path.join(b.dir, '.fake-docker', 'calls.log'), { force: true });
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b), compose1);
    assert.equal(b.readEnv(), env1);
    assert.doesNotMatch(b.calls(), /--force-recreate (\S+ )*(redpanda|clickhouse|metadata-db|vector|minio)/);
    assert.match(b.calls(), /up -d --no-recreate --no-deps/);
    assert.match(r.stdout + r.stderr, /Infrastructure kept on the versions it runs now/);
  });

  it('the package copied over the install directory AGAIN (compose replaced by the package file) is pinned again, from what runs', async () => {
    const b = await existing140();
    const pkg = composeOf(b);
    assert.equal((await run(b)).code, 0);
    fs.writeFileSync(path.join(b.dir, 'docker-compose.yml'), pkg); // the operator copies the package over once more
    assert.equal((await run(b)).code, 0);
    const want = { ...IMG140 }; delete want.minio; delete want['minio-init']; delete want['data-init'];
    assert.equal(composeOf(b), pinned(pkg, want));
  });

  it('once an infrastructure service was moved by Update infrastructure it is current: the record drops it and nothing is pinned for it', async () => {
    const b = await existing140();
    const pkg = composeOf(b);
    assert.equal((await run(b)).code, 0);
    // Update infrastructure moved Redpanda: its container and the compose line now name the target
    const target = imageOf(pkg, 'redpanda');
    const c = composeOf(b).replace(imageOf(composeOf(b), 'redpanda'), target);
    fs.writeFileSync(path.join(b.dir, 'docker-compose.yml'), c);
    const r = await run(b, [], { FAKE_DOCKER_INFRA_IMAGES: images({ ...IMG140, redpanda: target }) });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(imageOf(composeOf(b), 'redpanda'), target);
    assert.doesNotMatch(envKey(b, 'QS_INFRA_KEPT') || '', /redpanda/);
    assert.match(envKey(b, 'QS_INFRA_KEPT') || '', /clickhouse/);
    assert.doesNotMatch((r.stdout + r.stderr).split('\n').filter((l) => /Infrastructure kept/.test(l)).join(''), /redpanda/);
  });

  it('Turkish text names the same screen', async () => {
    const b = await existing140();
    const r = await runInstall(b, ['--yes', '--progress', '--messages', 'tr', ...setPorts(b)], { FAKE_DOCKER_INFRA_IMAGES: images(IMG140) });
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout + r.stderr, /Altyapı çalıştığı sürümlerde bırakıldı: .*Altyapıyı güncelle/);
  });

  it('--recreate recreates a kept service on the image it already runs (never on the package image)', async () => {
    const b = await existing140();
    const r = await run(b, ['--recreate']);
    assert.equal(r.code, 0, r.stderr);
    const first = upCalls(b).find((l) => /--no-deps/.test(l) && /redpanda/.test(l)) || '';
    assert.doesNotMatch(first, /--no-recreate/);
    assert.equal(imageOf(composeOf(b), 'redpanda'), IMG140.redpanda);
  });

  it('a service whose running image is spelled with the engine registry prefix is the same image (Podman: docker.io/library/..., localhost/...)', async () => {
    const b = await existing140();
    const r = await run(b, [], { FAKE_DOCKER_INFRA_IMAGES: images({ ...IMG140, 'metadata-db': 'docker.io/library/postgres:16-alpine', vector: 'docker.io/timberio/vector:0.38.0-alpine' }) });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(imageOf(composeOf(b), 'metadata-db'), 'docker.io/library/postgres:16-alpine');
  });
});

describe('what is NOT changed', () => {
  it('a clean installation gets the package images (no pin, plain start, no record)', async () => {
    const b = await box();
    const pkg = composeOf(b);
    const r = await runInstall(b, ['--yes', '--progress', '--messages', 'en', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b), pkg);
    assert.doesNotMatch(r.stdout + r.stderr, /Infrastructure kept/);
    assert.equal(envKey(b, 'QS_INFRA_KEPT'), undefined);
    assert.ok(!fs.existsSync(path.join(b.dir, 'docker-compose.yml.qs-pkg')));
    assert.ok(upCalls(b).some((l) => /up -d\s*$/.test(l) || /up -d --scale/.test(l)) || /compose up -d\s*$/m.test(b.calls()), 'plain "up -d"');
    assert.doesNotMatch(b.calls(), /--no-recreate/);
    assert.equal(envKey(b, 'MINIO_IMAGE'), MINIO(4));
  });

  it('a 2.0.141 installation whose infrastructure already runs the package images: compose and .env are not touched, plain start', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    fs.appendFileSync(path.join(b.dir, '.env'), 'KAFKA_SASL_ENABLED=true\n');
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0); // settles the keys a re-run fills in by itself
    const pkg = composeOf(b);
    const current = Object.fromEntries(KEPT_SERVICES.map((s) => [s, s === 'minio' || s === 'minio-init' ? MINIO(4) : imageOf(pkg, s)]));
    up(b, ALL);
    const env0 = b.readEnv();
    const r = await runInstall(b, ['--yes', '--progress', '--messages', 'en', ...setPorts(b)], { FAKE_DOCKER_INFRA_IMAGES: images(current) });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b), pkg);
    assert.doesNotMatch(r.stdout + r.stderr, /Infrastructure kept/);
    assert.equal(envKey(b, 'QS_INFRA_KEPT'), undefined);
    assert.equal(envKey(b, 'MINIO_IMAGE'), MINIO(4));
    assert.doesNotMatch(b.calls(), /--no-recreate/);
    assert.equal(b.readEnv().replace(/^QUBESIGHT_(HOST_DIR|SECRETS_DIR)=.*\n/gm, ''), env0.replace(/^QUBESIGHT_(HOST_DIR|SECRETS_DIR)=.*\n/gm, ''), '.env unchanged');
  });

  it('after Update infrastructure the one-shot containers still show their old images (data-init alpine 3.20, minio-init qs1): a re-run keeps nothing and reverts nothing (found on the AWS host)', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    fs.appendFileSync(path.join(b.dir, '.env'), 'KAFKA_SASL_ENABLED=true\n');
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    const pkg = composeOf(b);
    const current = Object.fromEntries(KEPT_SERVICES.map((s) => [s, s === 'minio' || s === 'minio-init' ? MINIO(4) : imageOf(pkg, s)]));
    current['minio-init'] = MINIO(1); // exited one-shots: the container keeps the image of its last run
    current['data-init'] = 'alpine:3.20';
    up(b, ALL);
    const env0 = b.readEnv();
    const r = await runInstall(b, ['--yes', '--progress', '--messages', 'en', ...setPorts(b)], { FAKE_DOCKER_INFRA_IMAGES: images(current) });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b), pkg);
    assert.doesNotMatch(r.stdout + r.stderr, /Infrastructure kept/);
    assert.equal(envKey(b, 'QS_INFRA_KEPT'), undefined);
    assert.equal(envKey(b, 'MINIO_MC_IMAGE'), MINIO(4), 'the MinIO client image is not moved back');
    assert.doesNotMatch(b.calls(), /--no-recreate/);
    assert.equal(b.readEnv().replace(/^QUBESIGHT_(HOST_DIR|SECRETS_DIR)=.*\n/gm, ''), env0.replace(/^QUBESIGHT_(HOST_DIR|SECRETS_DIR)=.*\n/gm, ''), '.env unchanged');
  });

  it('a patch-managed installation (compose of 2.0.140 untouched, images pinned in .env) is not pinned and not recreated', async () => {
    const b = await existing140({ release: '2.0.141' });
    fs.writeFileSync(path.join(b.dir, 'docker-compose.yml'), pinned(composeOf(b), { ...IMG140, minio: undefined, 'minio-init': undefined }));
    const before = composeOf(b);
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b), before);
    // Redpanda, ClickHouse, PostgreSQL, Vector and the helpers already run what the compose file names: nothing to keep. MinIO (named by .env, qs1) is behind the package's qs4:
    // it is kept, not moved by this script ("Update infrastructure" moves it, with its inventory gate).
    const said = (r.stdout + r.stderr).split('\n').filter((l) => /Infrastructure kept/.test(l)).join('');
    assert.match(said, /minio \(/);
    assert.doesNotMatch(said, /redpanda|clickhouse|metadata-db|vector|restore-mysql|data-init/);
    assert.match(b.calls(), /up -d --no-recreate/);
    assert.equal(envKey(b, 'MINIO_IMAGE'), MINIO(1));
  });

  it('patch-managed installation with the package compose copied over it: infrastructure pinned back to what runs, still no recreate', async () => {
    const b = await existing140({ release: '2.0.141' });
    const pkg = composeOf(b);
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
    const want = { ...IMG140 }; delete want.minio; delete want['minio-init']; delete want['data-init'];
    assert.equal(composeOf(b), pinned(pkg, want));
    assert.match(r.stdout + r.stderr, /Infrastructure kept/);
    assert.doesNotMatch(b.calls(), /--force-recreate/);
  });

  it('a MinIO image of the operator (not a product build) is left alone and is not "kept"', async () => {
    const b = await existing140();
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^MINIO_IMAGE=.*$/m, 'MINIO_IMAGE=registry.example.com/minio:custom').replace(/^MINIO_MC_IMAGE=.*$/m, 'MINIO_MC_IMAGE=registry.example.com/minio:custom'));
    const r = await run(b, [], { FAKE_DOCKER_INFRA_IMAGES: images({ ...IMG140, minio: 'registry.example.com/minio:custom', 'minio-init': 'registry.example.com/minio:custom' }) });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(envKey(b, 'MINIO_IMAGE'), 'registry.example.com/minio:custom');
    assert.doesNotMatch((r.stdout + r.stderr).split('\n').filter((l) => /Infrastructure kept/.test(l)).join(''), /minio/);
  });
});

describe('refusals: before anything is changed', () => {
  const unchanged = (b, compose, env) => { assert.equal(composeOf(b), compose); assert.equal(b.readEnv(), env); assert.ok(!fs.existsSync(path.join(b.dir, 'docker-compose.yml.qs-pkg'))); assert.doesNotMatch(b.calls(), /compose up /); };

  it('data exists but the Redpanda container does not (its running version cannot be read): refused, nothing written', async () => {
    const b = await existing140();
    fs.rmSync(path.join(b.dir, '.fake-docker', 'up_redpanda'));
    fs.mkdirSync(path.join(b.dir, 'redpanda_data'), { recursive: true });
    fs.writeFileSync(path.join(b.dir, 'redpanda_data', 'redpanda.yaml'), 'x');
    const compose = composeOf(b); const env = b.readEnv();
    const r = await run(b);
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /infrastructure version could not be read, so nothing was changed: data exists but there is no redpanda container/);
    assert.match(r.stderr, /signed patch/);
    unchanged(b, compose, env);
  });

  it('the same state with the SAME version installed is not a refusal (a re-run of a 2.0.141 installation)', async () => {
    const b = await existing140();
    fs.writeFileSync(path.join(b.dir, '.env'), b.readEnv().replace(/^QUBESIGHT_VERSION=.*$/m, `QUBESIGHT_VERSION=${pkgVersion(b)}`));
    fs.rmSync(path.join(b.dir, '.fake-docker', 'up_redpanda'));
    fs.mkdirSync(path.join(b.dir, 'redpanda_data'), { recursive: true });
    fs.writeFileSync(path.join(b.dir, 'redpanda_data', 'redpanda.yaml'), 'x');
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
  });

  it('a container whose image is an ID, not a name: refused', async () => {
    const b = await existing140();
    const compose = composeOf(b); const env = b.readEnv();
    const r = await run(b, [], { FAKE_DOCKER_INFRA_IMAGES: images({ ...IMG140, vector: 'sha256:0123456789abcdef' }) });
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /a container whose image is an ID, not a name: vector\(image id\)/);
    unchanged(b, compose, env);
  });

  it('a service whose block has no image line in the compose file is not judged (the file is not ours to read): no refusal, file untouched', async () => {
    const b = await existing140();
    fs.writeFileSync(path.join(b.dir, 'docker-compose.yml'), composeOf(b).replace(/^    image: docker\.redpanda\.com.*$/m, '    # image moved elsewhere'));
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(composeOf(b).includes('# image moved elsewhere'), true);
  });

  it('a NEW directory (no .env) on a server that already runs this project: refused; no .env, no secrets, no start', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--messages', 'en', ...setPorts(b)], { FAKE_DOCKER_PROJECT_CONTAINERS: 'qubesight|redpanda|/root/p140 qubesight|clickhouse|/root/p140' });
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /already runs a QubeSight installation \(project qubesight, directory \/root\/p140\)/);
    assert.match(r.stderr, /OVER the installation directory/);
    assert.match(r.stderr, /nothing was changed/);
    assert.ok(!fs.existsSync(path.join(b.dir, '.env')), 'no .env written');
    assert.ok(!fs.existsSync(path.join(b.dir, 'secrets')), 'no secrets written');
    assert.doesNotMatch(b.calls(), /compose up |compose build/);
  });

  it('cluster node / witness installed with the wizard (project qubesight-node): install.sh of the package does not open a second stack next to it, and touches none of its containers', async () => {
    for (const svcs of ['gateway|/opt/qubesight-node control-plane|/opt/qubesight-node redpanda|/opt/qubesight-node', 'keeper|/opt/qubesight-node etcd|/opt/qubesight-node redpanda|/opt/qubesight-node minio|/opt/qubesight-node']) {
      const b = await box();
      const containers = svcs.split(' ').map((e) => `qubesight-node|${e}`).join(' ');
      const r = await runInstall(b, ['--yes', '--messages', 'en', ...setPorts(b)], { FAKE_DOCKER_PROJECT_CONTAINERS: containers });
      assert.notEqual(r.code, 0);
      assert.match(r.stderr, /cluster node \(or witness\) installed with the wizard/);
      assert.ok(!fs.existsSync(path.join(b.dir, '.env')));
      assert.doesNotMatch(b.calls(), /compose .*-p qubesight-node|compose up /);
    }
  });

  it('a restore on a fresh server (--restore-from) is not stopped by this check', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--messages', 'en', ...setPorts(b), '--restore-from', 'minio', '--restore-endpoint', '192.0.2.9:9400'], { QUBESIGHT_BACKUP_PASSPHRASE: 'yedek-parolasi-123', FAKE_DOCKER_PROJECT_CONTAINERS: 'qubesight|redpanda|/root/p140' });
    assert.doesNotMatch(r.stderr, /already runs a QubeSight installation/);
  });
});

describe('an installer-script cluster node behaves like a single server for this rule', () => {
  it('node with cluster settings in .env and Patroni-era infrastructure on 140 images keeps them', async () => {
    const b = await existing140();
    fs.appendFileSync(path.join(b.dir, '.env'), 'QUBESIGHT_NODE_LAYOUT=install\n');
    const r = await run(b);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout + r.stderr, /Infrastructure kept/);
    assert.equal(imageOf(composeOf(b), 'redpanda'), IMG140.redpanda);
  });

  it('the repository copy of install.sh really is the file under test (guard present)', () => {
    assert.match(fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8'), /qs_infra_guard\(\)/);
  });
});
