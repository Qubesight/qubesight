#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// 2.0.140 clean install: the cluster screen showed a false "Differs from installed release (2.0.140)" because the running UI reported its edition
// label ("official") as a build and the comparison was a plain string compare. The comparison (continuity/versionCompare.ts) compares like with like:
// a "v" prefix is ignored, a real build stamp (dev-<sha>) still differs (that is the feature), unknown/empty/edition labels never raise a false warning.
'use strict';
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('node:assert/strict');
const test = require('node:test');

const file = path.resolve(__dirname, '../src/components/assurance/continuity/versionCompare.ts');
const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
const m = new Module(file); m.filename = file; m._compile(out, file);
const { runningDiffers, normalizeVersion } = m.exports;

test('official build equal to the installed release: no warning (v prefix on either side ignored)', () => {
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', worker: '2.0.140', ui: '2.0.140' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': 'v2.0.140', worker: '2.0.140', ui: 'V2.0.140' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: '2.0.140' }, 'v2.0.140'), []);
});
test('dev stamp or another version: warning naming the component and the running build', () => {
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: 'dev-1581eaf8e' }, '2.0.140'), [['ui', 'dev-1581eaf8e']]);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.139', worker: '2.0.140' }, '2.0.140'), [['control-plane', '2.0.139']]);
});
test('gateway is never compared (front door is not replaced by every update)', () => {
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', gateway: '2.0.22' }, '2.0.140'), []);
});
test('unknown / empty / edition labels: no false warning', () => {
  assert.deepEqual(runningDiffers(undefined, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: '' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: 'official' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: 'source' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: 'dev' }, '2.0.140'), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: '2.0.139' }, undefined), []);
  assert.deepEqual(runningDiffers({ 'control-plane': '2.0.140', ui: '2.0.139' }, ''), []);
});
test('normalizeVersion', () => {
  assert.equal(normalizeVersion(' v2.0.140 '), '2.0.140');
  assert.equal(normalizeVersion('dev-ab12'), 'dev-ab12');
  for (const u of ['', undefined, 'official', 'Source', 'dev']) assert.equal(normalizeVersion(u), '');
});
test('Dockerfile does not stamp edition labels as a build', () => {
  const d = fs.readFileSync(path.resolve(__dirname, '../Dockerfile'), 'utf8');
  assert.match(d, /official\|source/);
});
test('ClusterMap re-exports the shared comparison (one implementation)', () => {
  const c = fs.readFileSync(path.resolve(__dirname, '../src/components/assurance/continuity/ClusterMap.tsx'), 'utf8');
  assert.match(c, /from '\.\/versionCompare'/);
  assert.doesNotMatch(c, /if \(v\[k\] && v\[k\] !== installed\)/);
});
