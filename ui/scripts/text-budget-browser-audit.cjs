#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// OPTIONAL (not tied to the default tests): measures the descriptive text visible on screen for every route in the real UI (headless Chromium).
// The measurement: text nodes visible in the first view, at least 45 characters, other than table cells/buttons/headings/code/
// input/sidebar/[data-info-content]/[data-keep-visible]/warnings; the columns are characters and (wrapped) line count.
// Read-only: it only navigates. The session is set up from a curl cookie jar obtained through the API login.
// Usage: QS_UI_URL=http://localhost:3100 QS_COOKIE_JAR=/path/to/jar [QS_LOCALE=tr] [QS_WIDTH=1440] node scripts/text-budget-browser-audit.cjs [--fail] [/path1 /path2 ...]
// --fail: exits with 1 if a route exceeds its entry {"<route>": {"maxChars":N,"maxLines":N,"reason":"..."}} in ui/scripts/text-budget-browser.allow.json.
const fs = require('node:fs');
const path = require('node:path');
const puppeteer = require(path.join(__dirname, '..', 'node_modules', 'puppeteer-core'));
const { resolveBrowserPath } = require('./browser-path.cjs');

const BASE = process.env.QS_UI_URL || 'http://localhost:3000';
const LOCALE = process.env.QS_LOCALE || 'en';
const WIDTH = +process.env.QS_WIDTH || 1440;
const routes = process.argv.slice(2).filter((a) => a.startsWith('/'));
const ROUTES = routes.length ? routes : ['/assurance/identity?tab=policy', '/assurance/alerts?tab=channels', '/stream-sources?tab=filebeat', '/pipeline?tab=ingest', '/system?tab=cluster', '/settings?tab=general'];
const allowFile = path.join(__dirname, 'text-budget-browser.allow.json');
const allow = fs.existsSync(allowFile) ? JSON.parse(fs.readFileSync(allowFile, 'utf8')) : {};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

(async () => {
  const b = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: true, acceptInsecureCerts: true });
  const p = await b.newPage();
  await p.setViewport({ width: WIDTH, height: 900 });
  if (process.env.QS_COOKIE_JAR) {
    const host = new URL(BASE).hostname;
    await p.setCookie(...fs.readFileSync(process.env.QS_COOKIE_JAR, 'utf8').split('\n').filter((l) => l && (!l.startsWith('#') || l.startsWith('#HttpOnly_'))).map((l) => { const f = l.split('\t'); return { name: f[5], value: f[6], domain: host, path: '/', httpOnly: f[0].startsWith('#HttpOnly_') }; }));
  }
  await p.evaluateOnNewDocument((lo) => { try { localStorage.setItem('qubesight-locale', lo); } catch {} }, LOCALE);
  let bad = 0;
  console.log('chars lines route');
  for (const r of ROUTES) {
    await p.goto(BASE + r, { waitUntil: 'networkidle2', timeout: 180000 });
    await sleep(1500);
    const m = await p.evaluate(() => {
      const skip = 'td,th,button,h1,h2,h3,h4,h5,h6,code,pre,input,textarea,select,label,option,nav,aside,[data-info-content],[data-keep-visible],[role=alert],[role=status],[role=tooltip],[role=dialog]';
      const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      let chars = 0, lines = 0, n;
      while ((n = w.nextNode())) {
        const t = n.nodeValue.replace(/\s+/g, ' ').trim();
        const e = n.parentElement;
        if (t.length < 45 || !e || e.closest(skip) || !e.offsetParent) continue;
        const rc = e.getBoundingClientRect();
        if (rc.top > innerHeight || rc.bottom < 0) continue;
        chars += t.length;
        lines += Math.max(1, Math.round(rc.height / (parseFloat(getComputedStyle(e).lineHeight) || 16)));
      }
      return { chars, lines };
    });
    const a = allow[r];
    const over = a && (m.chars > a.maxChars || m.lines > a.maxLines);
    if (over) bad++;
    console.log(`${String(m.chars).padStart(5)} ${String(m.lines).padStart(5)} ${r}${over ? `   OVER ${a.maxChars}/${a.maxLines}` : ''}`);
  }
  await b.close();
  process.exit(process.argv.includes('--fail') && bad ? 1 : 0);
})().catch((e) => { console.error(e); process.exit(2); });
