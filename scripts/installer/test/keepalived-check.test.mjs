// The keepalived image's health check (deploy/cluster/keepalived/entrypoint.sh, docs/plans/VIP_HEALTH_TRACKING.md):
// the entrypoint generates qs_check.sh, which is then run against stubs (fake nc / wget / timeout in PATH).
// Every call of the script is one keepalived cycle; its exit code is what keepalived sees (1 = step down).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const primary = path.join(REPO, 'deploy/cluster/keepalived/entrypoint.sh');
const copy = path.join(REPO, 'cmd/control-plane/internal/setup/stack/deploy/keepalived/entrypoint.sh');
// The image recipe (deploy/cluster) is not part of the Community source tree; its copy embedded in the setup binary is, and the two are identical in the private tree
// (the first test), so the checks below run against the copy there.
const entrypoint = fs.existsSync(primary) ? primary : copy;

const STUBS = {
  // tcp_<host>_<port> exists -> the port accepts
  nc: `#!/bin/sh
echo "nc $*" >> "$STUB/calls.log"
while [ $# -gt 0 ]; do case "$1" in -z) ;; -w) shift;; *) h="$1"; p="$2"; shift;; esac; shift; done
[ -e "$STUB/tcp_\${h}_\${p}" ]
`,
  // timeout SECS CMD...: logs, then just runs the command (the real one is not on every host)
  timeout: `#!/bin/sh
echo "timeout $*" >> "$STUB/calls.log"
shift
exec "$@"
`,
  // mode files: https_<host> / http_<host> = ok | 503 | 404 | refuse | usage (default refuse)
  wget: `#!/bin/sh
echo "wget $*" >> "$STUB/calls.log"
for a in "$@"; do url="$a"; done
scheme="\${url%%://*}"; rest="\${url#*://}"; hostport="\${rest%%/*}"; host="$(echo "$hostport" | sed -e 's/:[0-9]*$//' -e 's/^\\[//' -e 's/\\]$//')"
mode=refuse; [ -r "$STUB/\${scheme}_\${host}" ] && mode="$(cat "$STUB/\${scheme}_\${host}")"
case "$mode" in
  ok) exit 0;;
  503) echo "wget: server returned error: HTTP/1.1 503 Service Unavailable" >&2; exit 1;;
  404) echo "wget: server returned error: HTTP/1.1 404 Not Found" >&2; exit 1;;
  usage) echo "BusyBox v1.37.0 multi-call binary. Usage: wget [-cqS] URL" >&2; exit 1;;
  *) echo "wget: can't connect to remote host ($host): Connection refused" >&2; exit 1;;
esac
`,
  ip: '#!/bin/sh\nexit 0\n',
  keepalived: '#!/bin/sh\nexit 0\n',
};

function node(env = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kacheck-'));
  const stub = path.join(dir, 'stub');
  fs.mkdirSync(stub);
  for (const [name, body] of Object.entries(STUBS)) fs.writeFileSync(path.join(stub, name), body, { mode: 0o755 });
  const ka = path.join(dir, 'ka');
  fs.writeFileSync(path.join(dir, 'vrrp.pass'), 'secretpw');
  const state = path.join(dir, 'state');
  const genEnv = {
    PATH: `${stub}:${process.env.PATH}`, STUB: stub, QS_KEEPALIVED_DIR: ka, QS_VRRP_PASS_FILE: path.join(dir, 'vrrp.pass'),
    QS_VIP: '192.0.2.200/24', QS_IFACE: 'eth0', QS_SELF_IP: '192.0.2.10', QS_PEERS: '192.0.2.11', QS_PRIORITY: '150',
    QS_CHECK_PORT: '5140', QS_GUI_PORT: '3000', QS_STATE_FILE: state, ...env,
  };
  for (const k of Object.keys(genEnv)) if (genEnv[k] === undefined) delete genEnv[k];
  const r = spawnSync('sh', [entrypoint], { env: genEnv, encoding: 'utf8' });
  assert.equal(r.status, 0, `entrypoint failed: ${r.stderr}`);
  const n = {
    dir, stub, state, script: path.join(ka, 'qs_check.sh'), conf: path.join(ka, 'keepalived.conf'),
    set(name, value) { fs.writeFileSync(path.join(stub, name), value ?? ''); },
    unset(name) { fs.rmSync(path.join(stub, name), { force: true }); },
    up(host, port) { this.set(`tcp_${host}_${port}`); },
    down(host, port) { this.unset(`tcp_${host}_${port}`); },
    http(host, mode, scheme = 'https') { this.set(`${scheme}_${host}`, mode); },
    calls() { try { return fs.readFileSync(path.join(stub, 'calls.log'), 'utf8'); } catch { return ''; } },
    clearCalls() { fs.rmSync(path.join(stub, 'calls.log'), { force: true }); },
    cycle() {
      const r = spawnSync('sh', [this.script], { env: { QS_CHECK_PATH: `${stub}:/usr/bin:/bin`, STUB: stub }, encoding: 'utf8' });
      return r.status;
    },
    cycles(k) { return Array.from({ length: k }, () => this.cycle()); },
  };
  // a healthy node: ingest up here, both nodes' gateways listen and are ready, the peer's ingest up
  n.up('127.0.0.1', 5140); n.up('192.0.2.11', 5140);
  n.up('192.0.2.10', 3000); n.up('192.0.2.11', 3000);
  n.http('192.0.2.10', 'ok'); n.http('192.0.2.11', 'ok');
  return n;
}

