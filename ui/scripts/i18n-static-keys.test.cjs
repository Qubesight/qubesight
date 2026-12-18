#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Every static i18n key in the UI source must exist in both dictionaries. i18n-keys.cjs checks keys written directly inside t('...');
// this test also catches keys that travel as plain strings before they reach t() (a toast key handed to a helper, a label key in a
// table of options, t(`static.template`)): any string literal whose first segment is a dictionary namespace is treated as a key.
// A literal that names an object (a prefix completed at run time) is accepted; a literal ending in "." is a prefix and skipped.
'use strict';
const ts = require('typescript');
const fs = require('fs');
const os = require('os');
const path = require('path');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-i18n-static-'));
(function transpile(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) transpile(p);
    else if (/\.tsx?$/.test(e.name) && !/index\.tsx$/.test(e.name)) {
      const out = path.join(tmp, path.relative(path.join(src, 'i18n'), p).replace(/\.tsx?$/, '.js'));
      fs.mkdirSync(path.dirname(out), { recursive: true });
      fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(p, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
    }
  }
})(path.join(src, 'i18n'));
const dicts = { tr: require(path.join(tmp, 'tr.js')).default, en: require(path.join(tmp, 'en.js')).default };
fs.rmSync(tmp, { recursive: true, force: true });

function node(o, key) {
  let cur = o;
  for (const p of key.split('.')) {
    if (cur && typeof cur === 'object' && Object.prototype.hasOwnProperty.call(cur, p)) cur = cur[p];
    else return undefined;
  }
  return cur;
}
const namespaces = new Set(Object.keys(dicts.en).filter((k) => dicts.en[k] && typeof dicts.en[k] === 'object'));

/** String literals and no-substitution templates of a source file, with their line numbers. */
function literals(file) {
  const text = fs.readFileSync(file, 'utf8');
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const out = [];
  (function visit(n) {
    if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) {
      // Import paths, object keys and type-level strings are not keys.
      const p = n.parent;
      const skip = (p && (ts.isImportDeclaration(p) || ts.isExportDeclaration(p) || ts.isLiteralTypeNode(p) || (ts.isPropertyAssignment(p) && p.name === n) || ts.isExternalModuleReference(p)))
        || (p && ts.isBinaryExpression(p) && p.operatorToken.kind === ts.SyntaxKind.PlusToken && p.left === n);
      if (!skip) out.push({ value: n.text, line: sf.getLineAndCharacterOfPosition(n.getStart()).line + 1 });
    }
    ts.forEachChild(n, visit);
  })(sf);
  return out;
}

// Literals that look like keys but are not (a host name in a placeholder, a Filebeat YAML key).
const NOT_KEYS = new Set(['siem.example.com', 'filebeat.inputs']);
const KEY_RE = /^[a-z][A-Za-z0-9]*(?:\.[A-Za-z0-9_$-]+)+$/;
const missing = [];
let checked = 0;
(function walk(dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) {
      if (e.name !== 'dictionaries') walk(p);
      continue;
    }
    if (!/\.tsx?$/.test(e.name) || /\.d\.ts$/.test(e.name)) continue;
    for (const { value, line } of literals(p)) {
      if (!KEY_RE.test(value) || !namespaces.has(value.split('.')[0]) || NOT_KEYS.has(value)) continue;
      checked++;
      for (const lc of ['tr', 'en']) {
        if (node(dicts[lc], value) === undefined) missing.push(`${lc} ${value}  (${path.relative(src, p)}:${line})`);
      }
    }
  }
})(src);

assert.deepStrictEqual(missing, [], `static i18n keys missing from the dictionaries:\n${missing.join('\n')}`);
console.log(`i18n-static-keys: ${checked} static key literals found in both dictionaries`);
