// --resize-clickhouse: the peer liveness probe must require a real answer, also on https (a frozen peer accepts the TCP connection and nothing more).
// The probe script (CH_PEER_PROBE in install.sh) is extracted and run locally with bash against fake peers.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { describe, it } from 'node:test';
import { REPO } from './helpers.mjs';

const src = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
const probe = /^CH_PEER_PROBE='([^']*)'$/m.exec(src)?.[1];

function run(host, port, scheme) {
  return new Promise((resolve) => {
    const p = spawn('bash', ['-c', probe, host, String(port), scheme], { stdio: 'ignore', timeout: 6000 }); // in the container the probe is wrapped in timeout(1); here spawn's timeout kills it
    p.on('close', (code) => resolve(code ?? 124));
  });
}
const listen = (srv) => new Promise((r) => srv.listen(0, '127.0.0.1', () => r(srv.address().port)));

describe('install.sh CH_PEER_PROBE', () => {
  it('is defined and ch_peer_alive uses it', () => {
    assert.ok(probe, 'CH_PEER_PROBE not found');
    assert.match(src, /bash -c "\$CH_PEER_PROBE"/);
  });

  it('a frozen peer (accepts the connection, never answers) is NOT alive on https', async () => {
    const socks = [];
    const srv = net.createServer((s) => socks.push(s));
    const port = await listen(srv);
    try { assert.notEqual(await run('127.0.0.1', port, 'https'), 0); }
    finally { socks.forEach((s) => s.destroy()); srv.close(); }
  });

  it('a frozen peer is NOT alive on http either', async () => {
    const socks = [];
    const srv = net.createServer((s) => socks.push(s));
    const port = await listen(srv);
    try { assert.notEqual(await run('127.0.0.1', port, 'http'), 0); }
    finally { socks.forEach((s) => s.destroy()); srv.close(); }
  });

  it('an answering http peer is alive; a closed port is not', async () => {
    const srv = http.createServer((q, s) => { s.end('Ok.\n'); });
    const port = await listen(srv);
    try { assert.equal(await run('127.0.0.1', port, 'http'), 0); }
    finally { srv.close(); }
    assert.notEqual(await run('127.0.0.1', port, 'http'), 0);
  });
});
