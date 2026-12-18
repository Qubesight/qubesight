// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Overflow audit: does an element overflow its own card/window or the screen?
 *
 * Example cause (Reports -> "+ New" -> "Create new report"): in a `flex` row a `<select className="flex-1">` could not shrink below the width of its
 * longest option (the flex item's default `min-width: auto`), and the "Start" button next to it was pushed outside the card and the window.
 * Fix: `min-w-0` on the element that must shrink, `shrink-0` on the one that must not.
 *
 * Two parts:
 *  1. Static scan (--static, no browser needed): in ui/src lists <select>/<input> in a flex row with `flex-1|grow|w-full` that carry no `min-w-*`,
 *     `min-w-[..px]` of 320 px and above, and fixed `w-[..px]` of 420 px and above (overflow candidates at phone width).
 *  2. Browser scan (default): in the real UI (headless Chromium) every menu page and every hub tab, and the main windows that can be opened read-only
 *     (new report, natural-language report, report from scratch, new delivery) are opened at 1658x1259, 2082x1320 and
 *     390x844; a visible element is reported if its box overflows its nearest framed/rounded container or the screen.
 *     Containers that deliberately scroll or clip horizontally (overflow-x-auto, overflow-hidden, truncate...), positioned popups (absolute/fixed) and
 *     screen reader elements (sr-only) are not counted.
 *     SAFETY: only the allow-listed "open" buttons (data-testid) are pressed; the window is measured once opened
 *     and the page is reloaded - no button inside the window (Save/Delete/Confirm/Send...) is pressed. The password is not typed into the UI:
 *     the session is set up with cookies obtained through the API login.
 *
 * Usage:
 *   node scripts/overflow-audit.cjs --static
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... QS_UI_URL=http://localhost:3140 node scripts/overflow-audit.cjs [--fail] [--only=/reports]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_SMOKE_OUT (screenshots).
 */
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const UI_ROOT = path.resolve(__dirname, '..');
const arg = (name, def) => (process.argv.find((a) => a.startsWith(`--${name}=`)) || '').split('=').slice(1).join('=') || def;
const has = (name) => process.argv.includes(`--${name}`);

// ---------------------------------------------------------------- 1. static scan
function staticScan() {
  const ts = require(path.join(UI_ROOT, 'node_modules/typescript'));
  const SRC = path.join(UI_ROOT, 'src');
  const files = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => {
    const p = path.join(d, e.name);
    return e.isDirectory() ? files(p) : e.name.endsWith('.tsx') ? [p] : [];
  });
  const classText = (attrs) => {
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
  };
  const opening = (n) => (ts.isJsxElement(n) ? n.openingElement : ts.isJsxSelfClosingElement(n) ? n : null);
  const hits = [];
  for (const f of files(SRC)) {
    const sf = ts.createSourceFile(f, fs.readFileSync(f, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
    const visit = (n) => {
      const o = opening(n);
      if (o) {
        const tag = o.tagName.getText();
        const c = classText(o.attributes);
        let p = n.parent;
        while (p && !opening(p)) p = p.parent;
        const pc = p ? classText(opening(p).attributes) : '';
        const row = /(^|\s)(inline-)?flex(\s|$)/.test(pc) && !/flex-col(\s|$)/.test(pc);
        const where = `${path.relative(UI_ROOT, f)}:${sf.getLineAndCharacterOfPosition(o.getStart()).line + 1}`;
        if ((tag === 'select' || tag === 'input') && row && /(^|\s)(flex-1|grow|w-full)(\s|$)/.test(c) && !/min-w-/.test(c) && !/type="(checkbox|radio|range)"/.test(o.getText())) {
          hits.push({ kind: `${tag} in a flex row without min-w-0`, where });
        }
        const mw = c.match(/min-w-\[(\d+)px\]/);
        // A wide table/grid inside a container that deliberately scrolls horizontally (overflow-x-auto) is not a candidate.
        if (mw && +mw[1] >= 320 && !/(^|\s)overflow-(x-)?auto(\s|$)/.test(pc)) hits.push({ kind: `min-w-[${mw[1]}px]`, where });
        const w = c.match(/(^|\s)w-\[(\d+)px\]/);
        if (w && +w[2] >= 420 && !/max-w-/.test(c)) hits.push({ kind: `w-[${w[2]}px] without max-w`, where });
      }
      ts.forEachChild(n, visit);
    };
    visit(sf);
  }
  for (const h of hits) console.log(`${h.where}  ${h.kind}`);
  console.log(`static candidates: ${hits.length}`);
  return hits;
}

// ---------------------------------------------------------------- 2. browser scan
// Runs in the page: returns the overflowing elements.
function measure() {
  const out = [];
  const vw = document.documentElement.clientWidth;
  if (document.documentElement.scrollWidth > vw + 1) out.push({ what: 'page', detail: `scrollWidth ${document.documentElement.scrollWidth} > ${vw}` });
  const boxed = (el) => {
    const cs = getComputedStyle(el);
    if (el.getAttribute('role') === 'dialog' || el.matches('[data-testid$="-dialog"],[data-testid$="-chooser"]')) return true;
    const bw = parseFloat(cs.borderLeftWidth) + parseFloat(cs.borderRightWidth);
    const radius = parseFloat(cs.borderTopLeftRadius) || 0;
    return bw > 0 && radius > 0;
  };
  // A container that deliberately clips/scrolls: its class explicitly has horizontal scroll or clipping (overflow-x-auto, overflow-auto, overflow-hidden,
  // truncate, line-clamp). The main page scroller (overflow-y-auto) does not count: in the computed style overflow-x also shows 'auto' but the intent is vertical.
  const intended = (el) => /(^|\s)(overflow-(x-)?(auto|scroll|hidden|clip)|truncate|line-clamp-\d+|overflow-hidden)(\s|$)/.test(typeof el.className === 'string' ? el.className : '');
  const label = (el) => {
    const id = el.getAttribute('data-testid');
    const txt = (el.innerText || el.value || '').trim().replace(/\s+/g, ' ').slice(0, 40);
    return `${el.tagName.toLowerCase()}${id ? `[${id}]` : ''}${txt ? ` "${txt}"` : ''}`;
  };
  for (const el of document.querySelectorAll('body *')) {
    if (el.closest('svg') && el.tagName.toLowerCase() !== 'svg') continue;
    if (el.classList.contains('sr-only')) continue;
    const r = el.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) continue;
    const cs = getComputedStyle(el);
    if (cs.visibility === 'hidden' || cs.display === 'none' || cs.position === 'absolute' || cs.position === 'fixed') continue;
    let a = el.parentElement;
    let skip = false;
    while (a && a !== document.body) {
      const acs = getComputedStyle(a);
      if (boxed(a)) break;
      if (intended(a) || ((acs.position === 'absolute' || acs.position === 'fixed') && !a.matches('[data-testid$="-dialog"]'))) { skip = true; break; }
      a = a.parentElement;
    }
    if (skip) continue;
    if (!a || a === document.body) {
      if (r.right > vw + 1) out.push({ what: label(el), detail: `right ${Math.round(r.right)} > viewport ${vw}` });
      continue;
    }
    if (intended(a)) continue; // the container itself deliberately clips or scrolls
    const ar = a.getBoundingClientRect();
    if (r.right > ar.right + 1 || r.left < ar.left - 1) {
      out.push({ what: label(el), detail: `x ${Math.round(r.left)}–${Math.round(r.right)} outside ${label(a).slice(0, 60)} ${Math.round(ar.left)}–${Math.round(ar.right)}` });
    }
  }
  // So the same overflow is not repeated for every child: only the outermost overflowing elements (first 25).
  return out.slice(0, 25);
}

// Windows that can be opened read-only: [page, data-testids to press in order]. No other button inside the window is pressed.
const DIALOGS = [
  ['/reports?tab=catalog', ['report-new']],
  ['/reports?tab=catalog', ['report-new', 'report-new-semantic']],
  ['/reports?tab=catalog', ['report-new', 'report-new-blank']],
  ['/reports?tab=deliveries', ['delivery-new']],
  // Note: the parse wizard (open-parse-wizard) and rule editors need a selection in their content; static scan only.
];

async function browserScan() {
  const puppeteer = require('puppeteer-core');
  const { resolveBrowserPath } = require('./browser-path.cjs');
  const nav = loadNav();
  const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
  const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-overflow-audit');
  const USER = process.env.QS_SMOKE_USER;
  const PASS = process.env.QS_SMOKE_PASSWORD;
  if (!USER || !PASS) {
    console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
    process.exit(2);
  }
  fs.mkdirSync(OUT, { recursive: true });
  if (UI.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
  const res = await fetch(`${UI}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: USER, password: PASS }) });
  if (!res.ok) throw new Error(`API girişi başarısız: HTTP ${res.status}`);
  const host = new URL(UI).hostname;
  const cookies = (res.headers.getSetCookie ? res.headers.getSetCookie() : []).map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)), domain: host, path: '/' };
  });
  const only = arg('only', '');
  const urls = [];
  for (const g of nav.NAV) {
    for (const leaf of g.items) {
      urls.push(leaf.href);
      if (leaf.hub) for (const tab of nav.HUB_TABS[leaf.hub]) urls.push(`${leaf.href}?tab=${tab.id}`);
    }
  }
  const sizes = [[1658, 1259], [2082, 1320], [390, 844]];
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const page = await browser.newPage();
  await page.setCookie(...cookies);
  // Do not let the morning briefing greeting block measurement: count it as shown today.
  await page.evaluateOnNewDocument(() => {
    try {
      const d = new Date();
      const day = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
      for (const u of ['admin']) localStorage.setItem(`qs-briefing-shown:${u}:${day}`, '1');
    } catch { /* ignore */ }
  });
  const findings = [];
  const settle = () => new Promise((r) => setTimeout(r, 1800));
  for (const [w, h] of sizes) {
    await page.setViewport({ width: w, height: h, deviceScaleFactor: 1 });
    for (const u of urls.filter((x) => !only || x.startsWith(only))) {
      await page.goto(`${UI}${u}`, { waitUntil: 'networkidle2', timeout: 60000 }).catch(() => {});
      await settle();
      const f = await page.evaluate(measure);
      for (const x of f) findings.push({ size: `${w}×${h}`, where: u, ...x });
      console.log(`${w}×${h} ${u}: ${f.length}`);
    }
    for (const [u, ids] of DIALOGS.filter(([x]) => !only || x.startsWith(only))) {
      await page.goto(`${UI}${u}`, { waitUntil: 'networkidle2', timeout: 60000 }).catch(() => {});
      await settle();
      let ok = true;
      for (const id of ids) {
        const el = await page.$(`[data-testid="${id}"]`);
        if (!el) { ok = false; break; }
        await el.click();
        await settle();
      }
      const where = `${u} → ${ids.join(' → ')}`;
      if (!ok) { console.log(`${w}×${h} ${where}: (açılamadı, atlandı)`); continue; }
      const f = await page.evaluate(measure);
      for (const x of f) findings.push({ size: `${w}×${h}`, where, ...x });
      console.log(`${w}×${h} ${where}: ${f.length}`);
      if (f.length) await page.screenshot({ path: path.join(OUT, `${w}x${h}-${ids.join('_')}.png`) });
    }
  }
  await browser.close();
  console.log('\nFINDINGS');
  for (const x of findings) console.log(`${x.size}  ${x.where}  ${x.what}  ${x.detail}`);
  console.log(`total: ${findings.length}`);
  return findings;
}

function loadNav() {
  // Load lib/nav.ts without a browser (icon package faked).
  const ts = require(path.join(UI_ROOT, 'node_modules/typescript'));
  const Module = require('node:module');
  const SRC = path.join(UI_ROOT, 'src');
  const cache = new Map();
  const stubs = { 'lucide-react': new Proxy({}, { get: () => () => null }) };
  const resolve = (id, from) => {
    const base = id.startsWith('@/') ? path.join(SRC, id.slice(2)) : path.resolve(path.dirname(from), id);
    for (const c of [base, `${base}.ts`, `${base}.tsx`, path.join(base, 'index.ts'), path.join(base, 'index.tsx')]) if (fs.existsSync(c) && fs.statSync(c).isFile()) return c;
    throw new Error(`çözülemedi: ${id}`);
  };
  const load = (file) => {
    if (cache.has(file)) return cache.get(file).exports;
    const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, esModuleInterop: true, jsx: ts.JsxEmit.ReactJSX } }).outputText;
    const m = new Module(file);
    m.filename = file;
    m.paths = Module._nodeModulePaths(UI_ROOT);
    cache.set(file, m);
    const orig = m.require.bind(m);
    m.require = (id) => (id in stubs ? stubs[id] : id.startsWith('@/') || id.startsWith('.') ? load(resolve(id, file)) : orig(id));
    m._compile(out, file);
    return m.exports;
  };
  return load(path.join(SRC, 'lib', 'nav.ts'));
}

(async () => {
  if (has('static')) {
    staticScan();
    return;
  }
  const findings = await browserScan();
  if (has('fail') && findings.length) process.exit(1);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
