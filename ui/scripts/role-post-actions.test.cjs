#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Writes a role is offered versus what the server lets that role do. For every role, the screens it can open are derived from the
// real navigation gates (lib/nav.ts: sidebar pages and hub tabs) and the import graph of the pages; on those screens every literal
// API write (POST/PUT/DELETE/PATCH) is compared with the server's answer for the role (fixtures/role-mutations.json, generated from the
// route table, auth.Decide and the handlers' requireRole lists by cmd/control-plane/internal/api/ui_role_mutations_test.go).
// A write the server refuses must be hidden or disabled for that role in the UI: each such (screen file, route) pair is listed in
// GUARDED with the role check that keeps it away, and the test checks that this check is in the file. A new button that sends a
// refused write on a screen the role can open fails here until it is gated (2.0.139 rc2: the auditor's "Build report").
// Usage: node scripts/role-post-actions.test.cjs [--list]   (--list prints every refused pair found, gated or not)
'use strict';
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const fixture = JSON.parse(fs.readFileSync(path.join(__dirname, 'fixtures', 'role-mutations.json'), 'utf8'));
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

// ---- load lib/nav.ts (icons faked) ----
const cache = new Map();
const stubs = { 'lucide-react': new Proxy({}, { get: () => () => null }) };
function resolveImport(id, from) {
  const base = id.startsWith('@/') ? path.join(src, id.slice(2)) : path.resolve(path.dirname(from), id);
  for (const cand of [base, `${base}.ts`, `${base}.tsx`, path.join(base, 'index.ts'), path.join(base, 'index.tsx')]) {
    if (fs.existsSync(cand) && fs.statSync(cand).isFile()) return cand;
  }
  return null;
}
function load(file) {
  if (cache.has(file)) return cache.get(file).exports;
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, esModuleInterop: true, jsx: ts.JsxEmit.ReactJSX } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.join(__dirname, '..'));
  cache.set(file, m);
  const orig = m.require.bind(m);
  m.require = (id) => (id in stubs ? stubs[id] : id.startsWith('@/') || id.startsWith('.') ? load(resolveImport(id, file)) : orig(id));
  m._compile(out, file);
  return m.exports;
}
const nav = load(path.join(src, 'lib', 'nav.ts'));
const ROLES = ['analyst', 'dba', 'auditor', 'access_manager'];

// ---- files and imports ----
function walk(dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.tsx?$/.test(e.name)) out.push(p);
  }
  return out;
}
const rel = (f) => path.relative(src, f).split(path.sep).join('/');
const text = new Map(walk(src).map((f) => [f, fs.readFileSync(f, 'utf8')]));

/** Imported files of a source, with the local names bound to each (static imports, lazyTab/dynamic(() => import(...)), re-exports). */
function importsOf(file) {
  const s = text.get(file);
  const out = [];
  const add = (spec, names) => {
    if (!spec.startsWith('@/') && !spec.startsWith('.')) return;
    const to = resolveImport(spec, file);
    if (to) out.push({ to, names });
  };
  for (const m of s.matchAll(/import\s+(type\s+)?([\s\S]*?)\s+from\s+['"]([^'"]+)['"]/g)) {
    if (m[1]) continue;
    const names = (m[2].match(/[A-Za-z_$][\w$]*/g) || []).filter((n) => n !== 'as' && n !== 'type');
    add(m[3], names);
  }
  for (const m of s.matchAll(/export\s+(?:\*|\{[^}]*\})\s+from\s+['"]([^'"]+)['"]/g)) add(m[1], []);
  const named = new Set();
  for (const m of s.matchAll(/(?:const|let)\s+([A-Z][\w$]*)\s*=\s*(?:lazyTab|dynamic|React\.lazy|lazy)\b[^;]*?import\(\s*['"]([^'"]+)['"]\s*\)/g)) {
    add(m[2], [m[1]]);
    named.add(m.index + m[0].lastIndexOf('import('));
  }
  for (const m of s.matchAll(/import\(\s*['"]([^'"]+)['"]\s*\)/g)) if (!named.has(m.index)) add(m[1], []);
  return out;
}

