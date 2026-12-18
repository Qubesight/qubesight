#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Runs every static test (scripts/*.test.cjs) one after another and prints a summary.
// These tests need no backend and no browser. Browser smoke scripts (*-smoke.cjs) are not run here: they need a
// running UI and API (see README.md, "Tests").
// Usage: node scripts/run-tests.cjs [filter]   (filter: substring of the file name)
'use strict';
const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');

const filter = process.argv[2] || '';
const files = fs.readdirSync(__dirname).filter((f) => f.endsWith('.test.cjs') && f.includes(filter)).sort();
const failed = [];
for (const f of files) {
  const r = spawnSync(process.execPath, [path.join(__dirname, f)], { cwd: path.resolve(__dirname, '..'), encoding: 'utf8' });
  if (r.status === 0) {
    console.log(`ok   ${f}`);
  } else {
    failed.push(f);
    console.log(`FAIL ${f}`);
    console.log(`${r.stdout || ''}${r.stderr || ''}`.split('\n').filter((l) => /FAIL|Error|assert/i.test(l)).slice(0, 8).map((l) => `     ${l}`).join('\n'));
  }
}
console.log(`\n${files.length - failed.length}/${files.length} test files passed`);
process.exit(failed.length ? 1 : 0);
