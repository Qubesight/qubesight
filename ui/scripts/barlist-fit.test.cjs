// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Activity summary "Top active DB users": a long user name (e.g. NT SERVICE\SQLTELEMETRY) must not push the number column out of the card.
 * With a fixed row height, BarList's grid must be single-column with minmax(0,1fr); the row must carry min-w-0 (content must not widen the grid).
 * Usage: node scripts/barlist-fit.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const src = fs.readFileSync(path.join(__dirname, '..', 'src/components/charts/BarList.tsx'), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('sabit yükseklikli liste: tek sütun minmax(0,1fr) (grid-cols-1), içerik sütunu genişletemez', () => {
  assert.ok(/rowHeight \? `grid grid-cols-1 content-start/.test(src), 'ul grid-cols-1 kullanmalı');
});
test('satır min-w-0: uzun ad kırpılır (truncate), değer sütunu kartın içinde kalır', () => {
  assert.ok(/rowHeight \? '-mx-2 flex min-h-0 min-w-0 flex-col/.test(src), 'li min-w-0 taşımalı');
  assert.ok(src.includes('min-w-0 truncate font-medium'), 'etiket kırpılmalı');
  assert.ok(src.includes('shrink-0 items-baseline'), 'değer küçülmemeli');
});
console.log(`${passed} passed`);
