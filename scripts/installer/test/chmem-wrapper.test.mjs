// ClickHouse start wrapper (2.0.140, pipeline/clickhouse/qs-start.sh).
// Defect: ClickHouse 24.3 on Docker 29 / cgroup v2 does not see the container memory limit ("Cannot find cgroups v1 or v2 current memory file"), so
// max_server_memory_usage_to_ram_ratio is applied to the HOST memory and a heavy query makes the kernel kill the container instead of failing with
// a memory error. The wrapper writes an explicit max_server_memory_usage = 80 % of the container limit.
//
// Part 1 (always): the script's size parsing and decision logic, driven with fake cgroup files.
// Part 2 (needs Docker and the local image clickhouse/clickhouse-server:26.8.65.19; skipped cleanly otherwise): real containers started with the wiring
// read from docker-compose.yml (entrypoint, mounts), asserting the ceiling ClickHouse reports and that a query over it fails without an OOM kill.
// Part 3: every place that defines the ClickHouse container carries the entrypoint and the mount.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { after, describe, it } from 'node:test';
import { REPO } from './helpers.mjs';

const SCRIPT = path.join(REPO, 'pipeline/clickhouse/qs-start.sh');
const IMAGE = 'clickhouse/clickhouse-server:26.8.65.19';
const GIB = 1024 ** 3;
const ceil = (limit) => Math.floor((limit * 80) / 100); // chlimit.ServerRatio 0.80, rounded down

const sh = (script, env = {}) => spawnSync('bash', ['-c', script], { encoding: 'utf8', env: { PATH: process.env.PATH, ...env } });

// Runs the wrapper (not the server) against fake cgroup / meminfo files; returns what it wrote.
function runWrapper({ envLimit, v2, v1, hostKB = 8 * 1024 * 1024, readOnlyDir = false } = {}) {
  const d = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-chmem-'));
  try {
    const cg = path.join(d, 'cg');
    fs.mkdirSync(path.join(cg, 'memory'), { recursive: true });
    if (v2 !== undefined) fs.writeFileSync(path.join(cg, 'memory.max'), `${v2}\n`);
    if (v1 !== undefined) fs.writeFileSync(path.join(cg, 'memory/memory.limit_in_bytes'), `${v1}\n`);
    fs.writeFileSync(path.join(d, 'meminfo'), `MemTotal:       ${hostKB} kB\nMemFree: 1 kB\n`);
    const conf = path.join(d, 'config.d');
    fs.mkdirSync(conf);
    if (readOnlyDir) fs.chmodSync(conf, 0o555);
    const fakeEntry = path.join(d, 'entry.sh');
    fs.writeFileSync(fakeEntry, '#!/bin/sh\necho "ENTRY:$*"\n', { mode: 0o755 });
    const env = { QS_CH_CONFIG_D: conf, QS_CGROUP_ROOT: cg, QS_MEMINFO: path.join(d, 'meminfo'), QS_CH_ENTRYPOINT: fakeEntry };
    if (envLimit !== undefined) env.QS_CLICKHOUSE_MEMORY_LIMIT = envLimit;
    const r = sh(`bash "${SCRIPT}" --arg1 value2`, env);
    const f = path.join(conf, 'zz-qs-memory-limit.xml');
    const xml = fs.existsSync(f) ? fs.readFileSync(f, 'utf8') : null;
    if (readOnlyDir) fs.chmodSync(conf, 0o755);
    return { r, xml, ceiling: xml && Number(/<max_server_memory_usage>(\d+)</.exec(xml)[1]), macro: xml && Number(/<qs_memory_limit>(\d+)</.exec(xml)[1]) };
  } finally {
    fs.rmSync(d, { recursive: true, force: true });
  }
}

