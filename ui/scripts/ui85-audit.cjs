#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/*
 * UI 85 rubric audit (docs/ux/UI_85_STANDARD.md, R3/R4/R7/R8): loads each page headless and measures what both the author and the
 * reviewer score by hand, so the numbers are the same for both.
 *
 * Per page it reports:
 *   words        visible words in the first view (viewport), table cell data, code values (code/kbd/samp/pre) and `[data-code-block]` regions excluded
 *   longSent     visible sentences with >= 12 words outside table cells, code values/blocks, dialogs, alerts/status lines and empty states
 *   dots         " \u00b7 " (middle dot) separators in visible text (whole page, table cells included: a dot-chain in a cell is still a dot-chain)
 *   primary      filled primary buttons visible in the first view (background = --primary)
 *   tabRows      visible tab rows (role="tablist")
 *
 * Usage:
 *   node scripts/ui85-audit.cjs --base http://localhost:3000 [--cookies cookies.json] [--lang tr|en] [--theme light|dark]
 *                               [--size 1440x900] [--json] [--allow-writes] /path/one '/path/two?tab=x' ...
 *   Paths may also come from a file: --urls list.txt (one path per line, # comments allowed).
 *   --cookies: JSON array of { name, value } for an already signed-in session (the script never signs in by itself).
 *   By default every non-GET request to /api/ is aborted, so loading pages cannot change anything on the server.
 *   --read-posts <regex>: POST paths that only read (e.g. a report query) are let through; all other writes stay aborted.
 *   --dialog <selector>: after load, click this element and measure again with the dialog open (reported as "<path> [dialog]").
 * Exit code is 0; the report is the result. CHROME_PATH overrides the browser executable.
 */
const fs = require('node:fs');
const path = require('node:path');

function arg(name, def) {
  const i = process.argv.indexOf(name);
  return i > 0 && i + 1 < process.argv.length ? process.argv[i + 1] : def;
}
const flag = (name) => process.argv.includes(name);

const VALUE_FLAGS = new Set(['--base', '--cookies', '--lang', '--theme', '--size', '--urls', '--wait', '--dialog', '--user', '--read-posts']);
function positional() {
  const out = [];
  for (let i = 2; i < process.argv.length; i++) {
    const a = process.argv[i];
    if (VALUE_FLAGS.has(a)) { i++; continue; }
    if (a.startsWith('--')) continue;
    out.push(a);
  }
  return out;
}

function chromePath() {
  if (process.env.CHROME_PATH) return process.env.CHROME_PATH;
  const candidates = [
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ];
  return candidates.find((p) => fs.existsSync(p));
}

/** Runs inside the page: returns the rubric measurements for the current DOM. */
function measure() {
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const WORD = /[\p{L}\p{N}][\p{L}\p{N}'’.-]*/gu;
  const isVisible = (el) => {
    for (let e = el; e && e !== document.documentElement; e = e.parentElement) {
      const cs = getComputedStyle(e);
      if (cs.display === 'none' || cs.visibility === 'hidden' || Number(cs.opacity) === 0) return false;
    }
    return true;
  };
  const inFirstView = (r) => r.width > 0 && r.height > 0 && r.bottom > 0 && r.right > 0 && r.top < vh && r.left < vw;
  // Table cells, code values (fingerprints, certificate subjects, commands) and marked code blocks (`data-code-block`, e.g. a config file the
  // user copies) are data, not prose: no words, no sentences.
  const cellOf = (el) => el.closest('td, [role="cell"], [role="gridcell"], code, kbd, samp, pre, [data-code-block]');
  const exempt = (el) => el.closest('[role="dialog"], [role="alert"], [role="status"], [data-empty-state], [role="tooltip"], .sr-only');

  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  let words = 0;
  let dots = 0;
  const blocks = new Map();
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const text = n.nodeValue || '';
    if (!text.trim()) continue;
    const el = n.parentElement;
    if (!el || el.closest('script, style, noscript, template')) continue;
    if (!isVisible(el)) continue;
    const range = document.createRange();
    range.selectNodeContents(n);
    const rects = [...range.getClientRects()];
    if (rects.length === 0) continue;
    // sr-only text is clipped to 1px: not visible to a sighted reader.
    if (rects.every((r) => r.width <= 1 && r.height <= 1)) continue;
    dots += (text.match(/ · /g) || []).length;
    const cell = cellOf(el);
    if (!cell && rects.some(inFirstView)) words += (text.match(WORD) || []).length;
    if (cell || exempt(el)) continue;
    let block = el;
    while (block && block !== document.body && getComputedStyle(block).display.startsWith('inline')) block = block.parentElement;
    if (!block) continue;
    blocks.set(block, (blocks.get(block) || '') + text);
  }
  const longSentences = [];
  for (const text of blocks.values()) {
    const flat = text.replace(/\s+/g, ' ').trim();
    for (const s of flat.split(/(?<=[.!?…])\s+/)) {
      const n = (s.match(WORD) || []).length;
      if (n >= 12) longSentences.push(s.length > 140 ? `${s.slice(0, 137)}...` : s);
    }
  }

  const primaryVar = getComputedStyle(document.documentElement).getPropertyValue('--primary').trim();
  const probe = document.createElement('span');
  probe.style.color = primaryVar;
  document.body.appendChild(probe);
  const primaryRgb = getComputedStyle(probe).color;
  probe.remove();
  let primary = 0;
  const primaryLabels = [];
  // Switches are on/off controls, not action buttons: a switch that is on is drawn in the primary colour but is not a primary action.
  for (const el of document.querySelectorAll('button:not([role="switch"]), a, [role="button"]')) {
    if (!isVisible(el)) continue;
    // An "on" switch is filled with the primary colour but is a setting, not an action.
    if (el.getAttribute('role') === 'switch') continue;
    const r = el.getBoundingClientRect();
    if (!inFirstView(r)) continue;
    if (getComputedStyle(el).backgroundColor === primaryRgb) {
      primary += 1;
      primaryLabels.push((el.textContent || el.getAttribute('aria-label') || '').trim().slice(0, 40));
    }
  }
  const tabRows = [...document.querySelectorAll('[role="tablist"]')].filter((el) => isVisible(el) && el.getBoundingClientRect().height > 0).length;
  const hScroll = document.documentElement.scrollWidth > document.documentElement.clientWidth + 1;
  return { words, longSentences, dots, primary, primaryLabels, tabRows, hScroll };
}

async function main() {
  const base = (arg('--base', process.env.QS_UI_BASE || 'http://localhost:3000') || '').replace(/\/$/, '');
  const [w, h] = (arg('--size', '1440x900') || '1440x900').split('x').map(Number);
  const lang = arg('--lang', 'tr');
  const theme = arg('--theme', 'light');
  const wait = Number(arg('--wait', '2500'));
  const cookieFile = arg('--cookies');
  const dialog = arg('--dialog');
  let paths = positional();
  const urlFile = arg('--urls');
  if (urlFile) paths = paths.concat(fs.readFileSync(urlFile, 'utf8').split('\n').map((l) => l.trim()).filter((l) => l && !l.startsWith('#')));
  if (paths.length === 0) {
    console.error('usage: node scripts/ui85-audit.cjs --base <url> [--cookies file] <path> [...]');
    process.exit(2);
  }
  let puppeteer;
  try {
    puppeteer = require('puppeteer-core');
  } catch {
    console.error('puppeteer-core is not installed (npm i in ui/)');
    process.exit(2);
  }
  const exe = chromePath();
  if (!exe) {
    console.error('no Chrome found; set CHROME_PATH');
    process.exit(2);
  }
  const browser = await puppeteer.launch({ executablePath: exe, headless: true, acceptInsecureCerts: true, args: ['--no-sandbox'] });
  const results = [];
  try {
    const page = await browser.newPage();
    await page.setViewport({ width: w, height: h });
    const readPosts = arg('--read-posts', '') ? new RegExp(arg('--read-posts', '')) : null;
    if (!flag('--allow-writes')) {
      await page.setRequestInterception(true);
      page.on('request', (req) => {
        const m = req.method();
        const readOnly = m === 'POST' && readPosts && readPosts.test(new URL(req.url()).pathname);
        if (/\/api\//.test(req.url()) && m !== 'GET' && m !== 'HEAD' && m !== 'OPTIONS' && !readOnly) req.abort();
        else req.continue();
      });
    }
    if (cookieFile) {
      const cookies = JSON.parse(fs.readFileSync(path.resolve(cookieFile), 'utf8'));
      await page.setCookie(...cookies.map((c) => ({ name: c.name, value: c.value, url: base })));
    }
    // Language and theme come from local storage.
    await page.evaluateOnNewDocument((l, t) => {
      try {
        localStorage.setItem('qubesight-locale', l);
        localStorage.setItem('qubesight-theme', t);
      } catch {
        /* storage may be unavailable */
      }
    }, lang, theme);
    for (const p of paths) {
      const url = /^https?:/.test(p) ? p : `${base}${p.startsWith('/') ? '' : '/'}${p}`;
      await page.goto(url, { waitUntil: 'networkidle2', timeout: 60000 }).catch(() => undefined);
      await new Promise((r) => setTimeout(r, wait));
      results.push({ page: p, ...(await page.evaluate(measure)) });
      if (dialog) {
        const el = await page.$(dialog);
        if (el) {
          await el.click();
          await new Promise((r) => setTimeout(r, wait));
          results.push({ page: `${p} [dialog]`, ...(await page.evaluate(measure)) });
        }
      }
    }
  } finally {
    await browser.close();
  }
  if (flag('--json')) {
    console.log(JSON.stringify({ lang, theme, size: `${w}x${h}`, results }, null, 2));
    return;
  }
  console.log(`ui85-audit ${lang} ${theme} ${w}x${h}`);
  console.log(['page'.padEnd(52), 'words', 'long', 'dots', 'prim', 'tabs', 'hscroll'].join('  '));
  for (const r of results) {
    console.log([r.page.slice(0, 52).padEnd(52), String(r.words).padStart(5), String(r.longSentences.length).padStart(4), String(r.dots).padStart(4), String(r.primary).padStart(4), String(r.tabRows).padStart(4), r.hScroll ? 'yes' : 'no'].join('  '));
    for (const s of r.longSentences) console.log(`      long: ${s}`);
  }
}

main().catch((e) => {
  console.error(e && e.message ? e.message : e);
  process.exit(1);
});
