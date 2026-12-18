// 2.0.140 clean-install round: make-offline-bundle.sh read the cluster image constants from cmd/control-plane/internal/api/cluster_init.go,
// which the OSS split had renamed to cluster_init_ee.go: the bundle build died on its first step. Every const_of source must exist and yield a value.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';
import { REPO } from './helpers.mjs';

const script = path.join(REPO, 'scripts', 'release', 'make-offline-bundle.sh');
const skip = !fs.existsSync(script) && 'release tooling is private (not in the public export)';

test('make-offline-bundle.sh: every const_of NAME FILE finds its constant in the source tree', { skip }, () => {
  const text = fs.readFileSync(script, 'utf8');
  const calls = [...text.matchAll(/const_of\s+([A-Za-z]+)\s+(\S+?)\)"/g)];
  assert.ok(calls.length >= 3, 'expected the keeper/patroni/etcd lookups');
  for (const [, name, file] of calls) {
    const p = path.join(REPO, file);
    assert.ok(fs.existsSync(p), `${file} (source of ${name}) does not exist`);
    const m = fs.readFileSync(p, 'utf8').match(new RegExp(`${name} *= *"([^"]+)"`));
    assert.ok(m && m[1], `${name} not found in ${file}`);
  }
});
