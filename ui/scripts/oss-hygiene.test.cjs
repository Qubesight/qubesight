#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Open-source hygiene check for everything under ui/. Fails on:
//   private-ip      RFC 1918 and carrier-grade NAT addresses (use 192.0.2.x / 198.51.100.x / 203.0.113.x in examples)
//   internal-name   names of private machines, people or organisations. Only unsalted SHA-256 prefixes are
//                   stored here, so the checker itself does not publish the names it guards against.
//   email           addresses outside the reserved example domains (example.com/.net/.org, *.example, *.test, *.invalid)
//   home-path       absolute paths into a personal home directory (/Users/<name>, /home/<name>, C:\Users\<name>)
//   secret          private key bodies, cloud/API key shapes, signed tokens
//   comment-lang    comment lines with non-ASCII characters (comments are written in plain English)
// Known, not yet cleaned findings live in scripts/oss-hygiene.allow.json: per file and rule a maximum count, and for
// comments a list of directories (or single files) that are not converted yet. The allow list may only shrink: a new
// finding fails, and an entry that is larger than needed fails too, so whoever cleans a file also trims the list.
// Usage: node scripts/oss-hygiene.test.cjs            check (exit 1 on any violation)
//        node scripts/oss-hygiene.test.cjs --update   shrink the allow list to the current state (never grows it)
//        node scripts/oss-hygiene.test.cjs --report   print findings and per-directory comment counts
'use strict';
const crypto = require('crypto');
const fs = require('fs');
const path = require('path');
const { commentsOf } = require('./lib/source-comments.cjs');

const UI = path.resolve(__dirname, '..');
const ALLOW_FILE = path.join(__dirname, 'oss-hygiene.allow.json');
const UPDATE = process.argv.includes('--update');
const REPORT = process.argv.includes('--report');

const SKIP_DIRS = new Set(['node_modules', '.next', '.next-dev', 'out', 'coverage', '.git']);
const SKIP_FILES = new Set(['package-lock.json', 'next-env.d.ts']);
const TEXT_EXT = /\.(ts|tsx|js|jsx|cjs|mjs|json|css|md|txt|yml|yaml|html|svg|example)$|^(Dockerfile|Containerfile|\.[a-z]+ignore|\.eslintrc\.json|\.env\.example)$/;

// SHA-256 prefixes (16 hex) of lower-case tokens that must not appear anywhere in ui/.
const INTERNAL_NAME_HASHES = new Set([
  'c3702d30ae105ee5', 'fa84f47c7054a456', '2cfa7dc939444804', '537a428d0a70ada8', '6cccefa25241c8fa', '73cd1b16c4fb8306',
  '2ae7e90344208bd2', 'f68db63c764fde06', '3baaa2221eb76e93', 'c41d67a5131ae4a3', 'e4e9f87b3054a137', '4b8014cde3028ff1',
  '707f66c54b231ba8', 'e23032aca59fe38d', 'f324546949b6d787', '3cc62b305e7bc28d',
]);

// The canonical private ranges may be named (for example in validation code); concrete hosts may not.
const PRIVATE_RANGE_NAMES = new Set(['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '100.64.0.0/10']);
const PRIVATE_IP = /(?<![\d.])(10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3})(\/\d{1,2})?(?![\d.]*\d)/g;
const EMAIL = /[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,})\b/g;
const RESERVED_MAIL_DOMAIN = /(^|\.)(example\.(com|net|org)|example|test|invalid|localhost)$/i;
const HOME_PATH = /(?:\/Users\/|\/home\/|[A-Za-z]:\\Users\\)([A-Za-z0-9._-]+)/g;
const HOME_ALLOWED = new Set(['node', 'runner', 'user', 'you', 'name', 'shared']);
const SECRETS = [
  /-----BEGIN [A-Z ]*PRIVATE KEY-----\s*\n\s*[A-Za-z0-9+/=]{40,}/g,
  /\bAKIA[0-9A-Z]{16}\b/g,
  /\bgh[pousr]_[A-Za-z0-9]{36,}\b/g,
  /\bxox[abprs]-[A-Za-z0-9-]{10,}/g,
  /\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{32,}/g,
  /\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{20,}/g,
];

function walk(dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (SKIP_DIRS.has(e.name) || e.name.startsWith('.next-')) continue;
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (!SKIP_FILES.has(e.name) && TEXT_EXT.test(e.name)) out.push(p);
  }
  return out;
}

const hash = (s) => crypto.createHash('sha256').update(s).digest('hex').slice(0, 16);

