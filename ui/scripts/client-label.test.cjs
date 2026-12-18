// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Single "unknown client" label: source-level contract test (no browser needed).
 * The server key "Unknown" (db/clientkey.go) is translated on screen; the "View in report" filter is identical to the regular expression on the server.
 * Usage: node scripts/client-label.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const read = (f) => fs.readFileSync(path.join(root, f), 'utf8');
let failed = 0;
const test = (name, fn) => { try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); } };
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

test('dashLabel maps the server key Unknown to the localized unknown label', () => {
  assert.match(read('src/components/dashboards/shared.tsx'), /'Unknown': 'unknown'/);
  assert.match(read('src/i18n/dictionaries/dashShared.en.ts'), /unknown: 'Unknown'/);
  assert.match(read('src/i18n/dictionaries/dashShared.tr.ts'), /unknown: 'Bilinmeyen'/);
});

test('home top clients and the dimension modal use the same label mapping', () => {
  // The ranked lists are widgets (ActivityWidgets.tsx); the clients list maps its labels with dashLabel.
  assert.match(read('src/components/dashboards/ActivityWidgets.tsx'), /label=\{kind === 'clients' \? \(n\) => dashLabel\(n, t\)/);
  assert.match(read('src/components/DimensionDetailModal.tsx'), /dimension === 'clients' \? dashLabel\(item\.name, t\)/);
});

serverTest('drill-down regex equals the server UnknownClientRegex and the token sets match', () => {
  const ia = read('src/components/dashboards/InventoryActions.tsx');
  const goSrc = fs.readFileSync(path.join(root, '..', 'cmd/control-plane/internal/db/clientkey.go'), 'utf8');
  const goTokens = [...goSrc.match(/unknownClientTokens = \[\]string\{([^}]*)\}/)[1].matchAll(/"([^"]*)"/g)].map((m) => m[1]);
  const tsTokens = [...ia.match(/UNKNOWN_CLIENT_TOKENS = new Set\(\[([^\]]*)\]\)/)[1].matchAll(/'([^']*)'/g)].map((m) => m[1]);
  assert.deepEqual(tsTokens, goTokens);
  const esc = (s) => s.replace(/[\\()?.*+[\]|^${}]/g, '\\$&');
  const expected = `(?i)^\\s*(${goTokens.map(esc).join('|')})\\s*$`;
  const m = ia.match(/UNKNOWN_CLIENT_RE = String\.raw`([^`]*)`/);
  assert.equal(m[1], expected);
  assert.match(ia, /clients: \{ report: REP\.sql, param: \(n\) => \(isUnknownClient\(n\)/);
  const re = new RegExp(m[1].replace('(?i)', ''), 'i');
  for (const v of ['', 'Unknown', ' unknown ', '(none)', 'N/A', '?']) assert.ok(re.test(v), v);
  for (const v of ['local machine', 'localhost', '127.0.0.1', '192.0.2.5']) assert.ok(!re.test(v), v);
});

if (failed) { console.log(`${failed} failed`); process.exit(1); }
