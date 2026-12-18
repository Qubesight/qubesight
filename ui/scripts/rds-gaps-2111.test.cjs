// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* AWS RDS/Aurora PostgreSQL customer test follow-ups: UI source contract.
 * Usage: node scripts/rds-gaps-2111.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e.message}`); process.exitCode = 1; }
}

for (const f of ['src/components/streams/CloudWatchLogsView.tsx', 'src/components/streams/KinesisView.tsx']) {
  test(`${path.basename(f)}: no static eu-central-1 default; the add form uses the server's default_region`, () => {
    const s = read(f);
    assert.doesNotMatch(s, /region: 'eu-central-1'/, 'static region default is back');
    assert.match(s, /setDefaultRegion\(data\.default_region\)/);
    assert.match(s, /setForm\(\{ \.\.\.initialForm, region: defaultRegion \}\)/);
  });
}

test('Licence: validity window falls back to the trial start (no "— – end" for a trial)', () => {
  const s = read('src/components/settings/LicenseView.tsx');
  assert.match(s, /started_at\?: string/);
  assert.match(s, /status\?\.trial\?\.started_at\)\} – \{fmtDate\(status\?\.expires_at\)\}/);
});

test('Activity Overview: the first fetch after mount bypasses the client cache', () => {
  const s = read('src/components/dashboards/ActivitySummary.tsx');
  assert.match(s, /fetchData\(timeRange, false, true\);/);
});

console.log(`\n${passed} passed`);
