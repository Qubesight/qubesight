#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// The third-party licences page shows the same texts as the repository: the committed copy in src/legal/ must equal
// THIRD_PARTY_NOTICES.md and deploy/minio/SOURCE-OFFER.txt, the build refreshes it, and the page is public (no session read).
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const monorepo = require('./lib/monorepo.cjs');

const ui = path.resolve(__dirname, '..');
const read = (f) => fs.readFileSync(path.join(ui, f), 'utf8');
const pkg = JSON.parse(read('package.json'));
assert.match(pkg.scripts.prebuild || '', /sync-legal\.cjs/, 'npm prebuild refreshes the legal copy');
if (monorepo.available) {
  const r = spawnSync(process.execPath, [path.join(__dirname, 'sync-legal.cjs'), '--check'], { encoding: 'utf8' });
  assert.equal(r.status, 0, r.stdout + r.stderr);
} else monorepo.skip('legal copy equals the repository sources');
const page = read('src/app/licenses/page.tsx');
assert.match(page, /MINIO_SOURCE_OFFER/, 'the MinIO source offer is on the page');
assert.ok(page.indexOf('licenses-minio-offer') > 0 && page.indexOf('licenses-minio-offer') < page.indexOf('licenses-notices'), 'the source offer comes before the notices');
assert.ok(!/dangerouslySetInnerHTML/.test(page), 'no raw HTML');
assert.match(read('src/lib/publicPaths.ts'), /'\/licenses'/, '/licenses is public');
console.log('PASS legal-texts');
