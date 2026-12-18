// keepalived image tag: its check script changed in 2.0.141 (VIP follows application health), and the image has a fixed tag that a node
// never re-fetches, so the tag was bumped to :3. Every place that defines or references the tag must agree, and none may still say :2.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';

const read = (p) => fs.readFileSync(path.join(REPO, p), 'utf8');
const SITES = {
  'install.sh': /^VIP_IMAGE="([^"]+)"/m,
  'cmd/control-plane/internal/setup/vip.go': /keepalivedImage\s*=\s*"([^"]+)"/,
  'cmd/control-plane/internal/api/cluster_init_ee.go': /"keepalived":\s*"(?:docker\.io\/)?([^"]+)"/,
  'deploy/aws/packer/scripts/02-images.sh': /docker build -t (qubesight\/keepalived:\S+)/,
};

// The cluster files (the Enterprise cluster code, the AWS image build, the release tooling) are not part of the Community source tree.
const NEEDS = ['cmd/control-plane/internal/api/cluster_init_ee.go', 'deploy/aws/packer/scripts/02-images.sh', 'scripts/release/make-offline-bundle.sh'];
describe('keepalived image tag', { skip: MISSING(...NEEDS) }, () => {
  it('every definition site carries the same tag, :3', () => {
    const tags = Object.fromEntries(Object.entries(SITES).map(([f, re]) => [f, (read(f).match(re) || [])[1]]));
    for (const [f, t] of Object.entries(tags)) assert.equal(t, 'qubesight/keepalived:3', `${f}: ${t}`);
  });
  it('the AWS image bundle list and the offline docs reference :3 only', () => {
    for (const f of ['deploy/aws/packer/scripts/02-images.sh', 'docs/OFFLINE_SETUP.md', 'THIRD_PARTY_NOTICES.md']) {
      assert.doesNotMatch(read(f), /qubesight\/keepalived:2\b/, f);
      assert.match(read(f), /qubesight\/keepalived:3\b/, f);
    }
  });
  it('the offline bundle script takes the tag from install.sh (no own copy)', () => {
    assert.match(read('scripts/release/make-offline-bundle.sh'), /VIP_IMAGE=/);
    assert.doesNotMatch(read('scripts/release/make-offline-bundle.sh'), /keepalived:\d/);
  });
});
