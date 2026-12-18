// uninstall.sh: kur-sil döngüsü. Sahte docker kullanılır (test/fixtures/shim/docker); gerçek Docker'a dokunulmaz.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);

function runUninstall(b, args, env = {}) {
  return new Promise((resolve) => {
    const child = spawn('bash', [path.join(b.dir, 'uninstall.sh'), ...args], { cwd: b.dir, env: { ...b.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'], detached: true });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (c) => (stdout += c));
    child.stderr.on('data', (c) => (stderr += c));
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });
}
async function installed() {
  const b = await makeSandbox();
  boxes.push(b);
  const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--set', 'COMPOSE_PROJECT_NAME=qsfake']);
  assert.equal(r.code, 0, r.stderr);
  for (const d of ['clickhouse_data', 'clickhouse_cold', 'redpanda_data', 'archive_drop']) {
    fs.mkdirSync(path.join(b.dir, d), { recursive: true });
    fs.writeFileSync(path.join(b.dir, d, 'x'), 'veri');
  }
  fs.writeFileSync(path.join(b.dir, 'secrets', '.gitkeep'), '');
  return b;
}
const exists = (b, rel) => fs.existsSync(path.join(b.dir, rel));

describe('uninstall.sh', () => {
  it('--yes: konteynerler/birimler (compose down -v, proje adıyla), veri dizinleri, .env ve üretilmiş gizli dosyalar silinir; kaynak kalır', async () => {
    const b = await installed();
    assert.ok(exists(b, '.env') && fs.readdirSync(path.join(b.dir, 'secrets')).length > 1, 'ön koşul: kurulum .env ve secrets üretmeli');
    const r = await runUninstall(b, ['--yes']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.calls(), /compose -p qsfake down --remove-orphans --timeout 20 -v/);
    for (const d of ['clickhouse_data', 'clickhouse_cold', 'redpanda_data', 'archive_drop', '.env']) assert.equal(exists(b, d), false, `${d} silinmeli`);
    assert.deepEqual(fs.readdirSync(path.join(b.dir, 'secrets')), ['.gitkeep']);
    for (const f of ['install.sh', 'docker-compose.yml', 'uninstall.sh']) assert.ok(exists(b, f), `${f} kalmalı`);
    const again = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(again.code, 0, `silindikten sonra yeniden kurulabilmeli: ${again.stderr}`);
  });

  it('--keep-data ve --keep-config: birimler (-v yok), veri dizinleri, .env ve gizli dosyalar kalır', async () => {
    const b = await installed();
    const secrets = fs.readdirSync(path.join(b.dir, 'secrets')).sort();
    const r = await runUninstall(b, ['--yes', '--keep-data', '--keep-config']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(b.calls(), /compose -p qsfake down --remove-orphans --timeout 20(\n|$)/);
    assert.doesNotMatch(b.calls(), /down .* -v/);
    for (const d of ['clickhouse_data', 'redpanda_data', '.env']) assert.ok(exists(b, d), `${d} kalmalı`);
    assert.deepEqual(fs.readdirSync(path.join(b.dir, 'secrets')).sort(), secrets);
  });

  it('onay yoksa (terminal yok, --yes yok) hiçbir şey silinmez; dizin dışındaki soğuk katmana dokunulmaz', async () => {
    const b = await installed();
    const r = await runUninstall(b, []);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /--yes/);
    assert.ok(exists(b, '.env') && exists(b, 'clickhouse_data'));
    assert.doesNotMatch(b.calls(), /down/);

    const outside = fs.mkdtempSync(path.join(path.dirname(b.dir), 'qs-cold-'));
    fs.writeFileSync(path.join(outside, 'x'), 'soğuk');
    fs.appendFileSync(path.join(b.dir, '.env'), `CLICKHOUSE_COLD_DIR=${outside}\n`);
    const r2 = await runUninstall(b, ['--yes']);
    assert.equal(r2.code, 0, r2.stderr);
    assert.ok(fs.existsSync(path.join(outside, 'x')), 'dizin dışındaki soğuk katman silinmemeli');
    assert.match(r2.stdout, /SİLİNMEZ/);
    fs.rmSync(outside, { recursive: true, force: true });
  });

  it('küme verisi (cluster_data/keeper) silinmez, zaman damgalı adla kenara alınır; --keep-data ile yerinde kalır; düğüm düzeninde eski Keeper verisi varsa uyarır', async () => {
    const b = await installed();
    fs.mkdirSync(path.join(b.dir, 'cluster_data', 'keeper', 'log'), { recursive: true });
    fs.writeFileSync(path.join(b.dir, 'cluster_data', 'keeper', 'log', 'changelog_1_100000.bin'), 'eski raft');
    const nodeData = fs.mkdtempSync(path.join(path.dirname(b.dir), 'qs-node-'));
    fs.mkdirSync(path.join(nodeData, 'keeper', 'log'), { recursive: true });
    fs.writeFileSync(path.join(nodeData, 'keeper', 'log', 'x'), 'eski');
    const kept = await runUninstall(b, ['--yes', '--keep-data', '--keep-config'], { QUBESIGHT_NODE_DATA_DIR: nodeData });
    assert.equal(kept.code, 0, kept.stderr);
    assert.ok(exists(b, 'cluster_data/keeper/log/changelog_1_100000.bin'), '--keep-data: cluster_data yerinde kalmalı');
    const r = await runUninstall(b, ['--yes'], { QUBESIGHT_NODE_DATA_DIR: nodeData });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(exists(b, 'cluster_data'), false, 'cluster_data yerinde kalmamalı');
    const aside = fs.readdirSync(b.dir).filter((n) => n.startsWith('cluster_data.uninstalled-'));
    assert.equal(aside.length, 1, `kenara alınmalı: ${fs.readdirSync(b.dir)}`);
    assert.equal(fs.readFileSync(path.join(b.dir, aside[0], 'keeper', 'log', 'changelog_1_100000.bin'), 'utf8'), 'eski raft');
    assert.match(r.stdout + r.stderr, /kenara alındı/);
    assert.match(r.stdout + r.stderr, new RegExp(`${nodeData.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}/keeper önceki bir kümenin`));
    assert.ok(fs.existsSync(path.join(nodeData, 'keeper', 'log', 'x')), 'düğüm düzenindeki veriye dokunulmamalı');
    fs.rmSync(nodeData, { recursive: true, force: true });
  });

  it('ürünün küme SSH anahtarı (qubesight-cluster) authorized_keys\'ten silinir; başka satırlar kalır; --keep-config ile kalır (SEC-05 #4)', async () => {
    const mk = (b) => {
      const home = path.join(b.dir, 'fakehome');
      fs.mkdirSync(path.join(home, '.ssh'), { recursive: true });
      const ak = path.join(home, '.ssh', 'authorized_keys');
      fs.writeFileSync(ak, 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIA qubesight-cluster\nssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB ops@laptop\nssh-rsa AAAAB3Nza qubesight-cluster-not\n');
      const pw = path.join(b.dir, 'fakepasswd');
      fs.writeFileSync(pw, `root:x:0:0:root:${home}:/bin/bash\nnobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\n`);
      return { ak, pw };
    };
    const b = await installed();
    const { ak, pw } = mk(b);
    const r = await runUninstall(b, ['--yes'], { QS_TEST_PASSWD_FILE: pw });
    assert.equal(r.code, 0, r.stderr);
    assert.equal(fs.readFileSync(ak, 'utf8'), 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB ops@laptop\nssh-rsa AAAAB3Nza qubesight-cluster-not\n');
    assert.match(r.stdout, /Ürünün küme SSH anahtarı siliniyor: root/);

    const k = await installed();
    const kk = mk(k);
    const before = fs.readFileSync(kk.ak, 'utf8');
    const rk = await runUninstall(k, ['--yes', '--keep-config'], { QS_TEST_PASSWD_FILE: kk.pw });
    assert.equal(rk.code, 0, rk.stderr);
    assert.equal(fs.readFileSync(kk.ak, 'utf8'), before);
  });
});
