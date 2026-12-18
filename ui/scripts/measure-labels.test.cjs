// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* The measure counted matches the screen title/subtitle: Access and Activity daily trend, Security hourly volume, Performance heatmap and
 * hourly flow are SQL execution counts (not "events/records"); the Mindmap picker list is limited to 40 and the screen says so (EN+TR).
 * Usage: node scripts/measure-labels.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (f) => fs.readFileSync(path.join(root, f), 'utf8');
let failed = 0;
const test = (name, fn) => { try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); } };
const D = 'src/i18n/dictionaries/';
test('SQL-only charts say SQL executions in EN and TR', () => {
  assert.match(read(D + 'dashAudit.en.ts'), /dailyTrendSubtitle: 'SQL executions per day/);
  assert.match(read(D + 'dashAudit.tr.ts'), /dailyTrendSubtitle: 'Gün bazında SQL yürütme sayısı/);
  assert.match(read(D + 'dashSec.en.ts'), /volumeTitle: 'SQL executions \(hourly\)'/);
  assert.match(read(D + 'dashSec.tr.ts'), /volumeTitle: 'SQL yürütmeleri \(saatlik\)'/);
  assert.match(read(D + 'dashOpt.en.ts'), /heatSubtitle: 'SQL execution density/);
  assert.match(read(D + 'dashOpt.tr.ts'), /heatSubtitle: 'Haftanın günü ve saate göre SQL yürütme/);
  assert.match(read(D + 'dashOpt.en.ts'), /hourlySubtitle: 'SQL executions as area/);
  assert.match(read(D + 'dashAudit.en.ts'), /topClientIps: 'Client IPs \(SQL\)'/);
  assert.doesNotMatch(read(D + 'dashAudit.en.ts'), /Total event volume per day/);
});
test('Mindmap picker states its 40-entry cap in EN and TR and the limit matches the request', () => {
  const ui = read('src/components/dashboards/mindmap/UserMindmap.tsx');
  assert.match(ui, /const MM_PICK_LIMIT = 40;/);
  assert.match(ui, /limit=\$\{MM_PICK_LIMIT\}&subject/);
  assert.match(ui, /users\.users\.length >= MM_PICK_LIMIT/);
  assert.match(read(D + 'mindmap.en.ts'), /capNote: 'Top \{n\} people shown; search for others\.'/);
  assert.match(read(D + 'mindmap.tr.ts'), /capNote: 'İlk \{n\} kişi gösterilir/);
});
if (failed) { console.log(`${failed} failed`); process.exit(1); }
