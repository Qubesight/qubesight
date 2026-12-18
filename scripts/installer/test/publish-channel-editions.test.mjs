// publish-channel.sh: since 2.0.140 Community installs update from the channel, so a release must be offered to everybody by default.
// The script must refuse an "enterprise only" release unless it is explicit, and must not accept junk. (Argument checks run before any build.)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { MISSING } from './helpers.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');
const run = (...args) => spawnSync('bash', [path.join(root, 'scripts/release/publish-channel.sh'), 'add', '0.0.1', ...args], { cwd: root, encoding: 'utf8' });

const SKIP = MISSING('scripts/release/publish-channel.sh'); // release tooling is private-tree only
test('--editions enterprise alone is refused (it would hide the release from Community)', { skip: SKIP }, () => {
  const r = run('--editions', 'enterprise');
  assert.notEqual(r.status, 0);
  assert.match(r.stderr, /--enterprise-only/);
});

test('--editions community and junk values are refused', { skip: SKIP }, () => {
  assert.match(run('--editions', 'community').stderr, /ERROR/);
  assert.match(run('--editions', 'bogus').stderr, /ERROR/);
});

test('the explicit enterprise-only form and the default pass the argument check', { skip: SKIP }, () => {
  // They go on to the build step; with no patch file the run stops there, NOT at the editions check.
  for (const a of [['--editions', 'enterprise', '--enterprise-only'], ['--editions', 'community,enterprise'], []]) {
    const r = run(...a);
    assert.doesNotMatch(r.stderr, /--editions/, a.join(' '));
  }
});
