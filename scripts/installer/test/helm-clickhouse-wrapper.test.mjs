// Helm chart: ClickHouse start wrapper (same behaviour as the compose install, pipeline/clickhouse/qs-start.sh).
// The chart can only read files inside its own directory, so it carries a copy; this test proves the copy is byte-identical and that the
// template wires it. `helm template` is exercised only when helm is installed.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { REPO } from './helpers.mjs';

const CHART = path.join(REPO, 'deploy/helm/qubesight');
const SCRIPT = path.join(REPO, 'pipeline/clickhouse/qs-start.sh');
const COPY = path.join(CHART, 'files/qs-clickhouse-start.sh');
const TPL = fs.readFileSync(path.join(CHART, 'templates/clickhouse.yaml'), 'utf8');
const VALUES = fs.readFileSync(path.join(CHART, 'values.yaml'), 'utf8');

describe('helm chart: ClickHouse start wrapper', () => {
  it('the chart copy of the script is identical to pipeline/clickhouse/qs-start.sh', () => {
    assert.ok(fs.readFileSync(COPY).equals(fs.readFileSync(SCRIPT)), 'copy deploy/helm/qubesight/files/qs-clickhouse-start.sh differs from pipeline/clickhouse/qs-start.sh');
  });

  it('the template mounts the ConfigMap script and uses it as the command, like compose', () => {
    assert.match(TPL, /\.Files\.Get "files\/qs-clickhouse-start\.sh"/);
    assert.match(TPL, /command: \["\/bin\/bash", "\/usr\/local\/bin\/qs-clickhouse-start\.sh"\]/);
    assert.match(TPL, /mountPath: \/usr\/local\/bin\/qs-clickhouse-start\.sh/);
    assert.match(TPL, /name: QS_CLICKHOUSE_MEMORY_LIMIT/);
    assert.match(TPL, /\$chMemLimit = \.memory/);
    assert.match(TPL, /kind: ConfigMap/);
  });

  it('is opt-out (default on) and absent without a memory limit', () => {
    assert.match(VALUES, /startWrapper:\n\s+enabled: true/);
    assert.match(TPL, /dig "startWrapper" "enabled" true/); // older values files without the key keep the wrapper on
    assert.match(TPL, /\$chWrapper := and \$chMemLimit/); // empty limit -> no wrapper
  });

  it('the script understands the Kubernetes suffixes the chart passes (Gi, Mi, G, plain bytes)', () => {
    const run = (v) => spawnSync('bash', ['-c', `QS_SOURCE_ONLY=1 source "${SCRIPT}"; to_bytes "${v}"`], { encoding: 'utf8' }).stdout.trim();
    assert.equal(run('16Gi'), String(16 * 1024 ** 3));
    assert.equal(run('512Mi'), String(512 * 1024 ** 2));
    assert.equal(run('4G'), String(4 * 1024 ** 3));
    assert.equal(run('1073741824'), '1073741824');
  });

  const helm = spawnSync('helm', ['version', '--short'], { encoding: 'utf8' });
  const tpl = (...sets) => spawnSync('helm', ['template', 'qs', CHART, ...sets.flatMap((s) => ['--set', s])], { encoding: 'utf8' });
  it('helm template: wrapper on by default, off with the opt-out or without a limit', { skip: helm.status !== 0 && 'helm not installed' }, () => {
    const on = tpl();
    assert.equal(on.status, 0, on.stderr);
    assert.match(on.stdout, /QS_CLICKHOUSE_MEMORY_LIMIT/);
    assert.match(on.stdout, /qs-clickhouse-start\.sh/);
    const off = tpl('clickhouse.startWrapper.enabled=false');
    assert.equal(off.status, 0, off.stderr);
    assert.doesNotMatch(off.stdout, /qs-clickhouse-start/);
    const noLimit = tpl('clickhouse.resources.limits.memory=null');
    assert.equal(noLimit.status, 0, noLimit.stderr);
    assert.doesNotMatch(noLimit.stdout, /qs-clickhouse-start/);
  });
});

describe('helm chart: product ClickHouse settings (memory.xml, users.xml, system-logs.xml)', () => {
  // ClickHouse 26.8 sends crash reports to the vendor and opens its port before the tables are loaded unless told otherwise, and changes the
  // meaning of many setting defaults unless the 24.3 compatibility profile is on. The compose install mounts these files; the chart must too.
  const pairs = [
    ['pipeline/clickhouse/memory.xml', 'files/qs-clickhouse-memory.xml', 'config.d/memory.xml', 'memory.xml'],
    ['pipeline/clickhouse/users.xml', 'files/qs-clickhouse-users.xml', 'users.d/tuning.xml', 'tuning.xml'],
    ['pipeline/clickhouse/system-logs.xml', 'files/qs-clickhouse-system-logs.xml', 'config.d/system-logs.xml', 'system-logs.xml'],
  ];
  for (const [src, copy, mount, key] of pairs) {
    it(`the chart copy ${copy} is identical to ${src} and is mounted at ${mount}`, () => {
      assert.ok(fs.readFileSync(path.join(CHART, copy)).equals(fs.readFileSync(path.join(REPO, src))), `${copy} differs from ${src}: copy it again`);
      assert.match(TPL, new RegExp(`\\.Files\\.Get "${copy.replace(/[.]/g, '\\.')}"`));
      assert.match(TPL, new RegExp(`mountPath: /etc/clickhouse-server/${mount.replace(/[.]/g, '\\.')}\\n\\s+subPath: ${key.replace(/[.]/g, '\\.')}`));
    });
  }

  it('the settings that matter are in the copies: crash reports off, synchronous database load, 24.3 compatibility', () => {
    const mem = fs.readFileSync(path.join(CHART, 'files/qs-clickhouse-memory.xml'), 'utf8');
    assert.match(mem, /<send_crash_reports>\s*<enabled>false<\/enabled>\s*<\/send_crash_reports>/);
    assert.match(mem, /<async_load_databases>false<\/async_load_databases>/);
    assert.match(fs.readFileSync(path.join(CHART, 'files/qs-clickhouse-users.xml'), 'utf8'), /<compatibility>24\.3<\/compatibility>/);
  });

  it('the config ConfigMap and its volume exist whether or not the start wrapper is on', () => {
    assert.match(TPL, /-clickhouse-config/);
    // the volume is outside the wrapper condition
    const vol = TPL.slice(TPL.indexOf('      volumes:'));
    assert.match(vol, /- name: qs-config/);
    assert.ok(vol.indexOf('- name: qs-config') < vol.indexOf('{{- if $chWrapper }}'), 'qs-config volume must not depend on the wrapper');
  });

  it('the chart runs the derived ClickHouse image (log-db) built on a locked vendor row', () => {
    const lock = fs.readFileSync(path.join(REPO, 'deploy/images.lock'), 'utf8');
    const chv = fs.readFileSync(path.join(REPO, 'cmd/control-plane/internal/infraupg/chversion.go'), 'utf8');
    const target = /ClickHouseTargetRef = "([^"]+)"/.exec(chv)[1];
    const base = /ClickHouseBaseRef = "([^"]+)"/.exec(chv)[1];
    const m = /repository: (qubesight\/log-db)\n\s+tag: "([^"]+)"/.exec(VALUES);
    assert.ok(m, 'chart ClickHouse is not the derived image qubesight/log-db');
    assert.equal(`${m[1]}:${m[2]}`, target, 'chart ClickHouse image differs from infraupg.ClickHouseTargetRef');
    assert.ok(lock.includes(`${base}\t`), 'the base row of the derived ClickHouse image is not in deploy/images.lock');
  });
});
