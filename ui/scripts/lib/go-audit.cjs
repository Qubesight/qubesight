// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Reads the self-audit calls of the Go server sources (monorepo only, see monorepo.cjs) so UI tests can check that every action code and
// every target type the server writes has a TR/EN label. Only literal arguments are collected; a value computed at run time is not seen.
const fs = require('fs');
const path = require('path');
const { repoPath } = require('./monorepo.cjs');

function goFiles(dir) {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...goFiles(p));
    else if (e.name.endsWith('.go') && !e.name.endsWith('_test.go')) out.push(p);
  }
  return out;
}

/** Top-level arguments of the call whose "(" is at src[open]; strings and nested brackets are skipped. */
function callArgs(src, open) {
  const args = [];
  let depth = 0;
  let cur = '';
  for (let i = open; i < src.length; i++) {
    const c = src[i];
    if (c === '"' || c === '`') {
      const end = c === '"' ? /(?<!\\)"/g : /`/g;
      end.lastIndex = i + 1;
      const m = end.exec(src);
      if (!m) break;
      cur += src.slice(i, m.index + 1);
      i = m.index;
      continue;
    }
    if (c === '(' || c === '{' || c === '[') {
      depth++;
      if (depth === 1) continue;
    } else if (c === ')' || c === '}' || c === ']') {
      depth--;
      if (depth === 0) {
        args.push(cur.trim());
        return args;
      }
    } else if (c === ',' && depth === 1) {
      args.push(cur.trim());
      cur = '';
      continue;
    }
    cur += c;
  }
  return args;
}

const lit = (s) => (/^"([a-z0-9_]+)"$/.exec(s || '') || [])[1];

// Audit helpers are found, not listed: a Go function or method that has an `action` or `targetType` parameter and whose body builds an
// AuditEvent or calls another helper (to a fixed point), plus func-typed fields/variables with `outcome` and `targetType` parameters
// (wrappers such as PolicyManager.audit), plus closures bound to a local name (audit := func(r, action, target string, ...) {...}). The
// literal passed at that parameter's position is collected from every call; a local variable passed there contributes the literals
// assigned to it shortly before (act := "x"; if ... { act = "y" }; audit(r, act, ...)).
const DECL_RE = /\b(?:func\s*(?:\([^()]*\)\s*)?(\w+)|(\w+)\s+func|(\w+)\s*:?=\s*func)\s*\(/g;
const OUTCOMES = new Set(['success', 'failure', 'denied', 'partial']);

/** Parameter names of a Go parameter list ("r *http.Request, category, action string, n int") in order. */
function paramNames(parts) {
  return parts.map((p) => (p.split(/\s+/).filter(Boolean)[0] || '').replace(/\.\.\.$/, '')).filter(Boolean);
}

/** Text of the block whose "{" is the first one at or after `from` (strings are not special-cased; good enough for Go bodies). */
function blockAt(src, from) {
  const open = src.indexOf('{', from);
  if (open < 0) return '';
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(open, i + 1);
  }
  return '';
}

