// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Some UI tests are contract tests: they compare the UI with the server sources (Go code, OpenAPI files,
// CI workflow) that sit next to ui/ in the QubeSight monorepo. In a standalone UI checkout those files do
// not exist, so these checks are skipped with a visible "SKIP" line instead of failing. Inside the
// monorepo they always run, and a missing individual file still fails the test (a rename is caught).
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..', '..');
const available = fs.existsSync(path.join(ROOT, 'cmd', 'control-plane'));
// The Enterprise sources (cmd/control-plane/ee and *_ee.go) exist only in the private tree; the Community export has none of them.
const eeAvailable = available && fs.existsSync(path.join(ROOT, 'cmd', 'control-plane', 'ee'));

/** Absolute path of a monorepo file given relative to the repository root (e.g. "cmd/control-plane/..."). */
function repoPath(rel) {
  return path.join(ROOT, rel);
}

function readRepo(rel) {
  return fs.readFileSync(repoPath(rel), 'utf8');
}

/** Prints the skip line for a single check. */
function skip(name) {
  console.log(`SKIP ${name} (server sources not present: standalone UI checkout)`);
}

/** Returns the given test runner inside the monorepo, otherwise a runner that only prints the skip line. */
function gate(test) {
  return available ? test : (name) => skip(name);
}

const SKIPPED = Symbol('skipped');

/** For table-driven tests: returns the check inside the monorepo, otherwise a check that returns SKIPPED. */
function serverCheck(fn) {
  return available ? fn : () => SKIPPED;
}

/** Like serverCheck, for checks that read Enterprise sources: skipped in the Community export too. */
function eeServerCheck(fn) {
  return eeAvailable ? fn : () => SKIPPED;
}

/** Call at the top of a test file that only makes sense inside the monorepo; returns true when it must stop. */
function skipFileIfStandalone(file) {
  if (available) return false;
  skip(path.basename(file));
  return true;
}

/** Call at the top of a test file that reads Enterprise sources; returns true when it must stop. */
function skipFileIfCommunity(file) {
  if (eeAvailable) return false;
  console.log(`SKIP ${path.basename(file)} (Enterprise sources not present: Community export)`);
  return true;
}

module.exports = { ROOT, available, eeAvailable, repoPath, readRepo, skip, gate, serverCheck, eeServerCheck, SKIPPED, skipFileIfStandalone, skipFileIfCommunity };
