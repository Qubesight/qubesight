// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// The "With Enterprise you also get" card and the comparison table are generated from ui/src/components/edition/matrix.ts. This test keeps that matrix
// honest against the two other sources: the server capability registry (every Enterprise-category capability must be offered by some row)
// and docs/EDITIONS.md (rows that Community lacks must name the same capabilities). It also checks both languages have a label for every offered row.
const fs = require('fs');
const path = require('path');
const root = path.join(__dirname, '..', '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let failed = 0;
const check = (ok, msg) => { if (!ok) { failed++; console.error('FAIL ' + msg); } else console.log('PASS ' + msg); };

// matrix rows
const matrix = read('ui/src/components/edition/matrix.ts');
const rows = [...matrix.matchAll(/\{ key: '(\w+)', ce: (yes|no|\{[^}]*\}), ee: (yes|no|\{[^}]*\})(?:, caps: \[([^\]]*)\])? \}/g)].map((m) => ({
  key: m[1], ce: m[2], ee: m[3], caps: (m[4] || '').split(',').map((s) => s.trim().replace(/'/g, '')).filter(Boolean),
}));
check(rows.length >= 30, `matrix parsed (${rows.length} rows)`);
const gain = rows.filter((r) => r.ce === 'no' && r.ee === 'yes');
check(gain.length >= 15, `${gain.length} rows are Enterprise-only`);

// server registry: Enterprise-category capability ids
const types = read('cmd/control-plane/internal/capabilities/types.go');
const constToId = {};
for (const m of types.matchAll(/(Cap\w+)\s+CapabilityID\s*=\s*"(\w+)"/g)) constToId[m[1]] = m[2];
const reg = read('cmd/control-plane/internal/capabilities/registry.go');
const eeIds = [];
for (const m of reg.matchAll(/ID:\s+(Cap\w+),[\s\S]*?Category:\s+Category(\w+),/g)) if (m[2] === 'Enterprise') eeIds.push(constToId[m[1]]);
check(eeIds.length >= 15, `${eeIds.length} Enterprise-category capabilities in the registry`);
const covered = new Set(gain.flatMap((r) => r.caps));
for (const id of eeIds) check(covered.has(id) || ['ingest_kinesis', 'ingest_eventhub'].includes(id) && covered.has(id), `capability ${id} is offered by a matrix row`);
for (const id of covered) check(eeIds.includes(id), `matrix row capability ${id} is Enterprise-category in the registry`);

// docs/EDITIONS.md: rows marked Enterprise-only (dash, then tick; the English document uses a plain hyphen, the old Turkish one an em dash) name their capability ids
const doc = read('docs/EDITIONS.md');
const docIds = new Set();
for (const line of doc.split('\n')) {
  const m = line.match(/^\|.*\|\s*[—-]\s*\|\s*✓\s*\|\s*(.*?)\s*\|\s*$/);
  if (!m) continue;
  for (const id of m[1].matchAll(/`(\w+)`/g)) docIds.add(id[1]);
}
for (const id of covered) check(docIds.has(id), `docs/EDITIONS.md lists ${id} as Enterprise-only`);
for (const id of docIds) check(covered.has(id), `EDITIONS.md Enterprise-only capability ${id} is offered by a matrix row`);

// labels in both languages
for (const lang of ['en', 'tr']) {
  const d = read(`ui/src/i18n/dictionaries/edition.${lang}.ts`);
  const short = d.slice(d.indexOf('gainShort:'));
  for (const r of gain) {
    check(new RegExp(`\\b${r.key}:`).test(short), `${lang}: gainShort.${r.key}`);
    check(new RegExp(`\\b${r.key}:`).test(d.slice(d.indexOf('    f: {'))), `${lang}: f.${r.key}`);
  }
  check(!/\b(trial|deneme|evaluation)\b/i.test(d.slice(d.indexOf('gain:'), d.indexOf('    g: {'))), `${lang}: no trial/deneme/evaluation in the new edition strings`);
}
if (failed) { console.error(`\n${failed} failed`); process.exit(1); }
console.log('\nedition-matrix: ok');