/** name -> [{ args, action, target, cat, outcome }] for every audit helper under cmd/. */
function deriveHelpers(files) {
  const decls = [];
  for (const f of files) {
    const src = fs.readFileSync(f, 'utf8');
    DECL_RE.lastIndex = 0;
    let m;
    while ((m = DECL_RE.exec(src))) {
      const name = m[1] || m[2] || m[3];
      const open = m.index + m[0].length - 1;
      const names = paramNames(callArgs(src, open));
      const sig = { args: names.length, action: names.indexOf('action'), target: names.indexOf('targetType'), cat: names.indexOf('category'), outcome: names.indexOf('outcome') };
      if (sig.action < 0 && sig.target < 0) continue;
      let body = null;
      if (m[1] || m[3]) {
        // Closing ")" of the parameter list, then the result list, then the body.
        let depth = 0;
        let i = open;
        for (; i < src.length; i++) {
          if (src[i] === '(') depth++;
          else if (src[i] === ')' && --depth === 0) break;
        }
        const rest = src.slice(i + 1, i + 200);
        const brace = rest.indexOf('{');
        const nl = rest.indexOf('\n');
        body = brace >= 0 && (nl < 0 || brace < nl) ? blockAt(src, i + 1) : '';
      }
      if (body) {
        // Only a parameter handed on unchanged keeps its literal ("alert_"+action writes another code).
        const passed = (p) => new RegExp(`(?:[(,]\\s*${p}\\s*[,)]|\\b(?:Action|TargetType):\\s*${p}\\b)`).test(body);
        if (sig.action >= 0 && !passed('action')) sig.action = -1;
        if (sig.target >= 0 && !passed('targetType')) sig.target = -1;
        if (sig.action < 0 && sig.target < 0) continue;
      }
      decls.push({ name, sig, body });
    }
  }
  const helpers = new Map();
  const add = (d) => {
    const list = helpers.get(d.name) || [];
    if (list.some((x) => JSON.stringify(x) === JSON.stringify(d.sig))) return false;
    list.push(d.sig);
    helpers.set(d.name, list);
    return true;
  };
  for (const d of decls) if (d.body === null && d.sig.target >= 0 && d.sig.outcome >= 0) add(d);
  for (let changed = true; changed; ) {
    changed = false;
    const callRe = helpers.size ? new RegExp(`\\b(?:${[...helpers.keys()].join('|')})\\(`) : null;
    for (const d of decls) {
      if (!d.body) continue;
      if (/\bAuditEvent\{/.test(d.body) || (callRe && callRe.test(d.body))) changed = add(d) || changed;
    }
  }
  return helpers;
}

/** The helper signature a call's arguments fit (arg count, and outcome literals where they are expected), or null. */
function fitSig(sigs, a) {
  const fits = [];
  for (const sig of sigs) {
    if (a.length !== sig.args) continue;
    const act = sig.action >= 0 ? lit(a[sig.action]) : undefined;
    const out = sig.outcome >= 0 ? lit(a[sig.outcome]) : undefined;
    if (act && OUTCOMES.has(act)) continue;
    if (out && !OUTCOMES.has(out)) continue;
    fits.push(sig);
  }
  // Same-named helpers of other types can share the arity: prefer the one whose action position holds a code, then a variable that
  // is not the request/context/writer.
  const at = (sig) => (sig.action >= 0 ? a[sig.action] || '' : '');
  return fits.find((sig) => lit(at(sig))) || fits.find((sig) => /^[a-z]\w*$/.test(at(sig)) && !['r', 'w', 'ctx', 'req'].includes(at(sig))) || fits[0] || null;
}

// Calls whose action is not a parameter named "action": person ticket actions act(path, action, run).
const HELPERS = [{ re: /\bact\(/g, action: 1, when: (a) => a.length === 3 && a[2].startsWith('func(') }];

const CAT_CONST = { AuditCatAuth: 'auth', AuditCatAccount: 'account', AuditCatConfig: 'config', AuditCatData: 'data', AuditCatExport: 'export',
  AuditCatAlert: 'alert', AuditCatNotify: 'notify', AuditCatBackup: 'backup', AuditCatIntegrity: 'integrity', AuditCatAccess: 'access',
  AuditCatSystem: 'system', AuditCatLicense: 'license', AuditCatSensitive: 'sensitive' };

/** { actions: [{ action, category, file }], targetTypes: Set<string> } from cmd/ (Go, no tests). */
function goAudit() {
  const actions = [];
  const targetTypes = new Set();
  const files = goFiles(repoPath('cmd'));
  const derived = deriveHelpers(files);
  const callRe = new RegExp(`(?<![\\w])(?:\\.)?(${[...derived.keys()].join('|')})\\(`, 'g');
  for (const f of files) {
    const src = fs.readFileSync(f, 'utf8');
    const rel = path.relative(repoPath('.'), f);
    const catOf = (s) => CAT_CONST[(s || '').replace(/^(?:api|auth)\./, '')] || lit(s) || '';
    callRe.lastIndex = 0;
    let m;
    while ((m = callRe.exec(src))) {
      if (/func\s*(?:\([^()]*\)\s*)?$/.test(src.slice(Math.max(0, m.index - 60), m.index))) continue; // the declaration itself
      const a = callArgs(src, m.index + m[0].length - 1);
      const sig = fitSig(derived.get(m[1]) || [], a);
      if (sig) {
        const action = sig.action >= 0 ? lit(a[sig.action]) : undefined;
        if (action) actions.push({ action, category: sig.cat >= 0 ? catOf(a[sig.cat]) : '', file: rel });
        const v = sig.action >= 0 && /^[a-z]\w*$/.test(a[sig.action] || '') && a[sig.action] !== 'action' ? a[sig.action] : '';
        if (v) {
          const before = src.slice(Math.max(0, m.index - 1500), m.index);
          for (const am of before.matchAll(new RegExp(`\\b${v}\\s*:?=\\s*"([a-z0-9_]+)"`, 'g')))
            if (!OUTCOMES.has(am[1])) actions.push({ action: am[1], category: sig.cat >= 0 ? catOf(a[sig.cat]) : '', file: rel });
        }
        const tt = sig.target >= 0 ? lit(a[sig.target]) : undefined;
        if (tt) targetTypes.add(tt);
      }
    }
    for (const h of HELPERS) {
      h.re.lastIndex = 0;
      while ((m = h.re.exec(src))) {
        const a = callArgs(src, m.index + m[0].length - 1);
        if (h.when && !h.when(a)) continue;
        const action = lit(a[h.action]);
        if (action) actions.push({ action, category: '', file: rel });
      }
    }
    // Named action codes (const AuditActionRequestRefused = "request_refused").
    for (const m of src.matchAll(/\bAuditAction\w+\s*=\s*"([a-z0-9_]+)"/g)) actions.push({ action: m[1], category: '', file: rel });
    for (const m of src.matchAll(/TargetType:\s*"([a-z0-9_]+)"/g)) targetTypes.add(m[1]);
    for (const m of src.matchAll(/\bAction:\s*"([a-z0-9_]+)"(?!\s*\+)/g)) {
      // AuditEvent literals only (other structs have an Action field too).
      const before = src.slice(Math.max(0, m.index - 300), m.index);
      const open = before.lastIndexOf('AuditEvent{');
      if (open < 0 || before.slice(open).includes('}')) continue;
      const cm = /Category:\s*(AuditCat\w+)/.exec(before.slice(open));
      actions.push({ action: m[1], category: cm ? CAT_CONST[cm[1]] || '' : '', file: path.relative(repoPath('.'), f) });
    }
  }
  return { actions, targetTypes };
}

module.exports = { goAudit, callArgs, deriveHelpers, goFiles };
