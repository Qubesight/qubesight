#!/usr/bin/env node
'use strict';
// Licence header policy for exported source files (docs/oss/README.md).
//   Community files:  SPDX-License-Identifier: BUSL-1.1            (the root LICENSE is the Business Source License 1.1)
//   Enterprise files: SPDX-License-Identifier: LicenseRef-QubeSight-Enterprise   (*_ee.go and ee/ - never exported)
// Header = two comment lines at the top of the file (after a `#!` line when present):
//   // SPDX-License-Identifier: BUSL-1.1
//   // Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.
// A blank line follows the header (it must not merge into a package doc comment).
// Covered: Go files under cmd/, TypeScript/JavaScript under ui/src and ui/scripts. Not covered: generated files (`Code generated`, *.generated.*),
// third_party/, testdata/, JSON, Markdown, shell. The change date and change licence live in LICENSE, not in each file.
//   node scripts/oss/license-header.cjs --check [dir]    list covered files without a header (exit 1 when any)
//   node scripts/oss/license-header.cjs --apply [dir]    add the header (idempotent); dir defaults to the repository root and only files the
//                                                        export would include are touched when dir is the repository root
const fs = require('fs');
const path = require('path');
const lib = require('./lib.cjs');

const COMMUNITY_ID = 'BUSL-1.1';
const ENTERPRISE_ID = 'LicenseRef-QubeSight-Enterprise';
const COPYRIGHT = 'Copyright (c) FK Labs LLC.';

/** Enterprise = under ee/, *_ee.go / *_ee_test.go, or a Go file whose build constraint needs the ee tag (lib.isEEFile). */
function expectedId(rel, text) {
  return lib.isEEFile(rel, text) ? ENTERPRISE_ID : COMMUNITY_ID;
}

function headerLines(rel, text) {
  const id = expectedId(rel, text);
  const second = id === COMMUNITY_ID
    ? `${COPYRIGHT} Licensed under the Business Source License 1.1; see LICENSE in the repository root.`
    : `${COPYRIGHT} Proprietary and confidential; not part of the Community edition.`;
  return [`// SPDX-License-Identifier: ${id}`, `// ${second}`];
}

/** Whether a repository-relative path is covered by the header policy. */
function needsHeader(rel, text) {
  if (/(^|\/)(third_party|testdata|node_modules|\.next)\//.test(rel)) return false;
  if (/\.generated\.[a-z]+$/.test(rel)) return false;
  const covered = (rel.startsWith('cmd/') && rel.endsWith('.go')) ||
    (/^ui\/(src|scripts)\//.test(rel) && /\.(ts|tsx|js|jsx|cjs|mjs)$/.test(rel)) ||
    (rel.startsWith('scripts/oss/') && rel.endsWith('.cjs'));
  if (!covered) return false;
  if (typeof text === 'string' && /^\/\/ Code generated .* DO NOT EDIT\.?$/m.test(text.slice(0, 600))) return false;
  return true;
}

function hasHeader(text) {
  return /SPDX-License-Identifier:\s*\S+/.test(text.split('\n').slice(0, 6).join('\n'));
}

function addHeader(rel, text) {
  if (hasHeader(text)) return text;
  // A blank line follows the header so that it never merges with the comment below it (a Go package doc comment, a //go:build line).
  const lines = headerLines(rel, text).concat(text.startsWith('\n') ? [] : ['']);
  if (text.startsWith('#!')) {
    const nl = text.indexOf('\n');
    return `${text.slice(0, nl + 1)}${lines.join('\n')}\n${text.slice(nl + 1)}`;
  }
  return `${lines.join('\n')}\n${text}`;
}

function readText(abs) { try { return fs.readFileSync(abs, 'utf8'); } catch { return undefined; } }

function candidates(dirArg) {
  if (dirArg) return lib.walkDir(path.resolve(dirArg)).map((rel) => ({ rel, abs: path.join(path.resolve(dirArg), rel) }));
  // Public (Community) tree: no allow list and no git history rules here, so every file in the tree is a candidate.
  if (!fs.existsSync(path.join(lib.OSS_DIR, 'allowlist.txt'))) return lib.walkDir(lib.REPO).map((rel) => ({ rel, abs: path.join(lib.REPO, rel) }));
  // exported files (Community header) plus tracked Enterprise-only Go files (never exported; they get the Enterprise header)
  const rules = lib.readPatternFile(path.join(lib.OSS_DIR, 'allowlist.txt'));
  const tracked = lib.trackedFiles();
  const exported = new Set(lib.selectFiles(tracked, rules));
  const ee = tracked.filter((rel) => !exported.has(rel) && rel.startsWith('cmd/') && rel.endsWith('.go') && lib.isEEFile(rel, readText(path.join(lib.REPO, rel))));
  return [...exported, ...ee].map((rel) => ({ rel, abs: path.join(lib.REPO, rel) }));
}

if (require.main === module) {
  const apply = process.argv.includes('--apply');
  const check = process.argv.includes('--check') || !apply;
  const dirArg = process.argv.slice(2).find((a) => !a.startsWith('--'));
  const missing = [];
  let changed = 0;
  for (const { rel, abs } of candidates(dirArg)) {
    let text;
    try { text = fs.readFileSync(abs, 'utf8'); } catch { continue; }
    if (!needsHeader(rel, text) || hasHeader(text)) continue;
    if (apply) { fs.writeFileSync(abs, addHeader(rel, text)); changed++; } else missing.push(rel);
  }
  if (apply) console.log(`license-header: added to ${changed} files`);
  else if (check) {
    if (missing.length) { console.error(`license-header: ${missing.length} covered files without a header, e.g. ${missing.slice(0, 5).join(', ')}`); process.exit(1); }
    console.log('license-header: all covered files have the header');
  }
}
module.exports = { needsHeader, hasHeader, addHeader, headerLines, expectedId, COMMUNITY_ID, ENTERPRISE_ID };
