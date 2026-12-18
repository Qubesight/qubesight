#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// i18n audit: finds user-visible texts in the UI that are not wrapped in t().
// Usage: node scripts/i18n-audit.cjs [--json] [--fail] [file...]
//   --json  machine-readable output, --fail  exit 1 if there are findings (for CI/lint)
const ts = require('typescript');
const fs = require('fs');
const path = require('path');

const args = process.argv.slice(2);
const asJson = args.includes('--json');
const failOnFindings = args.includes('--fail');
const explicit = args.filter(a => !a.startsWith('--'));
const root = path.resolve(__dirname, '..', 'src');

function walk(dir, out) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) {
      if (e.name === 'dictionaries' || e.name === 'node_modules') continue;
      if (p.endsWith(path.join('components', 'orchestration', 'flows'))) continue; // mock demo, replaced before release (TR only)
      walk(p, out);
    } else if (/\.(tsx|ts)$/.test(e.name) && !/\.d\.ts$/.test(e.name) && !/\/i18n\/(tr|en)\.ts$/.test(p)) {
      out.push(p);
    }
  }
}
const files = explicit.length ? explicit.map(f => path.resolve(f)) : (() => { const o = []; walk(root, o); return o; })();

const TEXT_ATTRS = new Set(['placeholder', 'title', 'alt', 'aria-label', 'aria-description', 'label', 'description', 'tooltip', 'helperText', 'emptyText', 'text', 'heading', 'subtitle', 'caption']);
const USER_CALLS = new Set(['notify', 'alert', 'confirm', 'setError', 'setNotice', 'setGuardiumNotice', 'setMessage', 'setStatus', 'setErrorMessage', 'toast']);
const hasLetters = s => /[A-Za-zÇĞİÖŞÜçğıöşü]{2,}/.test(s);
// Words that need no translation: brand/product names, protocol and technical terms.
// A text is not a finding if ALL of its words are in this set.
const TECHNICAL_WORDS = new Set(['event', 'hub', 'aws', 'kinesis', 'filebeat', 'guardium', 'ibm', 'azure', 'marketplace', 'google', 'cloud', 'snmp', 'v1', 'v2c', 'v3', 'v2', 'community', 'enterprise', 'ram', 'cm', 'rx', 'tx', 'kb', 'mb', 'udp', 'tcp', 'clickhouse', 'plain', 'scram', 'sha', 'amazon', 'msk', 'access', 'key', 'id', 'secret', 'consumer', 'group', 'subscription', 'filter', 'streams', 'data', 'monitor', 'db', 'users', 'qubesight', 'worker', 'rds', 'aurora', 'cloudwatch', 'logs', 'usm', 'aes', 'log', 'uuid', 'cli', 'api', 'vector', 'vrl', 'redpanda', 'kafka', 'postgresql', 'mysql', 'oidc', 'sso', 'okta', 'entra', 'keycloak', 'ldap', 'ast', 'yaml', 'json', 'xml', 'csv', 'http', 'https', 'tls', 'ssh', 'sftp', 'smb', 'gpg', 'sql', 'hubs', 'default']);
function looksTechnical(s) {
  const t = s.trim();
  if (/^(&[a-z]+;|&#\d+;)+$/i.test(t)) return true; // HTML entities
  if (/must be used within/.test(t)) return true; // developer error (not shown to the user)
  if (/^[{<\[]/.test(t) && /[}>\]]$/.test(t)) return true; // JSON/placeholder examples
  const words = t.toLowerCase().replace(/[`·•→\-—:()/\\$+.,"']/g, ' ').split(/\s+/).filter(w => /[a-zçğıöşü]/.test(w));
  if (/^\$\w+$/.test(t) || /^[\w.\\-]+\\[\w.\\-]+$/.test(t)) return true; // $Default and DOMAIN-style user examples
  if (words.length > 0 && words.every(w => TECHNICAL_WORDS.has(w) || /_/.test(w))) return true; // snake_case identifiers
  if (!hasLetters(t)) return true;
  if (/^(https?:|\/|\.|#|@|data:)/.test(t)) return true;
  if (/^[a-z0-9_.:\-\/\[\]()*#%]+$/i.test(t) && !/\s/.test(t) && !/^[A-ZÇĞİÖŞÜ][a-zçğıöşü]+$/.test(t)) return true; // single-token id/code
  if (/^[\w.\-]+\s*[:=]/.test(t)) return true;
  if (/^(px|rem|em|vh|vw)$/.test(t)) return true;
  return false;
}

const findings = [];
function add(sf, node, kind, text) {
  const { line } = sf.getLineAndCharacterOfPosition(node.getStart());
  findings.push({ file: path.relative(path.resolve(__dirname, '..'), sf.fileName), line: line + 1, kind, text: text.replace(/\s+/g, ' ').trim().slice(0, 120) });
}
function insideTCall(node) {
  for (let p = node.parent; p; p = p.parent) {
    if (ts.isCallExpression(p)) {
      const callee = p.expression.getText();
      if (callee === 't' || callee.endsWith('.t') || callee === 'dictOr' || callee === 'tr') return true;
    }
  }
  return false;
}
function stringLiteralsIn(expr, sf, kind) {
  // collect plain strings inside conditional/compound expressions
  const out = [];
  (function visit(n) {
    if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) out.push(n);
    else if (ts.isTemplateExpression(n)) out.push(n);
    else if (ts.isConditionalExpression(n)) { visit(n.whenTrue); visit(n.whenFalse); }
    else if (ts.isBinaryExpression(n) && (n.operatorToken.kind === ts.SyntaxKind.PlusToken || n.operatorToken.kind === ts.SyntaxKind.BarBarToken || n.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken)) { visit(n.left); visit(n.right); }
    else if (ts.isParenthesizedExpression(n)) visit(n.expression);
  })(expr);
  for (const lit of out) {
    const text = ts.isTemplateExpression(lit) ? lit.getText().slice(1, -1) : lit.text;
    if (!looksTechnical(text.replace(/\$\{[^}]*\}/g, ' ').trim())) add(sf, lit, kind, text);
  }
}

for (const file of files) {
  const src = fs.readFileSync(file, 'utf8');
  const sf = ts.createSourceFile(file, src, ts.ScriptTarget.Latest, true, file.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  (function visit(node) {
    if (ts.isJsxText(node)) {
      const text = node.getText();
      if (!looksTechnical(text) && text.trim().length > 0) add(sf, node, 'jsx-text', text);
    } else if (ts.isJsxAttribute(node) && node.initializer) {
      const name = node.name.getText();
      if (TEXT_ATTRS.has(name)) {
        const init = node.initializer;
        if (ts.isStringLiteral(init)) { if (!looksTechnical(init.text)) add(sf, init, `attr:${name}`, init.text); }
        else if (ts.isJsxExpression(init) && init.expression && !insideTCall(init.expression)) stringLiteralsIn(init.expression, sf, `attr:${name}`);
      }
    } else if (ts.isJsxExpression(node) && node.parent && (ts.isJsxElement(node.parent) || ts.isJsxFragment(node.parent)) && node.expression && !insideTCall(node.expression)) {
      stringLiteralsIn(node.expression, sf, 'jsx-expr');
    } else if (ts.isCallExpression(node)) {
      const callee = node.expression.getText().split('.').pop();
      if (USER_CALLS.has(callee)) {
        for (const a of node.arguments) {
          if (ts.isObjectLiteralExpression(a)) {
            for (const prop of a.properties) if (ts.isPropertyAssignment(prop) && /^(text|message|title|description)$/.test(prop.name.getText())) stringLiteralsIn(prop.initializer, sf, `call:${callee}`);
          } else if (!insideTCall(a)) stringLiteralsIn(a, sf, `call:${callee}`);
        }
      }
    } else if (ts.isNewExpression(node) && node.expression.getText() === 'Error' && node.arguments && node.arguments[0] && !insideTCall(node.arguments[0])) {
      stringLiteralsIn(node.arguments[0], sf, 'throw-error');
    }
    ts.forEachChild(node, visit);
  })(sf);
}

if (asJson) {
  process.stdout.write(JSON.stringify(findings, null, 1));
} else {
  const byFile = {};
  for (const f of findings) (byFile[f.file] = byFile[f.file] || []).push(f);
  const sorted = Object.entries(byFile).sort((a, b) => b[1].length - a[1].length);
  for (const [file, list] of sorted) {
    console.log(`\n${file}  (${list.length})`);
    for (const f of list.slice(0, 400)) console.log(`  ${f.line}: [${f.kind}] ${f.text}`);
  }
  console.log(`\nToplam ${findings.length} çevrilmemiş metin, ${sorted.length} dosyada.`);
}
if (failOnFindings && findings.length) process.exit(1);
