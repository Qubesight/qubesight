// scripts/lab/hot-deploy.sh: the SNMP receiver companion follows the worker build (running one only); the assistant is never restarted by a control-plane hot-deploy.
// The script is sourced (QS_HOT_SOURCE_ONLY) with a fake ssh that logs the remote commands and answers `ps` from FAKE_PS.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const script = path.join(REPO, 'scripts/lab/hot-deploy.sh');

function run(snippet, ps, env = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'hot-'));
  const log = path.join(dir, 'ssh.log');
  fs.writeFileSync(path.join(dir, 'ssh'), `#!/bin/bash
echo "$*" >> "${log}"
case "$*" in
  *"ps --format"*) pat="$(echo "$*" | sed -E "s/.*grep -E '([^']*)'.*/\\1/")"; printf '%b' "$FAKE_PS" | grep -E "$pat" ;;
esac
exit 0
`, { mode: 0o755 });
  const r = spawnSync('bash', ['-c', `export QS_HOT_SOURCE_ONLY=1; source "${script}"; ${snippet}`], {
    env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, FAKE_PS: ps, ...env }, encoding: 'utf8',
  });
  const lines = fs.existsSync(log) ? fs.readFileSync(log, 'utf8').split('\n').filter(Boolean) : [];
  fs.rmSync(dir, { recursive: true, force: true });
  return { ...r, lines };
}

describe('hot-deploy.sh companions', { skip: MISSING('scripts/lab/hot-deploy.sh') }, () => {
  it('syntax ok and sourcing does not run a deploy', () => {
    assert.equal(spawnSync('bash', ['-n', script]).status, 0);
    const r = run('echo sourced', '');
    assert.equal(r.stdout.trim(), 'sourced');
    assert.equal(r.lines.length, 0);
  });

  it('control-plane: the assistant is never touched (it runs llama-server, not the control-plane binary)', () => {
    for (const rt of ['docker', 'podman']) {
      const r = run(`deploy_companions control-plane 192.0.2.1 ${rt}`, 'qubesight-assistant-1\nqubesight-control-plane-1\n');
      assert.equal(r.status, 0, r.stderr);
      assert.ok(!r.lines.some((l) => /\bcp \/root|restart|assistant/.test(l)), r.lines.join('\n'));
    }
    assert.ok(!/assistant/.test(fs.readFileSync(script, 'utf8').split('\n').filter((l) => /^(companions_of|cpattern|cinner)\b|^\s+control-plane\)/.test(l)).join('\n')));
  });

  it('worker alone: no companion work; in the all flow the SNMP receiver gets the worker binary', () => {
    const ps = 'qubesight-worker-1\nqubesight-snmp-trap-1\n';
    const plain = run('deploy_companions worker 192.0.2.1 docker', ps);
    assert.ok(!plain.lines.some((l) => /\bcp \/root|restart/.test(l)), plain.lines.join('\n'));
    const all = run('deploy_companions worker 192.0.2.1 docker', ps, { HOT_WORKER_COMPANIONS: '1' });
    assert.ok(all.lines.some((l) => l.includes('docker cp /root/qs-hot-worker qubesight-snmp-trap-1:/usr/local/bin/qubesight-worker') && l.includes('docker restart qubesight-snmp-trap-1')), all.lines.join('\n'));
  });
});