/** Returns { rule: [line numbers] } for the content checks of one file. */
function scanText(text) {
  const found = {};
  const add = (rule, index) => {
    const line = text.slice(0, index).split('\n').length;
    (found[rule] = found[rule] || []).push(line);
  };
  for (const m of text.matchAll(PRIVATE_IP)) {
    if (!PRIVATE_RANGE_NAMES.has(m[0])) add('private-ip', m.index);
  }
  for (const m of text.matchAll(/[a-z0-9]+/gi)) {
    if (m[0].length >= 4 && INTERNAL_NAME_HASHES.has(hash(m[0].toLowerCase()))) add('internal-name', m.index);
  }
  for (const m of text.matchAll(EMAIL)) {
    if (!RESERVED_MAIL_DOMAIN.test(m[1])) add('email', m.index);
  }
  for (const m of text.matchAll(HOME_PATH)) {
    if (!HOME_ALLOWED.has(m[1].toLowerCase())) add('home-path', m.index);
  }
  for (const re of SECRETS) for (const m of text.matchAll(re)) add('secret', m.index);
  return found;
}

function loadAllow() {
  if (!fs.existsSync(ALLOW_FILE)) return { comments: [], findings: {} };
  return JSON.parse(fs.readFileSync(ALLOW_FILE, 'utf8'));
}

const allow = loadAllow();
const commentAllowed = (rel) => allow.comments.includes(rel) || allow.comments.includes(path.posix.dirname(rel));

const files = walk(UI).sort();
const findings = {}; // rel -> rule -> [lines]
const commentLines = {}; // allow-list entry or dir -> count of non-ASCII comment lines
const violations = [];

for (const file of files) {
  const rel = path.relative(UI, file).split(path.sep).join('/');
  const text = fs.readFileSync(file, 'utf8');
  if (rel !== 'scripts/oss-hygiene.test.cjs') {
    const f = scanText(text);
    if (Object.keys(f).length) findings[rel] = f;
  }
  let comments = null;
  try {
    comments = commentsOf(file);
  } catch {
    comments = null;
  }
  if (!comments) continue;
  const bad = comments.filter((l) => /[^\x00-\x7F]/.test(l.text));
  if (!bad.length) continue;
  const key = allow.comments.includes(rel) ? rel : path.posix.dirname(rel);
  commentLines[key] = (commentLines[key] || 0) + bad.length;
  if (!commentAllowed(rel)) {
    for (const l of bad.slice(0, 3)) violations.push(`${rel}:${l.line} comment-lang: ${l.text.trim().slice(0, 100)}`);
    if (bad.length > 3) violations.push(`${rel}: ... ${bad.length - 3} more non-ASCII comment lines`);
  }
}

// Content findings against the allow list.
const nextFindings = {};
for (const [rel, rules] of Object.entries(findings)) {
  for (const [rule, lines] of Object.entries(rules)) {
    const max = allow.findings[rel] && allow.findings[rel][rule];
    if (max === undefined || lines.length > max) {
      violations.push(`${rel}:${lines.join(',')} ${rule}: ${lines.length} finding(s), allowed ${max || 0}`);
    } else if (lines.length < max) {
      violations.push(`${rel} ${rule}: allow list says ${max}, only ${lines.length} left - lower it (--update)`);
    }
    if (max !== undefined) (nextFindings[rel] = nextFindings[rel] || {})[rule] = Math.min(max, lines.length);
  }
}
for (const [rel, rules] of Object.entries(allow.findings)) {
  for (const rule of Object.keys(rules)) {
    if (!(findings[rel] && findings[rel][rule])) violations.push(`${rel} ${rule}: no finding left - remove it from the allow list (--update)`);
  }
}
const nextComments = allow.comments.filter((entry) => commentLines[entry]);
for (const entry of allow.comments) {
  if (!commentLines[entry]) violations.push(`${entry}: comments are clean - remove it from the comment allow list (--update)`);
}

if (REPORT) {
  console.log('== content findings (file: rule x count)');
  for (const [rel, rules] of Object.entries(findings)) {
    console.log(`${rel}: ${Object.entries(rules).map(([r, l]) => `${r} x${l.length} (lines ${l.join(',')})`).join('; ')}`);
  }
  console.log('== non-ASCII comment lines per directory');
  for (const [k, n] of Object.entries(commentLines).sort((a, b) => b[1] - a[1])) console.log(`${String(n).padStart(5)}  ${k}`);
}

if (UPDATE) {
  const out = { comments: nextComments, findings: nextFindings };
  fs.writeFileSync(ALLOW_FILE, `${JSON.stringify(out, null, 1)}\n`);
  console.log(`oss-hygiene: allow list rewritten (${nextComments.length} comment entries, ${Object.keys(nextFindings).length} files with findings)`);
  process.exit(0);
}

if (violations.length) {
  console.error(`FAIL oss-hygiene: ${violations.length} violation(s)`);
  for (const v of violations) console.error(`  ${v}`);
  process.exit(1);
}
const allowedCount = Object.values(allow.findings).reduce((n, r) => n + Object.values(r).reduce((a, b) => a + b, 0), 0);
console.log(`PASS oss-hygiene: ${files.length} files clean (${allowedCount} known findings and ${allow.comments.length} unconverted comment entries on the allow list)`);
