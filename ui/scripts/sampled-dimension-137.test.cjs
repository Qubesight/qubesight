// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Sampled dimension class: a group's SINGLE sample value must not determine search/filter/label.
 * Usage: node scripts/sampled-dimension-137.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let failed = 0;
const test = (name, fn) => {
  try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); }
};
test('Kaynak Sağlığı araması varlığın bütün ürünlerine bakar (engine yalnız bir örnek)', () => {
  const c = read('components/assurance/sources/SourcesTab.tsx');
  assert.match(c, /engines\?: string\[\]/);
  assert.match(c, /\(a\.engines \|\| \[\]\)\.join\(' '\)/);
});
if (failed) process.exit(1);
