// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Public-repository guard: fails when Enterprise server code appears in this repository.
//   node scripts/ci/no-enterprise.cjs [root]
// Enterprise code lives only in the private repository. Here, no file may be named *_ee.go or *_ee_test.go, no directory may be
// named `ee`, no Go file may carry a build constraint that needs the `ee` tag, and no file may carry the Enterprise licence id.
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(process.argv[2] || path.join(__dirname, '..', '..'));
const SKIP = new Set(['.git', 'node_modules', '.next']);
const EE_TAG = /^\s*\/\/go:build\b(.*)$/m;
const EE_ID = 'LicenseRef-QubeSight-Enterprise';
const bad = [];

function needsEE(expr) {
  // true when the expression can only be satisfied with the ee tag set: `ee`, `ee && x`; a negation (`!ee`) is the Community stub.
  const e = expr.replace(/\s+/g, '');
  if (/(^|[(&|])!ee($|[)&|])/.test(e) && !/(^|[(&])ee($|[)&])/.test(e)) return false;
  return /(^|[(&|])ee($|[)&|])/.test(e) && !/\|\|/.test(e);
}

function walk(dir) {
  for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
    if (SKIP.has(ent.name)) continue;
    const full = path.join(dir, ent.name);
    const rel = path.relative(ROOT, full).split(path.sep).join('/');
    if (ent.isDirectory()) {
      if (ent.name === 'ee') bad.push(`${rel}/: directory named ee`);
      walk(full);
    } else if (ent.isFile()) {
      if (/_ee(_test)?\.go$/.test(ent.name)) bad.push(`${rel}: Enterprise file name`);
      if (ent.name.endsWith('.go')) {
        const head = fs.readFileSync(full, 'utf8').slice(0, 2048);
        const m = EE_TAG.exec(head);
        if (m && needsEE(m[1])) bad.push(`${rel}: build constraint needs the ee tag`);
      }
      if (/\.(go|ts|tsx|cjs|mjs|js|sh|md)$/.test(ent.name) && rel !== 'scripts/ci/no-enterprise.cjs' && rel !== 'scripts/oss/license-header.cjs') {
        if (fs.readFileSync(full, 'utf8').slice(0, 1024).includes(EE_ID)) bad.push(`${rel}: Enterprise licence header`);
      }
    }
  }
}

walk(ROOT);
if (bad.length) {
  console.error(`FAIL: ${bad.length} Enterprise marker(s) in the public tree:\n  ${bad.join('\n  ')}`);
  process.exit(1);
}
console.log('OK: no Enterprise code markers in this tree');