describe('qs_check.sh (keepalived image)', () => {
  it('both copies of the entrypoint are identical', { skip: MISSING('deploy/cluster/keepalived/entrypoint.sh') }, () => {
    assert.equal(fs.readFileSync(primary, 'utf8'), fs.readFileSync(copy, 'utf8'));
  });

  it('healthy node: exit 0, no state needed', () => {
    const n = node();
    assert.deepEqual(n.cycles(3), [0, 0, 0]);
  });

  it('ingest down: exit 1 at once, without any HTTP probe', () => {
    const n = node();
    n.down('127.0.0.1', 5140);
    assert.equal(n.cycle(), 1);
    assert.ok(!n.calls().includes('wget'), 'no HTTP probe when the ingest port is closed');
  });

  it('no QS_GUI_PORT (old compose file): only the ingest check, exit 0, no HTTP probe', () => {
    const n = node({ QS_GUI_PORT: undefined });
    n.http('192.0.2.10', '503');
    assert.equal(n.cycle(), 0);
    assert.ok(!n.calls().includes('wget'));
  });

  it('application down + fit peer: exit 0 for FALL-1 cycles, then 1 (default FALL 6)', () => {
    const n = node();
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(8), [0, 0, 0, 0, 0, 1, 1, 1]);
  });

  it('QS_APP_FALL is honoured', () => {
    const n = node({ QS_APP_FALL: '3' });
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(4), [0, 0, 1, 1]);
  });

  it('a single good probe resets the consecutive-failure count', () => {
    const n = node({ QS_APP_FALL: '3' });
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(2), [0, 0]);
    n.http('192.0.2.10', 'ok');
    assert.equal(n.cycle(), 0);
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(3), [0, 0, 1], 'the count starts again from zero');
  });

  it('application down + NO fit peer: stays 0 for ever; steps down as soon as a peer becomes fit', () => {
    const n = node({ QS_APP_FALL: '2' });
    n.http('192.0.2.10', '503');
    n.down('192.0.2.11', 5140); // peer cannot receive logs
    assert.deepEqual(n.cycles(5), [0, 0, 0, 0, 0]);
    n.up('192.0.2.11', 5140);
    n.http('192.0.2.11', '503'); // peer: port open but control plane not ready
    assert.deepEqual(n.cycles(2), [0, 0], 'a peer that only listens is NOT fit');
    n.http('192.0.2.11', 'ok');
    assert.equal(n.cycle(), 1, 'a fit peer exists now: step down');
  });

  it('both nodes unfit: nobody steps down (no flapping)', () => {
    const n = node({ QS_APP_FALL: '2' });
    n.http('192.0.2.10', '503');
    n.http('192.0.2.11', '503');
    assert.deepEqual(n.cycles(6), [0, 0, 0, 0, 0, 0]);
  });

  it('after a step-down the node is fit again only after RISE good probes (default 3)', () => {
    const n = node({ QS_APP_FALL: '2' });
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(3), [0, 1, 1]);
    n.http('192.0.2.10', 'ok');
    assert.deepEqual(n.cycles(4), [1, 1, 0, 0], 'two good probes are not enough, the third releases it');
  });

  it('a bad probe during recovery restarts the rise count', () => {
    const n = node({ QS_APP_FALL: '1', QS_APP_RISE: '3' });
    n.http('192.0.2.10', '503');
    assert.equal(n.cycle(), 1);
    n.http('192.0.2.10', 'ok');
    assert.deepEqual(n.cycles(2), [1, 1]);
    n.http('192.0.2.10', '503');
    assert.equal(n.cycle(), 1);
    n.http('192.0.2.10', 'ok');
    assert.deepEqual(n.cycles(3), [1, 1, 0]);
  });

  it('while recovering, the node does not hold the address back if no peer is fit', () => {
    const n = node({ QS_APP_FALL: '1', QS_APP_RISE: '3' });
    n.http('192.0.2.10', '503');
    assert.equal(n.cycle(), 1);
    n.http('192.0.2.10', 'ok');
    n.down('192.0.2.11', 5140);
    assert.equal(n.cycle(), 0, 'the only receiver is not abandoned');
  });

  it('a missing, corrupt or out-of-range state file is "no history", never a crash', () => {
    const n = node({ QS_APP_FALL: '2' });
    n.http('192.0.2.10', '503');
    for (const bad of ['garbage', '1 2', '-1 x 3', '99999999 1 1', '1 1 7', '\u0000\u0001', '']) {
      fs.writeFileSync(n.state, bad);
      assert.equal(n.cycle(), 0, `state ${JSON.stringify(bad)} must count as a fresh start (first failure -> still 0)`);
      assert.match(fs.readFileSync(n.state, 'utf8'), /^[0-9]+ [0-9]+ [01]\n$/, 'the file is rewritten in the sane format');
    }
    fs.rmSync(n.state, { force: true });
    assert.equal(n.cycle(), 0);
    assert.ok(fs.existsSync(n.state));
  });

  it('an unwritable state location never produces a false step-down', () => {
    const n = node({ QS_APP_FALL: '2', QS_STATE_FILE: '/nonexistent-dir/qs.state' });
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(5), [0, 0, 0, 0, 0]);
  });

  it('the state file is removed when the container starts (counters reset on restart)', () => {
    const n = node({ QS_APP_FALL: '1' });
    n.http('192.0.2.10', '503');
    assert.equal(n.cycle(), 1);
    assert.ok(fs.existsSync(n.state));
    const r = spawnSync('sh', [entrypoint], {
      env: { PATH: `${n.stub}:${process.env.PATH}`, STUB: n.stub, QS_KEEPALIVED_DIR: path.join(n.dir, 'ka'), QS_VRRP_PASS_FILE: path.join(n.dir, 'vrrp.pass'),
        QS_VIP: '192.0.2.200/24', QS_IFACE: 'eth0', QS_SELF_IP: '192.0.2.10', QS_PEERS: '192.0.2.11', QS_PRIORITY: '150', QS_CHECK_PORT: '5140', QS_GUI_PORT: '3000', QS_STATE_FILE: n.state, QS_APP_FALL: '1' },
      encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    assert.ok(!fs.existsSync(n.state));
  });

  it('probe timeouts: every probe is hard-limited (nc -w, wget -T, timeout), QS_APP_TIMEOUT is honoured and bounded', () => {
    let n = node();
    n.http('192.0.2.10', '503');
    n.cycle();
    let c = n.calls();
    assert.match(c, /nc -z -w 2 127\.0\.0\.1 5140/);
    assert.match(c, /timeout 2 wget -q -T 2 -O \/dev\/null --no-check-certificate https:\/\/192\.0\.2\.10:3000\/_qs\/ready/);
    n = node({ QS_APP_TIMEOUT: '1' });
    n.cycle();
    assert.match(n.calls(), /timeout 1 wget -q -T 1 /);
    for (const bad of ['0', '9', 'x', '-1']) {
      n = node({ QS_APP_TIMEOUT: bad });
      n.cycle();
      assert.match(n.calls(), /timeout 2 wget -q -T 2 /, `QS_APP_TIMEOUT=${bad} falls back to 2`);
    }
  });

  it('TLS first; plain HTTP only when TLS gave no answer at all', () => {
    const n = node({ QS_APP_FALL: '1' });
    n.http('192.0.2.10', 'refuse', 'https');
    n.http('192.0.2.10', 'ok', 'http');
    assert.equal(n.cycle(), 0, 'TLS off (plain HTTP gateway): ready over http');
    n.http('192.0.2.10', '503', 'https');
    n.clearCalls();
    assert.equal(n.cycle(), 1);
    assert.ok(!/wget .*http:\/\//.test(n.calls().replace(/https:\/\//g, '')), 'a TLS 503 is final: no plain-HTTP retry');
  });

  it('an old gateway without /_qs/ready (404) or an unusable wget falls back to the legacy TCP check', () => {
    for (const mode of ['404', 'usage']) {
      const n = node({ QS_APP_FALL: '1' });
      n.http('192.0.2.10', mode);
      n.up('192.0.2.10', 3000);
      assert.equal(n.cycle(), 0, `${mode}: GUI port open -> fit`);
      n.down('192.0.2.10', 3000);
      assert.equal(n.cycle(), 1, `${mode}: GUI port closed -> unfit (legacy behaviour), fit peer exists`);
    }
  });

  it('gateway port closed (nothing listens): no debounce, exit 1 at once (the pre-2.0.141 timing, keepalived fall 2 follows), even with the default FALL 6', () => {
    const n = node();
    n.down('192.0.2.10', 3000);
    n.http('192.0.2.10', 'refuse');
    n.http('192.0.2.10', 'refuse', 'http');
    assert.deepEqual(n.cycles(3), [1, 1, 1]);
  });

  it('a gateway that listens but does not answer in time still gets the FALL debounce (a frozen process is not "closed")', () => {
    const n = node({ QS_APP_FALL: '3' });
    n.http('192.0.2.10', 'refuse'); // wget gave nothing usable, but the port accepts connections
    n.http('192.0.2.10', 'refuse', 'http');
    assert.deepEqual(n.cycles(4), [0, 0, 1, 1]);
  });

  it('a short control plane restart (503 for fewer than FALL cycles) never steps down; a closed port during it is the only fast path', () => {
    const n = node(); // default FALL 6: 5 bad probes = 15 s of "answered, not ready" is survived
    n.http('192.0.2.10', '503');
    assert.deepEqual(n.cycles(5), [0, 0, 0, 0, 0]);
    n.http('192.0.2.10', 'ok');
    assert.deepEqual(n.cycles(3), [0, 0, 0]);
  });

  it('hard-down with NO fit peer: the address stays (the last log receiver is never abandoned)', () => {
    const n = node();
    n.down('192.0.2.10', 3000);
    n.http('192.0.2.10', 'refuse');
    n.http('192.0.2.10', 'refuse', 'http');
    n.http('192.0.2.11', '503');
    assert.deepEqual(n.cycles(3), [0, 0, 0]);
  });

  it('a hard-down node counts as fit again only after RISE good probes (the rise rule is the same as after a slow failure)', () => {
    const n = node({ QS_APP_RISE: '2' });
    n.down('192.0.2.10', 3000);
    n.http('192.0.2.10', 'refuse'); n.http('192.0.2.10', 'refuse', 'http');
    assert.equal(n.cycle(), 1);
    n.up('192.0.2.10', 3000); n.http('192.0.2.10', 'ok');
    assert.deepEqual(n.cycles(3), [1, 0, 0]);
  });

  it('the legacy marker: a gateway that answers 404 leaves QS_STATE_FILE.legacy, a gateway that answers /_qs/ready removes it', () => {
    const n = node();
    const marker = `${n.state}.legacy`;
    n.http('192.0.2.10', '404');
    assert.equal(n.cycle(), 0);
    assert.ok(fs.existsSync(marker), 'the 404 fallback must leave the marker');
    n.http('192.0.2.10', 'ok');
    assert.equal(n.cycle(), 0);
    assert.ok(!fs.existsSync(marker), 'a gateway that serves /_qs/ready removes the marker');
  });

  it('with several peers one fit peer is enough', () => {
    const n = node({ QS_APP_FALL: '1', QS_PEERS: '192.0.2.11,192.0.2.12' });
    n.http('192.0.2.10', '503');
    n.http('192.0.2.11', '503');
    n.up('192.0.2.12', 5140); n.http('192.0.2.12', 'ok');
    assert.equal(n.cycle(), 1);
  });

  it('generated keepalived.conf: only the check script changed (nopreempt, priorities, fall/rise of the script, one track_script)', () => {
    const n = node();
    const conf = fs.readFileSync(n.conf, 'utf8');
    for (const want of ['nopreempt', 'state BACKUP', 'priority 150', 'advert_int 1', 'interval 3', 'fall 2', 'rise 2', 'timeout 10', 'track_script {', 'qs_ingest']) {
      assert.ok(conf.includes(want), `conf lacks ${want}`);
    }
    assert.ok(!/weight/.test(conf), 'no weights');
    assert.ok(!/\bpreempt\b/.test(conf.replace(/nopreempt/g, '')), 'no preempt');
  });

  it('defaults apply when the new variables are absent (old compose file, new image)', () => {
    const n = node();
    const s = fs.readFileSync(n.script, 'utf8');
    assert.match(s, /FALL='6'; RISE='3'; TMO='2'/);
  });

  it('the script has valid sh syntax', () => {
    const n = node();
    assert.equal(spawnSync('sh', ['-n', n.script]).status, 0);
  });
});