describe('qs-start.sh: limit detection (no Docker)', () => {
  it('start the image entrypoint with the original arguments, always', () => {
    for (const o of [{}, { envLimit: '1G' }, { v2: '1073741824' }, { envLimit: 'garbage' }]) {
      const { r } = runWrapper(o);
      assert.equal(r.status, 0, r.stderr);
      assert.match(r.stdout, /^ENTRY:--arg1 value2$/m, JSON.stringify(o));
    }
  });

  it('size spellings: 4G, 4096M, 1.5G, 512m, 2GiB and plain bytes', () => {
    for (const [txt, bytes] of [['4G', 4 * GIB], ['4096M', 4 * GIB], ['1.5G', 1.5 * GIB], ['512m', 512 * 1024 ** 2], ['2GiB', 2 * GIB], [String(3 * GIB), 3 * GIB]]) {
      const w = runWrapper({ envLimit: txt });
      assert.equal(w.macro, bytes, `${txt} -> ${bytes}: ${w.r.stderr}`);
      assert.equal(w.ceiling, ceil(bytes), txt);
    }
    // Not a size: ignored with a log line, never fatal.
    const bad = runWrapper({ envLimit: 'lots' });
    assert.equal(bad.xml, null);
    assert.match(bad.r.stderr, /not a size/);
  });

  it('cgroup v2 memory.max is used when no env is given; "max" means none', () => {
    assert.equal(runWrapper({ v2: String(GIB) }).ceiling, ceil(GIB));
    assert.equal(runWrapper({ v2: 'max' }).xml, null);
  });

  it('cgroup v1 limit is used; the huge "unlimited" value is ignored', () => {
    assert.equal(runWrapper({ v1: String(2 * GIB) }).ceiling, ceil(2 * GIB));
    assert.equal(runWrapper({ v1: '9223372036854771712' }).xml, null);
  });

  it('several sources: the smallest wins (the kernel kills at the smallest); env 2G with a 1 GiB container gives the 1 GiB ceiling', () => {
    assert.equal(runWrapper({ envLimit: '2G', v2: String(GIB) }).ceiling, ceil(GIB));
    assert.equal(runWrapper({ envLimit: '1G', v2: String(2 * GIB) }).ceiling, ceil(GIB));
  });

  it('no limit known, or limit not below the host memory: nothing is written (the ratio of memory.xml applies)', () => {
    const none = runWrapper({});
    assert.equal(none.xml, null);
    assert.match(none.r.stderr, /no memory limit found/);
    assert.equal(runWrapper({ envLimit: '16G', hostKB: 8 * 1024 * 1024 }).xml, null);
    assert.equal(runWrapper({ envLimit: '8G', hostKB: 8 * 1024 * 1024 }).xml, null);
    assert.equal(runWrapper({ envLimit: '4G', hostKB: 8 * 1024 * 1024 }).ceiling, ceil(4 * GIB));
  });

  it('floor(0.8 x 1 GiB) = 858993459', () => {
    assert.equal(runWrapper({ envLimit: '1G' }).ceiling, 858993459);
  });

  it('an unwritable config directory is one log line and the server still starts', { skip: process.getuid?.() === 0 && 'root ignores directory modes' }, () => {
    const w = runWrapper({ envLimit: '1G', readOnlyDir: true });
    assert.equal(w.r.status, 0);
    assert.equal(w.xml, null);
    assert.match(w.r.stderr, /WARNING: cannot write/);
    assert.match(w.r.stdout, /^ENTRY:/m);
  });

  it('is idempotent across restarts and drops a stale file when the limit is gone', () => {
    const d = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-chmem-'));
    try {
      const conf = path.join(d, 'config.d');
      fs.mkdirSync(conf);
      fs.writeFileSync(path.join(d, 'meminfo'), 'MemTotal: 8388608 kB\n');
      const base = { QS_CH_CONFIG_D: conf, QS_CGROUP_ROOT: path.join(d, 'none'), QS_MEMINFO: path.join(d, 'meminfo'), QS_CH_ENTRYPOINT: '/bin/true' };
      const run = (extra) => sh(`bash "${SCRIPT}"`, { ...base, ...extra });
      const f = path.join(conf, 'zz-qs-memory-limit.xml');
      run({ QS_CLICKHOUSE_MEMORY_LIMIT: '1G' });
      const a = fs.readFileSync(f, 'utf8');
      run({ QS_CLICKHOUSE_MEMORY_LIMIT: '1G' });
      assert.equal(fs.readFileSync(f, 'utf8'), a);
      run({ QS_CLICKHOUSE_MEMORY_LIMIT: '2G' });
      assert.match(fs.readFileSync(f, 'utf8'), new RegExp(`>${ceil(2 * GIB)}<`));
      run({});
      assert.ok(!fs.existsSync(f), 'a stale ceiling must not survive a start without a limit');
      assert.deepEqual(fs.readdirSync(conf), [], 'no temp files left behind');
    } finally {
      fs.rmSync(d, { recursive: true, force: true });
    }
  });

  it('the wrapper works with only bash and coreutils (no awk, no python)', () => {
    const src = fs.readFileSync(SCRIPT, 'utf8').split('\n').filter((l) => !l.trim().startsWith('#')).join('\n');
    for (const tool of ['awk', 'python', 'perl', 'jq', 'sed ']) assert.ok(!src.includes(tool), `${tool} is not guaranteed in the image`);
  });
});

