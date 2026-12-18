// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Every delete the UI sends tells the user it worked: the function that sends a DELETE (or a POST to a .../delete path) shows a success
 * notice (toast(..., 'success'), notifyOk, a shared helper that does) or hands the success to a caller that does (listed below with
 * the reason). Found by the TypeScript AST, so a new delete handler without feedback fails here.
 * Usage: node scripts/delete-feedback.test.cjs [--list] */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const SRC = path.resolve(__dirname, '..', 'src');
const files = [];
(function walk(d) {
  for (const e of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, e.name);
    if (e.isDirectory()) walk(p);
    else if (/\.tsx?$/.test(e.name) && !/\.d\.ts$/.test(e.name)) files.push(p);
  }
})(SRC);

// Success feedback in the sending function (or in the function it was called from, see CALLER_OK).
const OK_RE = /toast\([^;]*['"]success['"]|notifyOk\(|toastOk\(|showSuccess\(|showNotice\(\s*['"]success['"]|notify\(\s*true\b|tone:\s*['"](?:success|ok)['"]/;
// A success text handed to a shared request helper (call(..., t('x.removed')), run(..., () => t('x.deleted'))).
// The success text may also be a dictionary key handed over as is (act('DELETE', url, undefined, 'x.deleted')) or a success notice
// object ({ type: 'success', ... }).
const OK_TEXT_RE = /['"`][\w.]*\.(?:\w*(?:[dD]eleted|[rR]emoved|[uU]ndone|[rR]evoked|[cC]leared)(?:Notice)?)['"`]|type:\s*['"]success['"]/;
// Delete senders that report success elsewhere; every entry names where.
const ALLOW = require('./fixtures/delete-feedback-allow.cjs');

function enclosingFn(node) {
  for (let n = node.parent; n; n = n.parent) {
    if (ts.isFunctionDeclaration(n) || ts.isArrowFunction(n) || ts.isFunctionExpression(n) || ts.isMethodDeclaration(n)) {
      // Small inline arrows (e.g. .then(r => ...)) belong to the handler around them.
      if ((ts.isArrowFunction(n) || ts.isFunctionExpression(n)) && n.parent && ts.isCallExpression(n.parent) && !/^use(?:Callback|Memo)$/.test(n.parent.expression.getText())) continue;
      return n;
    }
  }
  return null;
}
function fnName(fn) {
  if (!fn) return '<module>';
  if (fn.name) return fn.name.getText();
  const p = fn.parent;
  if (p && ts.isVariableDeclaration(p)) return p.name.getText();
  if (p && ts.isPropertyAssignment(p)) return p.name.getText();
  if (p && ts.isJsxExpression(p)) return '<jsx handler>';
  if (p && ts.isCallExpression(p) && p.parent && ts.isVariableDeclaration(p.parent)) return p.parent.name.getText();
  return '<anonymous>';
}

const found = [];
for (const f of files) {
  const text = fs.readFileSync(f, 'utf8');
  if (!/DELETE|\/delete\b/.test(text)) continue;
  const sf = ts.createSourceFile(f, text, ts.ScriptTarget.Latest, true, f.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const visit = (node) => {
    let hit = false;
    // The method of a request: an argument of a call, or `method: 'DELETE'` (not SQL verbs in sample data or option lists).
    if ((ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) && node.text === 'DELETE') {
      const p = node.parent;
      hit = (ts.isCallExpression(p) && p.arguments.includes(node)) || (ts.isPropertyAssignment(p) && p.name.getText() === 'method');
    }
    // POST .../delete endpoints (e.g. /person-tickets/{id}/delete)
    if ((ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) || ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) && /\/api\/v1\/.*\/delete(?:[/?]|$)/.test(node.text)) hit = true;
    if (hit) {
      const fn = enclosingFn(node);
      const rel = path.relative(path.resolve(SRC, '..'), f);
      const body = fn ? fn.getText() : '';
      found.push({ where: `${rel}:${sf.getLineAndCharacterOfPosition(node.getStart()).line + 1}`, file: rel, fn: fnName(fn), ok: OK_RE.test(body) || OK_TEXT_RE.test(body) });
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
}

let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n').join('\n      ')); }
}
if (process.argv.includes('--list')) for (const x of found) console.log(x.ok ? 'ok  ' : 'MISS', x.where, x.fn);

test('the scan finds the delete senders', () => {
  assert.ok(found.length > 40, `only ${found.length} delete senders found`);
  assert.ok(found.some((x) => x.file.endsWith('pipeline/SystemRulesView.tsx') && x.fn === 'handleDelete' && x.ok), 'parse rule delete shows a success toast');
});

test('every delete sender shows a success notice (or is listed with where it does)', () => {
  const miss = found.filter((x) => !x.ok && !ALLOW[`${x.file}#${x.fn}`]).map((x) => `${x.where} ${x.fn}`);
  assert.deepEqual(miss, []);
});

test('the assistant page confirms a deleted conversation', () => {
  const src = fs.readFileSync(path.join(SRC, 'components/assistant/AssistantPage.tsx'), 'utf8');
  assert.match(src, /await deleteSession\(id\);\s*toast\(t\('asstPage\.deleted'\), 'success'\)/);
});

test('no stale allow entries', () => {
  const keys = new Set(found.filter((x) => !x.ok).map((x) => `${x.file}#${x.fn}`));
  assert.deepEqual(Object.keys(ALLOW).filter((k) => !keys.has(k)), []);
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
