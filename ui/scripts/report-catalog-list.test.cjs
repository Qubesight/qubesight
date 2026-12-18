// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Reports list: descriptions wrap (no ellipsis), top-aligned cells, opt-in zebra stripes on the shared DataTable.
const fs = require('fs'); const path = require('path'); const assert = require('assert');
const read = (f) => fs.readFileSync(path.join(__dirname, '..', 'src', f), 'utf8');
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }

test('description wraps: no truncate / max-w-0 / ellipsis on the description cell, full text readable', () => {
  const c = read('components/reports/ReportCatalog.tsx');
  const i = c.indexOf("key: 'description'");
  const seg = c.slice(i, i + 700);
  assert.doesNotMatch(seg, /truncate|max-w-0|line-clamp/);
  assert.match(seg, /whitespace-normal break-words/);
  assert.match(seg, /min-w-\[260px\]/); // takes the width the name column (28%) leaves
  const nm = c.slice(c.indexOf("key: 'name'"), c.indexOf("key: 'category'"));
  assert.doesNotMatch(nm, /truncate/);
  assert.match(nm, /items-start/);
});

test('zebra and alignTop are opt-in props of DataTable; only the reports list turns them on', () => {
  const d = read('components/ui/DataTable.tsx');
  assert.match(d, /zebra\?: boolean;/);
  assert.match(d, /alignTop\?: boolean;/);
  assert.match(d, /zebra = false,/);
  assert.match(d, /alignTop = false,/);
  assert.match(d, /selected \|\| current \? 'bg-primary-muted'[^`]*zebra && idx % 2 === 1 \? 'bg-surface-2\/40 hover:bg-surface-3'/, 'selected/current win over the stripe; hover is stronger than the stripe');
  assert.match(d, /\$\{alignTop \? 'align-top' : 'align-middle'\}/);
  const users = [];
  const walk = (dir) => { for (const e of fs.readdirSync(dir, { withFileTypes: true })) { const p = path.join(dir, e.name); if (e.isDirectory()) walk(p); else if (/\.tsx$/.test(e.name) && /^\s*zebra\s*$/m.test(fs.readFileSync(p, 'utf8'))) users.push(path.relative(path.join(__dirname, '..', 'src'), p)); } };
  walk(path.join(__dirname, '..', 'src'));
  assert.deepEqual(users, ['components/reports/ReportCatalog.tsx']);
});

test('the list still scrolls inside its own area', () => {
  const c = read('components/reports/ReportCatalog.tsx');
  assert.match(c, /flex min-h-0 flex-1 flex-col gap-3 overflow-hidden/);
  assert.match(c, /stickyHeader/);
});
console.log(`\n${passed} passed`);
