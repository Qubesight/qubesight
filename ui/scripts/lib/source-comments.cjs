// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Extracts comment text from UI source files without regex guessing: TS/JS files are parsed with the
// TypeScript compiler (so "//" inside strings, regexes, URLs or JSX text is never mistaken for a comment),
// CSS uses block comments and Dockerfile-style files use "#" lines.
// Shared by the open-source hygiene check (oss-hygiene.test.cjs) and the audit helper (oss-audit.cjs).
const fs = require('fs');
const path = require('path');
const ts = require('typescript');

const TS_EXT = /\.(ts|tsx|js|jsx|cjs|mjs)$/;

function scriptKind(file) {
  if (file.endsWith('.tsx')) return ts.ScriptKind.TSX;
  if (file.endsWith('.jsx')) return ts.ScriptKind.JSX;
  if (file.endsWith('.ts')) return ts.ScriptKind.TS;
  return ts.ScriptKind.JS;
}

function lineOf(text, pos) {
  let n = 1;
  for (let i = 0; i < pos; i++) if (text.charCodeAt(i) === 10) n++;
  return n;
}

/** Returns [{ line, text }] for every comment line of a TS/JS file (line numbers are 1-based). */
function tsComments(file, text) {
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, scriptKind(file));
  const seen = new Set();
  const ranges = [];
  const collect = (pos) => {
    for (const r of ts.getLeadingCommentRanges(text, pos) || []) {
      if (!seen.has(r.pos)) { seen.add(r.pos); ranges.push(r); }
    }
    for (const r of ts.getTrailingCommentRanges(text, pos) || []) {
      if (!seen.has(r.pos)) { seen.add(r.pos); ranges.push(r); }
    }
  };
  // A shebang is not a comment.
  const start = text.startsWith('#!') ? text.indexOf('\n') + 1 : 0;
  collect(start);
  const visit = (node) => {
    if (node.kind === ts.SyntaxKind.JsxText) return;
    collect(node.pos);
    collect(node.end);
    for (const child of node.getChildren(sf)) visit(child);
  };
  visit(sf);
  ranges.sort((a, b) => a.pos - b.pos);
  const out = [];
  for (const r of ranges) {
    const first = lineOf(text, r.pos);
    text.slice(r.pos, r.end).split('\n').forEach((t, i) => out.push({ line: first + i, text: t }));
  }
  return out;
}

function cssComments(text) {
  const out = [];
  const re = /\/\*[\s\S]*?\*\//g;
  let m;
  while ((m = re.exec(text))) {
    const first = lineOf(text, m.index);
    m[0].split('\n').forEach((t, i) => out.push({ line: first + i, text: t }));
  }
  return out;
}

function hashComments(text) {
  const out = [];
  text.split('\n').forEach((t, i) => {
    if (/^\s*#/.test(t) && !(i === 0 && t.startsWith('#!'))) out.push({ line: i + 1, text: t });
  });
  return out;
}

/** Comment lines of a file, or null when the file type carries no comments we understand. */
function commentsOf(file) {
  const text = fs.readFileSync(file, 'utf8');
  const base = path.basename(file);
  if (TS_EXT.test(file)) return tsComments(file, text);
  if (file.endsWith('.css')) return cssComments(text);
  if (base === 'Dockerfile' || base === 'Containerfile' || base.startsWith('.') && !base.endsWith('.json')) return hashComments(text);
  return null;
}

module.exports = { commentsOf, tsComments, cssComments, hashComments };