// ---- which page files a role can open, and which tab blocks inside them are closed to it ----
const pageOf = (href) => path.join(src, 'app', href === '/' ? '' : href.replace(/^\//, ''), 'page.tsx');
const allowAll = { hasCapability: () => true, hasGuardiumLive: true, hasGuardiumArchive: true };
function openPages(role) {
  const ctx = { ...allowAll, role };
  const pages = new Map(); // file -> { hub, closedTabs }
  for (const g of nav.NAV) {
    for (const leaf of g.items) {
      if (!nav.roleAllows(leaf, ctx)) continue;
      let closedTabs = [];
      if (leaf.hub) {
        const tabs = nav.HUB_TABS[leaf.hub];
        if (!tabs.some((x) => nav.roleAllows(x, ctx))) continue;
        closedTabs = tabs.filter((x) => !nav.roleAllows(x, ctx)).map((x) => x.id);
      }
      const f = pageOf(leaf.href);
      if (text.has(f)) pages.set(f, { closedTabs });
    }
  }
  // Pages outside the menu (account, licences, sign-in, public links): open to every signed-in role.
  const inNav = new Set(nav.NAV.flatMap((g) => g.items.map((x) => pageOf(x.href))));
  for (const f of text.keys()) if (/\/page\.tsx$/.test(f) && !inNav.has(f)) pages.set(f, { closedTabs: [] });
  return pages;
}

/** The JSX guarded by a tab test at `at`: the balanced "&& ( ... )" that follows it, or the rest of the line. */
function tabBlock(s, at) {
  const eol = (i) => { const n = s.indexOf('\n', i); return n < 0 ? s.length : n; };
  const amp = s.indexOf('&&', at);
  if (amp < 0 || amp > eol(at)) return [at, eol(at)];
  let i = amp + 2;
  while (/\s/.test(s[i])) i++;
  if (s[i] !== '(') return [at, eol(i)];
  for (let d = 0, j = i; j < s.length; j++) {
    if (s[j] === '(') d++;
    else if (s[j] === ')' && --d === 0) return [at, j + 1];
  }
  return [at, s.length];
}

/** Component names drawn only inside the JSX blocks of closed tabs ("hub.active === 'patch' && ..." / "tab === 'ai' && ..."). */
function namesOnlyInClosedTabs(file, closedTabs) {
  if (!closedTabs.length) return new Set();
  const s = text.get(file);
  const jsxNames = (chunk) => [...chunk.matchAll(/<([A-Z][\w$]*)/g)].map((m) => m[1]);
  const closed = new Set();
  let rest = s;
  for (const m of s.matchAll(/\b(?:hub\.active|active|tab)\s*===\s*'([\w-]+)'/g)) {
    if (!closedTabs.includes(m[1])) continue;
    const [a, b] = tabBlock(s, m.index);
    for (const n of jsxNames(s.slice(a, b))) closed.add(n);
    rest = rest.replace(s.slice(a, b), '');
  }
  const open = new Set(jsxNames(rest));
  return new Set([...closed].filter((n) => !open.has(n)));
}

function reachableFiles(role) {
  const seen = new Set();
  const stack = [];
  for (const [page, { closedTabs }] of openPages(role)) {
    const skip = namesOnlyInClosedTabs(page, closedTabs);
    const drawn = new Set([...text.get(page).matchAll(/<([A-Z][\w$]*)/g)].map((m) => m[1]));
    seen.add(page);
    for (const imp of importsOf(page)) {
      // Not followed when every component it brings that the page draws is drawn only in closed tabs (types and helpers do not count).
      const comps = imp.names.filter((n) => drawn.has(n));
      if (comps.length && comps.every((n) => skip.has(n))) continue;
      stack.push(imp.to);
    }
  }
  while (stack.length) {
    const f = stack.pop();
    if (seen.has(f) || !text.has(f)) continue;
    seen.add(f);
    for (const imp of importsOf(f)) stack.push(imp.to);
  }
  return seen;
}

// ---- API writes in a source file ----
const routes = fixture.routes.map((r) => ({ ...r, segs: r.path.split('/') }));
function matchRoutes(uiPath) {
  const segs = uiPath.split('?')[0].replace(/\/+$/, '').split('/');
  return routes.filter((r) => r.segs.length === segs.length && r.segs.every((x, i) => x === segs[i] || /^\{.*\}$/.test(x) || segs[i] === '*'));
}
const WRITE = /['"](POST|PUT|DELETE|PATCH)['"]/;
function writesOf(file) {
  const s = text.get(file);
  const out = [];
  for (const m of s.matchAll(/(['"`])(\/api\/v1\/[^'"`\s]*?)\1/g)) {
    // The query part (also one glued on as "${qs}") is not part of the route; a placeholder stands for one path segment.
    const raw = m[2].split('?')[0].replace(/([^/])\$\{[^}]*\}$/, '$1').replace(/\$\{[^}]*\}/g, '*').replace(/\*[^/]+/g, '*').replace(/[^/]+\*/g, '*');
    // The method is the nearest literal around the path: "apiCall('POST', '/api/...')" before it or "{ method: 'DELETE' }" after it.
    const before = s.slice(Math.max(0, m.index - 40), m.index);
    const after = s.slice(m.index + m[0].length, m.index + m[0].length + 260).split(/\n\s*\n|;\s*\n/)[0];
    const mb = before.match(/['"](POST|PUT|DELETE|PATCH|GET)['"]\s*,\s*$/);
    const ma = after.match(/method:\s*['"](POST|PUT|DELETE|PATCH|GET)['"]/);
    const method = mb ? mb[1] : ma ? ma[1] : null;
    if (method === 'GET') continue;
    for (const r of matchRoutes(raw)) {
      if (method ? r.method === method : !r.has_get) out.push({ method: r.method, path: r.path, line: s.slice(0, m.index).split('\n').length });
    }
  }
  return out;
}

// ---- screens that offer a write the server refuses, and the role check that hides it (see the fixture's header) ----
const GUARDED = require('./fixtures/role-post-guards.cjs');

const findings = [];
for (const role of ROLES) {
  for (const f of reachableFiles(role)) {
    if (!/\.tsx?$/.test(f)) continue;
    for (const w of writesOf(f)) {
      const r = fixture.routes.find((x) => x.method === w.method && x.path === w.path);
      if (!r || !r.refused.includes(role)) continue;
      findings.push({ role, file: rel(f), ...w, key: `${rel(f)} ${w.method} ${w.path}` });
    }
  }
}

if (process.argv.includes('--list')) {
  for (const x of findings.sort((a, b) => a.key.localeCompare(b.key) || a.role.localeCompare(b.role))) console.log(`${x.role.padEnd(15)} ${x.key}:${x.line}`);
}

test('the fixture comes from the server and lists the known refusals', () => {
  assert.ok(fixture.routes.length > 100, 'too few routes in role-mutations.json');
  const ask = fixture.routes.find((r) => r.method === 'POST' && r.path === '/api/v1/analysis/ask');
  assert.ok(ask && ask.refused.includes('auditor'), 'POST /api/v1/analysis/ask must be refused to the auditor');
});

test('screens follow the role gates: the analyst opens Create with AI but not System -> Updates; the auditor not Create with AI', () => {
  const an = reachableFiles('analyst');
  assert.ok(an.has(path.join(src, 'components/reports/AIReportBuilder.tsx')));
  assert.ok(!an.has(path.join(src, 'components/settings/PatchManagementView.tsx')));
  assert.ok(!reachableFiles('auditor').has(path.join(src, 'components/reports/AIReportBuilder.tsx')));
});

test('a write the server refuses to a role is gated in the UI on every screen that role can open', () => {
  const bad = [];
  for (const x of findings) {
    const g = GUARDED[x.file];
    if (!g || !g.routes.includes(`${x.method} ${x.path}`)) bad.push(`${x.role}: ${x.key}:${x.line} is not reviewed (hide or disable it for the role, then list it in fixtures/role-post-guards.cjs)`);
  }
  for (const [file, g] of Object.entries(GUARDED)) {
    assert.ok(g.guards.length > 0, `${file}: no guard`);
    for (const gd of g.guards) {
      const where = path.join(src, gd.in || file);
      if (!text.has(where) || !gd.re.test(text.get(where))) bad.push(`${file}: the check ${gd.re} is no longer in ${gd.in || file}`);
    }
  }
  assert.deepStrictEqual([...new Set(bad)], []);
});

test('every listed write is still sent from its file and still refused to someone (no stale entries)', () => {
  const found = new Set(findings.map((x) => `${x.file} ${x.method} ${x.path}`));
  const stale = Object.entries(GUARDED).flatMap(([file, g]) => g.routes.filter((r) => !found.has(`${file} ${r}`)).map((r) => `${file} ${r}`));
  assert.deepStrictEqual(stale, []);
});

console.log(`${passed} passed`);
