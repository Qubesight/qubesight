#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Tailwind `min-[..]:` / `max-[..]:` variants generate no CSS with this project's object `screens` config (the class is silently dead: the
// 1600 px labels of the report footer never showed). The working form is `[@media(min-width:1600px)]:` (see ReportSourceChip.tsx).
// This test fails when any source file uses the dead form; it also runs inside `npm run check:tailwind`.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const SRC = path.resolve(__dirname, '..', 'src');
const DEAD = /(?<![\w-])(?:min|max)-\[[^\]\s]+\]:/;
const hits = [];
(function walk(d) {
  for (const e of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, e.name);
    if (e.isDirectory()) walk(p);
    else if (/\.(tsx|ts|css)$/.test(e.name)) fs.readFileSync(p, 'utf8').split('\n').forEach((l, i) => { if (DEAD.test(l)) hits.push(`${path.relative(SRC, p)}:${i + 1}`); });
  }
})(SRC);
assert.deepEqual(hits, [], `dead min-[..]/max-[..] variant (use [@media(min-width:Npx)]:): ${hits.join(', ')}`);
// the working form is still in use where the footer needs it
assert.match(fs.readFileSync(path.join(SRC, 'components/reports/data-table/DataTablePagination.tsx'), 'utf8'), /\[@media\(min-width:1600px\)\]:inline/);
console.log('tailwind-variants: ok');
