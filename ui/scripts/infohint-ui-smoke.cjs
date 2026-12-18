#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// InfoHint browser smoke (read-only): on a real page, for the first two (i) icons: hover, click (stays open), keyboard (focus, Enter, Esc),
// outside click, "only one open", portal (attached to body) and viewport checks. No Save/Delete button is pressed; no password is typed:
// the session is set up from a curl cookie jar obtained through the API login.
// Usage: QS_UI_URL=http://localhost:3100 QS_COOKIE_JAR=/path/to/jar [QS_PATH=/assurance/identity?tab=policy] [QS_THEME=dark] [QS_LOCALE=tr] [QS_WIDTH=1440] node scripts/infohint-ui-smoke.cjs
const fs = require('node:fs');
const path = require('node:path');
const puppeteer = require(path.join(__dirname, '..', 'node_modules', 'puppeteer-core'));
const { resolveBrowserPath } = require('./browser-path.cjs');

const BASE = process.env.QS_UI_URL || 'http://localhost:3000';
const PAGE = process.env.QS_PATH || '/assurance/identity?tab=policy';
const THEME = process.env.QS_THEME || 'light';
const LOCALE = process.env.QS_LOCALE || 'en';
const WIDTH = +process.env.QS_WIDTH || 1440;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let failed = 0;
const ok = (c, m) => {
  console.log(`${c ? 'PASS' : 'FAIL'} ${m}`);
  if (!c) failed++;
};

(async () => {
  const b = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: true, acceptInsecureCerts: true });
  const p = await b.newPage();
  await p.setViewport({ width: WIDTH, height: 900 });
  if (process.env.QS_COOKIE_JAR) {
    const host = new URL(BASE).hostname;
    const jar = fs.readFileSync(process.env.QS_COOKIE_JAR, 'utf8');
    await p.setCookie(
      ...jar
        .split('\n')
        .filter((l) => l && (!l.startsWith('#') || l.startsWith('#HttpOnly_')))
        .map((l) => {
          const f = l.split('\t');
          return { name: f[5], value: f[6], domain: host, path: '/', httpOnly: f[0].startsWith('#HttpOnly_') };
        }),
    );
  }
  await p.evaluateOnNewDocument(
    (th, lo) => {
      try {
        localStorage.setItem('qubesight-locale', lo);
        localStorage.setItem('qubesight-theme', th);
      } catch {}
    },
    THEME,
    LOCALE,
  );
  await p.goto(BASE + PAGE, { waitUntil: 'networkidle2', timeout: 180000 });
  await sleep(2000);
  const hints = await p.$$('button[aria-controls][aria-describedby]');
  ok(hints.length >= 2, `page has InfoHint buttons (${hints.length})`);
  const state = (h) =>
    h.evaluate((el) => {
      const pop = document.getElementById(el.getAttribute('aria-controls'));
      const r = pop.getBoundingClientRect();
      const bb = el.getBoundingClientRect();
      const cs = getComputedStyle(pop);
      return { open: !pop.hidden, expanded: el.getAttribute('aria-expanded'), role: pop.getAttribute('role'), inBody: pop.parentElement === document.body, text: pop.textContent.length, r: { l: r.left, t: r.top, w: r.width, h: r.height }, b: { l: bb.left, t: bb.top, w: bb.width, h: bb.height }, vw: innerWidth, vh: innerHeight, bg: cs.backgroundColor, fg: cs.color, label: el.getAttribute('aria-label') };
    });
  const [h1, h2] = hints;
  let s = await state(h1);
  ok(!s.open && s.expanded === 'false' && s.text > 0, `closed at rest, body text in the DOM (${s.text} chars), label "${s.label}"`);
  ok(s.inBody, 'popover is a portal child of <body>');
  await h1.hover();
  await sleep(60);
  ok(!(await state(h1)).open, 'hover: not open before the delay');
  await sleep(300);
  s = await state(h1);
  ok(s.open && s.expanded === 'true' && (s.role === 'tooltip' || s.role === 'dialog'), `hover: opens after the delay, role=${s.role} (tooltip, or dialog when the hint carries a guide link)`);
  const inside = s.r.l >= 7.5 && s.r.t >= 7.5 && s.r.l + s.r.w <= s.vw - 7.5 && s.r.t + s.r.h <= s.vh - 7.5 && s.r.w <= 320.5;
  const overlap = !(s.r.l >= s.b.l + s.b.w || s.r.l + s.r.w <= s.b.l || s.r.t >= s.b.t + s.b.h || s.r.t + s.r.h <= s.b.t);
  ok(inside, `popover inside the viewport, width ${Math.round(s.r.w)} <= 320`);
  ok(!overlap, 'popover does not cover its icon');
  await p.mouse.move(s.r.l + s.r.w / 2, s.r.t + s.r.h / 2);
  await sleep(500);
  ok((await state(h1)).open, 'pointer can move into the popover (stays open)');
  await p.mouse.move(5, 5);
  await sleep(500);
  ok(!(await state(h1)).open, 'leaving closes an unpinned hover');
  await h1.click();
  await sleep(100);
  await p.mouse.move(5, 5);
  await sleep(600);
  ok((await state(h1)).open, 'click pins it open (survives the pointer leaving)');
  await h2.hover();
  await sleep(400);
  ok(!(await state(h1)).open && (await state(h2)).open, 'only one hint open at a time');
  await p.mouse.click(5, 300);
  await sleep(150);
  ok(!(await state(h2)).open, 'outside click closes');
  await h1.evaluate((el) => el.scrollIntoView({ block: 'center' }));
  await h1.evaluate((el) => el.focus({ focusVisible: true }));
  await sleep(150);
  ok((await state(h1)).open, 'keyboard focus opens');
  await p.keyboard.press('Escape');
  await sleep(100);
  s = await state(h1);
  ok(!s.open && s.expanded === 'false', 'Esc closes');
  ok(await h1.evaluate((el) => document.activeElement === el), 'focus stays on the icon after Esc');
  await p.keyboard.press('Enter');
  await sleep(100);
  ok((await state(h1)).open, 'Enter pins open');
  await p.keyboard.press('Tab');
  await sleep(150);
  ok(!(await state(h1)).open, 'Tab away (blur) closes');
  await h1.hover();
  await sleep(350);
  s = await state(h1);
  const lum = (c) => {
    const m = c.match(/\d+(\.\d+)?/g).map(Number);
    return (0.2126 * m[0] + 0.7152 * m[1] + 0.0722 * m[2]) / 255;
  };
  const dark = THEME === 'dark';
  ok(dark ? lum(s.bg) < 0.35 && lum(s.fg) > 0.6 : lum(s.bg) > 0.65 && lum(s.fg) < 0.4, `${THEME} theme: popover bg ${s.bg} / text ${s.fg}`);
  ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no horizontal page scroll');
  await b.close();
  console.log(failed ? `\n${failed} FAIL` : '\nOK');
  process.exit(failed ? 1 : 0);
})().catch((e) => {
  console.error(e);
  process.exit(2);
});
