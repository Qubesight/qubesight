// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Open-findings sweep: UI source contract.
 * Usage: node scripts/sweep-2111.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e.message}`); process.exitCode = 1; }
}

test('Cluster tab: component errors and not-started etcd members use the English fields', () => {
  const c = read('src/components/assurance/continuity/ClusterTab.tsx');
  assert.match(c, /loc\(\{ tr: ch\.error, en: ch\.error_en \|\| '' \}\)/);
  assert.match(c, /loc\(\{ tr: data\.etcd_error, en: data\.etcd_error_en \|\| '' \}\)/);
  assert.match(c, /loc\(\{ tr: data\.postgres\.error \|\| '', en: data\.postgres\.error_en \|\| '' \}\)/);
  assert.match(c, /loc\(\{ tr: data\.redpanda\.error, en: data\.redpanda\.error_en \|\| '' \}\)/);
  assert.match(c, /loc\(\{ tr: m\.name, en: m\.name_en \|\| '' \}\)/);
  assert.doesNotMatch(c, /\{data\.(etcd_error|postgres\.error|redpanda\.error)\}<\/p>/, 'raw Turkish error still rendered');
});

test('Egress panel: node results shown in the UI language (results_en)', () => {
  const e = read('src/components/assurance/continuity/ClusterEgressPanel.tsx');
  assert.match(e, /results_en\?: string\[\]/);
  assert.match(e, /setDone\(r\.data\.results\.map\(\(tr, i\) => loc\(\{ tr, en: r\.data\?\.results_en\?\.\[i\] \|\| '' \}\)\)\)/);
});

test('MCP keys: revoking a key refreshes the pending proposals at once (not after the 15 s poll)', () => {
  const m = read('src/components/threats/MCPAccessPanel.tsx');
  assert.match(m, /function PendingChanges\(\{ refresh = 0 \}: \{ refresh\?: number \}\)/);
  assert.match(m, /if \(refresh > 0\) void apiRef\.current\.reload\(\);\n  \}, \[refresh\]\);/);
  assert.match(m, /void api\.reload\(\);\n\s+setPendingRefresh\(\(n\) => n \+ 1\);/);
  assert.match(m, /<PendingChanges refresh=\{pendingRefresh\} \/>/);
});

console.log(`SUMMARY PASS=${passed} FAIL=${process.exitCode ? 'some' : 0}`);
