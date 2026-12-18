// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Shared helpers of the Community export tooling (export.cjs, gen-ee-pending.cjs, guard.cjs, license-header.cjs).
// Everything here is deterministic: file lists are sorted bytewise, nothing depends on the clock or the machine.
const crypto = require('crypto');
const fs = require('fs');
const path = require('path');
const { execFileSync } = require('child_process');

// QS_OSS_REPO / QS_OSS_DIR let the tests point the tooling at a throwaway repository and its own allow-list files.
const REPO = process.env.QS_OSS_REPO ? path.resolve(process.env.QS_OSS_REPO) : path.resolve(__dirname, '..', '..');
const OSS_DIR = process.env.QS_OSS_DIR ? path.resolve(process.env.QS_OSS_DIR) : __dirname;

/** Sorted (bytewise) list of the files git tracks, relative to the repository root. Quoted names (non-ASCII) are decoded by -z. */
function trackedFiles(repo = REPO) {
  const out = execFileSync('git', ['ls-files', '-z'], { cwd: repo, maxBuffer: 256 << 20 }).toString('utf8');
  return sortBytes(out.split('\0').filter(Boolean));
}

function sortBytes(list) {
  return [...list].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
}

/**
 * Glob to RegExp. `**` matches any number of path segments, `*` anything within one segment, `?` one character.
 * A pattern ending in `/` means the whole directory. A pattern without `/` matches that name at any depth (like .gitignore).
 */
function globToRegExp(pattern) {
  let p = pattern.trim();
  let anchored = false;
  if (p.startsWith('/')) { anchored = true; p = p.slice(1); }
  const anywhere = !anchored && (!p.includes('/') || (p.endsWith('/') && p.indexOf('/') === p.length - 1));
  if (p.endsWith('/')) p += '**';
  let re = '';
  for (let i = 0; i < p.length; i++) {
    const c = p[i];
    if (c === '*') {
      if (p[i + 1] === '*') {
        i++;
        if (p[i + 1] === '/') { i++; re += '(?:.*/)?'; } else re += '.*';
      } else re += '[^/]*';
    } else if (c === '?') re += '[^/]';
    else re += c.replace(/[.+^${}()|[\]\\]/g, '\\$&');
  }
  return new RegExp(anywhere ? `^(?:.*/)?${re}$` : `^${re}$`);
}

/** Reads an allow-list file: `#` comments, blank lines, `!pattern` = deny. Returns { allow: [{pattern,re}], deny: [...] }. */
function readPatternFile(file) {
  const allow = [];
  const deny = [];
  for (const raw of fs.readFileSync(file, 'utf8').split('\n')) {
    const line = raw.replace(/\s+#.*$/, '').trim();
    if (!line || line.startsWith('#')) continue;
    if (line.startsWith('!')) deny.push({ pattern: line.slice(1), re: globToRegExp(line.slice(1)) });
    else allow.push({ pattern: line, re: globToRegExp(line) });
  }
  return { allow, deny };
}

/** A file is exported iff some allow pattern matches and no deny pattern does. */
function selectFiles(files, rules) {
  return files.filter((f) => rules.allow.some((r) => r.re.test(f)) && !rules.deny.some((r) => r.re.test(f)));
}

/**
 * Evaluates a Go build constraint with `ee` = false. Returns true when SOME assignment of the other tags (linux, windows, cgo, ...) satisfies it,
 * i.e. the file can build without the ee tag; false when it builds only with `ee` (such a file is Enterprise-only).
 */
function goBuildAllowsWithoutEE(expr) {
  const toks = expr.match(/\|\||&&|!|\(|\)|[A-Za-z0-9_.]+/g) || [];
  const tags = [...new Set(toks.filter((t) => /^[A-Za-z0-9_.]+$/.test(t) && t !== 'ee'))];
  if (tags.length > 12) return true; // implausible; do not mis-classify
  for (let mask = 0; mask < (1 << tags.length); mask++) {
    const val = (t) => (t === 'ee' ? false : !!(mask & (1 << tags.indexOf(t))));
    let i = 0;
    const parseOr = () => { let v = parseAnd(); while (toks[i] === '||') { i++; const r = parseAnd(); v = v || r; } return v; };
    const parseAnd = () => { let v = parseNot(); while (toks[i] === '&&') { i++; const r = parseNot(); v = v && r; } return v; };
    const parseNot = () => {
      if (toks[i] === '!') { i++; return !parseNot(); }
      if (toks[i] === '(') { i++; const v = parseOr(); i++; return v; }
      return val(toks[i++]);
    };
    if (parseOr()) return true;
  }
  return false;
}

/** True when a Go file is Enterprise-only: name ends in _ee.go / _ee_test.go, or its build constraint needs the `ee` tag. */
function isEEFile(rel, text) {
  if (/(^|\/)ee\//.test(rel)) return true;
  if (/_ee(_test)?\.go$/.test(rel)) return true;
  if (!rel.endsWith('.go') || typeof text !== 'string') return false;
  const head = text.slice(0, 2048);
  const stop = head.search(/^package\s/m);
  const header = stop >= 0 ? head.slice(0, stop) : head;
  for (const m of header.matchAll(/^\/\/go:build\s+(.+)$/gm)) {
    if (!goBuildAllowsWithoutEE(m[1])) return true;
  }
  for (const m of header.matchAll(/^\/\/\s*\+build\s+(.+)$/gm)) {
    const terms = m[1].trim().split(/\s+/);
    if (terms.length && terms.every((t) => t === 'ee')) return true;
  }
  return false;
}

function sha256(buf) { return crypto.createHash('sha256').update(buf).digest('hex'); }

function walkDir(dir, out = [], base = dir) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => (a.name < b.name ? -1 : 1))) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walkDir(p, out, base);
    else if (e.isFile()) out.push(path.relative(base, p).split(path.sep).join('/'));
  }
  return out;
}

module.exports = { REPO, OSS_DIR, trackedFiles, sortBytes, globToRegExp, readPatternFile, selectFiles, goBuildAllowsWithoutEE, isEEFile, sha256, walkDir };