describe('qs-start.sh: the 80 % is the same number as chlimit.ServerRatio and memory.xml', () => {
  it('three places, one value', () => {
    const script = /^QS_RATIO_PERCENT=(\d+)$/m.exec(fs.readFileSync(SCRIPT, 'utf8'));
    const xml = /<max_server_memory_usage_to_ram_ratio>([\d.]+)</.exec(fs.readFileSync(path.join(REPO, 'pipeline/clickhouse/memory.xml'), 'utf8'));
    const go = /ServerRatio\s*=\s*([\d.]+)/.exec(fs.readFileSync(path.join(REPO, 'cmd/control-plane/internal/chlimit/chlimit.go'), 'utf8'));
    assert.ok(script && xml && go);
    assert.equal(Number(script[1]) / 100, Number(xml[1]));
    assert.equal(Number(script[1]) / 100, Number(go[1]));
  });
});

// ---- wiring: every definition of the ClickHouse container -------------------------------------------------------------------------------------------
const ENTRY_RE = /entrypoint:\s*\["\/bin\/bash",\s*"\/usr\/local\/bin\/qs-clickhouse-start\.sh"\]/;
const MOUNT_RE = /\.\/pipeline\/clickhouse\/qs-start\.sh:\/usr\/local\/bin\/qs-clickhouse-start\.sh:ro/;

function serviceBlock(file, name) {
  const lines = fs.readFileSync(file, 'utf8').split('\n');
  const start = lines.findIndex((l) => l === `  ${name}:`);
  assert.ok(start >= 0, `${file}: service ${name} not found`);
  let end = start + 1;
  while (end < lines.length && !/^  \S/.test(lines[end])) end++;
  return lines.slice(start, end).join('\n');
}

