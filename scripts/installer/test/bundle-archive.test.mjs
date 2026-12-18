// The customer archive written by make-offline-bundle.sh must be normalised like the publisher expects (publish-install.sh verify):
// every member root:root (uid/gid 0), no extended attributes, no pax headers. 2.0.140 shipped an archive owned by the build user and had to be
// re-archived by hand with qs_ship_tar. This test runs the real archive step of the bundle script (extracted from it) on a tree that is
// owned by the current user and carries an extended attribute.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe as describeAll, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const SKIP = MISSING('scripts/release/make-offline-bundle.sh', 'scripts/release/ship-filter.sh');
const describe = (name, fn) => describeAll(name, { skip: SKIP }, fn);

const script = () => fs.readFileSync(path.join(REPO, 'scripts/release/make-offline-bundle.sh'), 'utf8');

// Prints one JSON line per member: name, uid, gid, uname, gname, pax header keys (Python reads the gzip tar like a customer's GNU/BSD tar would).
const INSPECT = `
import json, sys, tarfile
with tarfile.open(sys.argv[1], 'r:gz') as t:
    for m in t:
        print(json.dumps({'name': m.name, 'uid': m.uid, 'gid': m.gid, 'uname': m.uname, 'gname': m.gname, 'pax': sorted(m.pax_headers.keys())}))
`;

describe('offline bundle archive (make-offline-bundle.sh)', () => {
  it('the bundle script archives through qs_ship_tar (no plain tar of the tree)', () => {
    const s = script();
    assert.match(s, /qs_ship_tar "\$out" "\$name" \| gzip/);
    assert.ok(!/tar -cf - "\$name"/.test(s), 'plain `tar -cf - "$name"` writes the build user as owner and (on macOS) xattrs');
  });

  it('the archive step produces root:root members without xattrs or pax headers, even from a tree owned by another user with an xattr', () => {
    const s = script();
    const start = s.indexOf('if [ "$make_tar" = 1 ]; then');
    assert.ok(start > 0, 'archive step not found in make-offline-bundle.sh');
    const end = s.indexOf('\nfi', start);
    const block = s.slice(start, end + 3);

    const work = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-bundle-tar-'));
    try {
      const name = 'qubesight-9.9.9-offline';
      const dir = path.join(work, name);
      fs.mkdirSync(path.join(dir, 'images'), { recursive: true });
      fs.writeFileSync(path.join(dir, 'install.sh'), '#!/bin/sh\n', { mode: 0o755 });
      fs.writeFileSync(path.join(dir, 'images', 'a.tar.gz'), 'x');
      // Put an extended attribute on a file when the platform has the tool (macOS xattr; Linux setfattr). Not having one is not a failure.
      let xattrSet = false;
      for (const cmd of [['xattr', '-w', 'com.apple.provenance', '1', path.join(dir, 'install.sh')], ['setfattr', '-n', 'user.qs', '-v', '1', path.join(dir, 'install.sh')]]) {
        const r = spawnSync(cmd[0], cmd.slice(1), { encoding: 'utf8' });
        if (r.status === 0) { xattrSet = true; break; }
      }
      const r = spawnSync('bash', ['-c', `set -euo pipefail
        . scripts/release/ship-filter.sh
        log() { :; }
        sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
        make_tar=1; out="${work}"; name="${name}"
        ${block}`], { cwd: REPO, encoding: 'utf8' });
      assert.equal(r.status, 0, r.stderr);
      const tgz = path.join(work, `${name}.tar.gz`);
      assert.ok(fs.existsSync(tgz) && fs.existsSync(`${tgz}.sha256`));

      const members = spawnSync('python3', ['-I', '-c', INSPECT, tgz], { encoding: 'utf8' });
      assert.equal(members.status, 0, members.stderr);
      const rows = members.stdout.trim().split('\n').map((l) => JSON.parse(l));
      assert.ok(rows.length >= 4, `expected the tree members, got ${rows.length}`);
      for (const m of rows) {
        assert.equal(m.uid, 0, `${m.name}: uid ${m.uid}`);
        assert.equal(m.gid, 0, `${m.name}: gid ${m.gid}`);
        assert.equal(m.uname, 'root', `${m.name}: uname ${m.uname}`);
        assert.equal(m.gname, 'root', `${m.name}: gname ${m.gname}`);
        assert.deepEqual(m.pax, [], `${m.name}: pax headers ${m.pax.join(',')}`);
      }
      // Raw bytes: no extended-header keyword of any kind (LIBARCHIVE.xattr.*, SCHILY.xattr.*, com.apple.*) anywhere in the decompressed tar.
      const raw = spawnSync('bash', ['-c', `gzip -dc "${tgz}"`], { encoding: 'buffer', maxBuffer: 64 << 20 }).stdout.toString('latin1');
      for (const bad of ['LIBARCHIVE.xattr', 'SCHILY.xattr', 'com.apple.', 'comment=', 'mtime=']) {
        assert.ok(!raw.includes(bad), `archive contains "${bad}" (xattr / pax header)`);
      }
      void xattrSet;
      // The sum file matches the archive.
      const want = spawnSync('shasum', ['-a', '256', tgz], { encoding: 'utf8' }).stdout.split(' ')[0];
      assert.equal(fs.readFileSync(`${tgz}.sha256`, 'utf8').split(' ')[0], want);
    } finally {
      fs.rmSync(work, { recursive: true, force: true });
    }
  });
});
