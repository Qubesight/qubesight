// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Full-screen layer scan (fixed + inset-0 / inset-x-0 / inset-y-0: modal backdrop, drawer).
 *
 * Tailwind's `space-y-*` / `space-x-*` classes give top/left margin to the children of a container other than the first
 * (`.space-y-4 > :not([hidden]) ~ :not([hidden]) { margin-top: 1rem }`). When a modal is rendered inside such a container the `fixed inset-0`
 * layer also gets this margin and shifts down 1rem: the backdrop darkens but a light strip is left at the top of the screen. The guard is
 * in globals.css (the margin of full-screen layers under space-* is reset); this script
 *   - checks that the guard is present in globals.css,
 *   - lists the layers and shows which of them are rendered inside a space-* container (in the same component or where the component is used).
 * Usage: node scripts/overlay-spacing-audit.cjs [--fail]   (--fail: exit code 1 if the guard is missing)
 */
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const UI = path.resolve(__dirname, '..');
const SRC = path.join(UI, 'src');
const OVERLAY = /(^|\s)fixed(\s|$)/;
const EDGE = /(^|\s)inset-(0|x-0|y-0)(\s|$)/;
const SPACE = /(^|\s)space-[xy]-/;
// Components that render their children inside a space-* container ({children} is invisible in JSX): PageShell renders every page's content inside `p-5 space-y-4`.
const SPACE_COMPONENTS = new Set(['PageShell']);
const spaced = (el) => SPACE.test(classText(opening(el).attributes)) || SPACE_COMPONENTS.has(tagName(el));

function files(dir) {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...files(p));
    else if (e.name.endsWith('.tsx')) out.push(p);
  }
  return out;
}

// Plain text inside className (strings, templates and strings inside expressions are joined).
function classText(attrs) {
  for (const a of attrs.properties) {
    if (!ts.isJsxAttribute(a) || a.name.getText() !== 'className' || !a.initializer) continue;
    const parts = [];
    const walk = (n) => {
      if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) parts.push(n.text);
      else if (ts.isTemplateExpression(n)) {
        parts.push(n.head.text);
        n.templateSpans.forEach((s) => { walk(s.expression); parts.push(s.literal.text); });
      } else ts.forEachChild(n, walk);
    };
    walk(a.initializer);
    return parts.join(' ');
  }
  return '';
}

const opening = (n) => (ts.isJsxElement(n) ? n.openingElement : ts.isJsxSelfClosingElement(n) ? n : null);
const tagName = (n) => opening(n)?.tagName.getText() || '';

// The node's nearest JSX ancestor (fragments and conditional expressions are skipped); stops at a component boundary (function).
function jsxAncestor(node) {
  for (let p = node.parent; p; p = p.parent) {
    if (ts.isCallExpression(p) && /createPortal$/.test(p.expression.getText())) return { portal: true };
    if (ts.isJsxElement(p) || ts.isJsxSelfClosingElement(p)) {
      if (tagName(p) === '' || tagName(p) === 'React.Fragment') continue;
      return { el: p };
    }
    if ((ts.isFunctionDeclaration(p) || ts.isArrowFunction(p) || ts.isFunctionExpression(p)) && !isInlineCallback(p)) return { boundary: p };
  }
  return {};
}

// Callbacks inside JSX such as .map(...) are not a component boundary.
function isInlineCallback(fn) {
  for (let p = fn.parent; p; p = p.parent) {
    if (ts.isJsxExpression(p)) return true;
    if (ts.isFunctionDeclaration(p) || ts.isVariableStatement(p) || ts.isSourceFile(p)) return false;
  }
  return false;
}

function componentName(fn) {
  if (ts.isFunctionDeclaration(fn) && fn.name) return fn.name.text;
  for (let p = fn.parent; p; p = p.parent) {
    if (ts.isVariableDeclaration(p) && ts.isIdentifier(p.name)) return p.name.text;
    if (ts.isSourceFile(p)) break;
  }
  return '';
}

const overlays = [];
const usages = new Map(); // component name -> [{file, line, space}]
const sources = files(SRC).map((f) => ({ f, sf: ts.createSourceFile(f, fs.readFileSync(f, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX) }));
for (const { f, sf } of sources) {
  const visit = (n) => {
    const o = opening(n);
    if (o) {
      const cls = classText(o.attributes);
      const rel = path.relative(UI, f);
      const line = sf.getLineAndCharacterOfPosition(n.getStart()).line + 1;
      const anc = jsxAncestor(n);
      if (OVERLAY.test(cls) && EDGE.test(cls)) {
        overlays.push({ file: rel, line, portal: !!anc.portal, space: anc.el ? spaced(anc.el) : false,
          component: anc.boundary ? componentName(anc.boundary) : '' });
      }
      const name = tagName(n);
      if (/^[A-Z]/.test(name)) {
        const list = usages.get(name) || [];
        // If the use is at the component's root (fragment or bare return) its children land where the component is rendered: the chain is followed upward.
        list.push({ file: rel, line, space: anc.el ? spaced(anc.el) : false, up: anc.boundary ? componentName(anc.boundary) : '' });
        usages.set(name, list);
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
}

const css = fs.readFileSync(path.join(SRC, 'app', 'globals.css'), 'utf8');
const guarded = /qs-overlay-spacing/.test(css);
let direct = 0;
let viaUsage = 0;
// spacedUses: uses where the component lands in a space-* container (along the chain, at most 5 steps).
function spacedUses(comp, depth = 0, seen = new Set()) {
  if (!comp || depth > 5 || seen.has(comp)) return [];
  seen.add(comp);
  const out = [];
  for (const u of usages.get(comp) || []) {
    if (u.space) out.push(`${u.file}:${u.line}`);
    else if (u.up) out.push(...spacedUses(u.up, depth + 1, seen).map((x) => `${u.file}:${u.line} → ${x}`));
  }
  return out;
}
for (const o of overlays) {
  const uses = spacedUses(o.component);
  const flag = o.portal ? 'portal' : o.space ? 'SPACE (aynı bileşen)' : uses.length ? `SPACE (kullanım: ${uses.slice(0, 4).join(', ')}${uses.length > 4 ? ` +${uses.length - 4}` : ''})` : '-';
  if (!o.portal && o.space) direct++;
  else if (!o.portal && uses.length) viaUsage++;
  console.log(`${o.file}:${o.line}${o.component ? ` <${o.component}>` : ''} — ${flag}`);
}
console.log(`\n${overlays.length} tam ekran katman; space-* kapsayıcı içinde: ${direct} doğrudan, ${viaUsage} kullanıldığı yerde. globals.css koruması: ${guarded ? 'var' : 'YOK'}`);
if (process.argv.includes('--fail') && !guarded) process.exit(1);