describe('qs-start.sh: wired into every ClickHouse container definition', () => {
  it('root docker-compose.yml and the copy embedded in the setup binary', () => {
    for (const f of ['docker-compose.yml', 'cmd/control-plane/internal/setup/stack/docker-compose.yml']) {
      const b = serviceBlock(path.join(REPO, f), 'clickhouse');
      assert.match(b, ENTRY_RE, `${f}: entrypoint`);
      assert.match(b, MOUNT_RE, `${f}: wrapper mount`);
      assert.match(b, /QS_CLICKHOUSE_MEMORY_LIMIT:\s*"\$\{CLICKHOUSE_MEMORY:-4G\}"/, `${f}: limit env follows CLICKHOUSE_MEMORY`);
      assert.match(b, /memory:\s*\$\{CLICKHOUSE_MEMORY:-4G\}/, `${f}: the container limit it mirrors`);
    }
    assert.equal(
      fs.readFileSync(path.join(REPO, 'cmd/control-plane/internal/setup/stack/pipeline/clickhouse/qs-start.sh'), 'utf8'),
      fs.readFileSync(SCRIPT, 'utf8'),
      'embedded wrapper differs: run make sync-stack',
    );
  });

  // The Enterprise cluster files are not part of the Community source tree; the check then has nothing to look at.
  it('cluster node rendering (ee/clusternode/render.go) deliberately does NOT use it (R13-1)', { skip: !fs.existsSync(path.join(REPO, 'cmd/control-plane/ee/clusternode/render.go')) }, () => {
    // Rendered nodes have no container memory limit, so the wrapper has nothing to do there; adding it changed a protected service definition and
    // made the re-render preview `blocked` on every node joined by 2.0.139.
    const render = fs.readFileSync(path.join(REPO, 'cmd/control-plane/ee/clusternode/render.go'), 'utf8');
    assert.doesNotMatch(render, ENTRY_RE);
    assert.doesNotMatch(render, MOUNT_RE);
    const jobs = fs.readFileSync(path.join(REPO, 'cmd/control-plane/internal/api/assurance_cluster_jobs_ee.go'), 'utf8');
    assert.doesNotMatch(jobs, /"qs-start\.sh"/, 'chStackConfigs must not ship qs-start.sh to rendered nodes');
  });

  it('install.sh --resize-clickhouse knows the wrapper', () => {
    const inst = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
    assert.match(inst, /ch_wrapper_files\(\)/);
    assert.match(inst, /Config\.Entrypoint/);
  });
});

// ---- real containers ---------------------------------------------------------------------------------------------------------------------------------
const docker = (...args) => spawnSync('docker', args, { encoding: 'utf8' });
const haveDocker = (() => {
  if (spawnSync('docker', ['info'], { encoding: 'utf8' }).status !== 0) return false;
  return docker('image', 'inspect', IMAGE).status === 0;
})();
const created = [];
after(() => {
  for (const n of created) docker('rm', '-f', n);
});

// The ClickHouse service of docker-compose.yml turned into `docker run` arguments: its entrypoint, its wrapper and memory.xml mounts (the other mounts
// are irrelevant to memory). `composeFile` lets the same test run against an older compose file.
function composeRunArgs(composeFile, limitEnv) {
  const block = serviceBlock(composeFile, 'clickhouse');
  const root = path.dirname(composeFile);
  const args = [];
  let entry = null;
  const m = /entrypoint:\s*(\[.*\])/.exec(block);
  if (m) entry = JSON.parse(m[1]);
  for (const mm of block.matchAll(/- (\.\/pipeline\/clickhouse\/(?:qs-start\.sh|memory\.xml)):(\S+)/g)) {
    args.push('-v', `${path.join(root, mm[1])}:${mm[2]}`);
  }
  if (limitEnv && /QS_CLICKHOUSE_MEMORY_LIMIT/.test(block)) args.push('-e', `QS_CLICKHOUSE_MEMORY_LIMIT=${limitEnv}`);
  return { args, entry };
}

async function startCH(name, { memory, limitEnv, user, composeFile = path.join(REPO, 'docker-compose.yml') }) {
  const { args, entry } = composeRunArgs(composeFile, limitEnv);
  const run = ['run', '-d', '--name', name, '-e', 'CLICKHOUSE_PASSWORD=pw', ...(memory ? ['--memory', memory] : []), ...(user ? ['--user', user] : []), ...args];
  if (entry) run.push('--entrypoint', entry[0]);
  run.push(IMAGE, ...(entry ? entry.slice(1) : []));
  created.push(name);
  const r = docker(...run);
  assert.equal(r.status, 0, r.stderr);
  for (let i = 0; i < 90; i++) {
    if (chq(name, 'SELECT 1').status === 0) return;
    await new Promise((res) => setTimeout(res, 1000));
  }
  assert.fail(`${name}: ClickHouse did not answer\n${docker('logs', '--tail', '30', name).stderr}`);
}
const chq = (name, sql, extra = []) => docker('exec', name, 'clickhouse-client', '--password', 'pw', ...extra, '--query', sql);
const ceilingOf = (name) => Number(chq(name, "SELECT value FROM system.server_settings WHERE name = 'max_server_memory_usage'").stdout.trim());
const inspect = (name, fmt) => docker('inspect', '--format', fmt, name).stdout.trim();

