// pipeline/redpanda/kafka-auth.sh must work against an old (23.2) and a new (26.2) broker: the rpk command names differ, and the new broker starts with
// Enterprise features switched on. A stub `rpk` that answers like each version drives the REAL script; the test reads the calls the script made.
// No broker is needed (Mac-safe). What the real rpk prints is checked in the rpk sources (docs/plans/REDPANDA_UPGRADE_2_0_141.md section 4).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..', '..');
const SCRIPTS = ['pipeline/redpanda/kafka-auth.sh', 'cmd/control-plane/internal/setup/stack/pipeline/redpanda/kafka-auth.sh'];

// The stub: VERSION=old|new. State (cluster config values, users, topics) lives in $STATE, one file per key; every call is appended to $STATE/calls.
const STUB = `#!/usr/bin/env bash
echo "rpk $*" >> "$STATE/calls"
cfg() { cat "$STATE/cfg.$1" 2>/dev/null; }
case "$1 $2 $3" in
  "security acl --help"|"security user --help") [ "$VERSION" = new ] && exit 0; echo "unknown command" >&2; exit 1 ;;
esac
case "$1 $2" in
  "cluster health") printf 'Healthy:                     true\\nController ID:               0\\n'; exit 0 ;;
  "cluster info") exit 0 ;;
esac
if [ "$1 $2" = "cluster config" ]; then
  case "$3" in
    get)
      case "$4" in
        core_balancing_continuous|partition_autobalancing_mode_only_new) [ "$VERSION" = new ] || { echo "property '$4' not found" >&2; exit 1; } ;;
      esac
      v="$(cfg "$4")"
      if [ -z "$v" ]; then case "$4" in
        superusers) v="[]" ;; kafka_enable_authorization) v=null ;; enable_sasl) v=false ;; admin_api_require_auth) v=false ;;
        partition_autobalancing_mode) [ "$VERSION" = new ] && v=continuous || v=node_add ;;
        core_balancing_continuous) v=true ;; enable_metrics_reporter) v=true ;; *) v=null ;; esac; fi
      printf '%s\\n' "$v"; exit 0 ;;
    set) printf '%s' "$5" > "$STATE/cfg.$4"; exit 0 ;;
  esac
fi
users_cmd=0
[ "$1 $2" = "security user" ] && [ "$VERSION" = new ] && users_cmd=1
[ "$1 $2" = "acl user" ] && users_cmd=1
if [ "$users_cmd" = 1 ]; then
  case "$3" in
    list) printf 'Username\\n'; cat "$STATE/users" 2>/dev/null; exit 0 ;;
    create) echo "$4" >> "$STATE/users"; exit 0 ;;
    update) exit 0 ;;
  esac
fi
if { [ "$1 $2 $3" = "security acl create" ] && [ "$VERSION" = new ]; } || [ "$1 $2" = "acl create" ]; then exit 0; fi
case "$1 $2" in
  "topic list") printf 'NAME  PARTITIONS  REPLICAS\\n'; cat "$STATE/topics" 2>/dev/null; exit 0 ;;
  "topic create") printf '%s  1  1\\n' "$3" >> "$STATE/topics"; exit 0 ;;
esac
echo "stub rpk: unhandled: $*" >&2; exit 2
`;

function run(script, version, extra = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kafka-auth-'));
  const bin = path.join(dir, 'bin');
  const state = path.join(dir, 'state');
  fs.mkdirSync(bin); fs.mkdirSync(state);
  fs.writeFileSync(path.join(bin, 'rpk'), STUB, { mode: 0o755 });
  const pw = 'A'.repeat(24);
  const r = spawnSync('bash', [path.join(ROOT, script)], {
    env: { PATH: `${bin}:/usr/bin:/bin`, STATE: state, VERSION: version, RPK_USER: 'qs-admin', RPK_PASS: pw,
      QS_KAFKA_WORKER_PASSWORD: pw, QS_KAFKA_INGEST_PASSWORD: pw, QS_KAFKA_FILEBEAT_PASSWORD: pw, ...extra },
    encoding: 'utf8', timeout: 60000,
  });
  const calls = fs.existsSync(path.join(state, 'calls')) ? fs.readFileSync(path.join(state, 'calls'), 'utf8') : '';
  const vals = Object.fromEntries(fs.readdirSync(state).filter((f) => f.startsWith('cfg.')).map((f) => [f.slice(4), fs.readFileSync(path.join(state, f), 'utf8')]));
  const cfg = (k) => (k in vals ? vals[k] : null);
  fs.rmSync(dir, { recursive: true, force: true });
  return { ...r, calls, cfg };
}

for (const script of SCRIPTS) {
  test(`${script}: the two copies are identical`, () => {
    assert.equal(fs.readFileSync(path.join(ROOT, SCRIPTS[0]), 'utf8'), fs.readFileSync(path.join(ROOT, script), 'utf8'));
  });

  test(`${script}: old broker (23.2): rpk acl names, no new-only property touched, metrics reporter off`, () => {
    const r = run(script, 'old');
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.match(r.calls, /rpk acl user create qs-worker/);
    assert.match(r.calls, /rpk acl create --allow-principal User:qs-ingest/);
    assert.doesNotMatch(r.calls, /rpk security (user|acl) (create|update|list)/);
    assert.equal(r.cfg('core_balancing_continuous'), null, 'a property this version does not have is never set');
    assert.equal(r.cfg('partition_autobalancing_mode'), null, 'node_add already is the default: no write');
    assert.equal(r.cfg('enable_metrics_reporter'), 'false');
    assert.equal(r.cfg('enable_sasl'), 'true');
    assert.equal(r.cfg('admin_api_require_auth'), 'true');
  });

  test(`${script}: new broker (26.2): rpk security names, Enterprise defaults switched off, reporter off`, () => {
    const r = run(script, 'new');
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.match(r.calls, /rpk security user create qs-worker/);
    assert.match(r.calls, /rpk security acl create --allow-principal User:qs-ingest/);
    assert.doesNotMatch(r.calls, /rpk acl (user )?(create|update|list)/);
    assert.equal(r.cfg('partition_autobalancing_mode'), 'node_add');
    assert.equal(r.cfg('core_balancing_continuous'), 'false');
    assert.equal(r.cfg('enable_metrics_reporter'), 'false');
    assert.equal(r.cfg('kafka_enable_authorization'), null, 'left unset: enable_sasl turns authorisation on');
    assert.equal(r.cfg('enable_sasl'), 'true');
  });

  test(`${script}: QS_KAFKA_TOPIC_SHAPE creates topics that do not exist with the given partitions and replicas`, () => {
    const r = run(script, 'new', { QS_KAFKA_TOPIC_SHAPE: 'raw-db-logs=6:3,filebeat-db-logs=2' });
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.match(r.calls, /rpk topic create raw-db-logs -p 6 -r 3/);
    assert.match(r.calls, /rpk topic create filebeat-db-logs -p 2 -r -1/);
    const bad = run(script, 'new', { QS_KAFKA_TOPIC_SHAPE: 'raw-db-logs=six' });
    assert.notEqual(bad.status, 0);
    assert.match(bad.stderr, /not partitions\[:replicas\]/);
  });

  test(`${script}: without a shape the topics are created with the cluster default (unchanged behaviour)`, () => {
    const r = run(script, 'old');
    assert.match(r.calls, /rpk topic create raw-db-logs\n/);
    assert.match(r.calls, /rpk topic create filebeat-db-logs\n/);
  });
}