describe('qs-start.sh: real ClickHouse 24.3 container', { skip: !haveDocker && 'Docker or the local image clickhouse/clickhouse-server:26.8.65.19 is not available' }, () => {
  const composeFile = process.env.QS_CHMEM_COMPOSE || path.join(REPO, 'docker-compose.yml'); // override only to show the old compose file fails

  it('--memory 1g: the ceiling is 80 % of the container limit, a bigger query fails with a memory error, the container is not OOM-killed', { timeout: 240000 }, async () => {
    const name = 'qs140-chmem-limit';
    await startCH(name, { memory: '1g', limitEnv: '1G', composeFile });
    assert.equal(ceilingOf(name), ceil(GIB), 'max_server_memory_usage must be floor(0.8 x 1 GiB)');
    // 2.4 GB of array against an 0.86 GB server ceiling; the per-query limits are lifted so only the SERVER ceiling can stop it.
    const q = chq(name, 'SELECT length(groupArray(number)) FROM numbers(300000000)', ['--max_memory_usage=0', '--max_threads=1']);
    assert.notEqual(q.status, 0, 'the query must not succeed');
    assert.match(q.stderr, /MEMORY_LIMIT_EXCEEDED|Memory limit .* exceeded/);
    assert.equal(inspect(name, '{{.State.OOMKilled}}'), 'false');
    assert.equal(inspect(name, '{{.State.Running}}'), 'true');
    assert.equal(chq(name, 'SELECT 1').stdout.trim(), '1', 'server still answers after the failed query');
  });

  it('no memory limit and no env: nothing is written, the server starts, the ratio applies', { timeout: 180000 }, async () => {
    const name = 'qs140-chmem-nolimit';
    await startCH(name, { composeFile });
    const f = docker('exec', name, 'ls', '/etc/clickhouse-server/config.d');
    assert.doesNotMatch(f.stdout, /zz-qs-memory-limit/);
    assert.ok(ceilingOf(name) > 0);
  });

  it('env 2G while the container limit is 1g: the smaller (the real kill threshold) wins', { timeout: 180000 }, async () => {
    const name = 'qs140-chmem-envbig';
    await startCH(name, { memory: '1g', limitEnv: '2G', composeFile });
    assert.equal(ceilingOf(name), ceil(GIB));
  });

  it('started as the clickhouse user (docker run --user), the wrapper still writes the ceiling', { timeout: 180000 }, async () => {
    const name = 'qs140-chmem-user';
    await startCH(name, { memory: '1g', limitEnv: '1G', user: '101:101', composeFile });
    assert.equal(ceilingOf(name), ceil(GIB));
  });

  it('the recorded limit is readable through SQL (system.macros qs_memory_limit) for the health rule', { timeout: 180000 }, async () => {
    const name = 'qs140-chmem-limit';
    const r = chq(name, "SELECT substitution FROM system.macros WHERE macro = 'qs_memory_limit'");
    assert.equal(r.stdout.trim(), String(GIB), r.stderr);
  });

  it('a restart of the same container keeps the ceiling (idempotent)', { timeout: 180000 }, async () => {
    const name = 'qs140-chmem-limit';
    assert.equal(docker('restart', name).status, 0);
    for (let i = 0; i < 60 && chq(name, 'SELECT 1').status !== 0; i++) await new Promise((res) => setTimeout(res, 1000));
    assert.equal(ceilingOf(name), ceil(GIB));
  });
});
