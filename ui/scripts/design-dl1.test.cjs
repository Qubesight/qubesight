// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Design language contract test: source level. Needs no browser.
 * Scope: tokens, chart kit, Activity Summary layout, live stream panel ("Latest activity") and sidebar rail.
 * Usage: node scripts/design-dl1.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const monorepo = require('./lib/monorepo.cjs');
const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let failed = 0;
const test = (name, fn) => {
  try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); }
};

test('tokens: one accent, hairline, status colours, chart and focus tokens exist in both themes', () => {
  const css = read('app/globals.css');
  for (const t of ['--primary', '--primary-hover', '--border-strong', '--chart-1', '--chart-2', '--chart-3', '--chart-grid', '--focus-ring', '--rail-w']) assert.ok(css.includes(t + ':'), t);
  assert.equal((css.match(/--chart-1:/g) || []).length, 2, 'light + dark');
  assert.match(css, /prefers-reduced-motion: reduce\) \{ \.qs-flow-in/, 'waterfall respects reduced motion');
});

test('ink levels and surfaces: three inks, visible hairlines, readable type scale', () => {
  const css = read('app/globals.css');
  assert.match(css, /--tertiary: #8f98aa/);
  assert.match(css, /--foreground: #eef1f6/);
  assert.match(css, /--muted-foreground: #c2c9d6/);
  assert.match(css, /--border: rgba\(255, 255, 255, 0\.10\)/);
  assert.match(css, /html\.dark body \{ -webkit-font-smoothing: auto/);
  const cfg = fs.readFileSync(path.join(__dirname, '..', 'tailwind.config.ts'), 'utf8');
  assert.match(cfg, /xs: \["calc\(13px \* var\(--qs-ts/);
  assert.match(cfg, /sm: \["calc\(14px \* var\(--qs-ts/);
  assert.match(cfg, /tertiary: themeColor\("tertiary"\)/);
});

test('tailwind: no blur, no pulse, panel-size radii, flat shadows', () => {
  const cfg = fs.readFileSync(path.join(__dirname, '..', 'tailwind.config.ts'), 'utf8');
  assert.match(cfg, /backdropBlur:\s*\{[^}]*DEFAULT: "0px"/s);
  assert.match(cfg, /pulse: "none"/);
  assert.match(cfg, /'2xl': "var\(--radius-lg\)"/);
  assert.match(cfg, /card: "none"/);
});

test('chart kit: thin line, 10% area, no animation, one shared tooltip', () => {
  const th = read('components/charts/theme.ts');
  assert.match(th, /strokeWidth: 2/);
  assert.match(th, /AREA_FILL_OPACITY = 0\.1/);
  const ts = read('components/charts/TimeSeriesChart.tsx');
  assert.match(ts, /isAnimationActive=\{false\}/);
  assert.match(ts, /dot=\{false\}/);
  assert.ok(fs.existsSync(path.join(src, 'components/charts/Donut.tsx')) && fs.existsSync(path.join(src, 'components/charts/BarList.tsx')) && fs.existsSync(path.join(src, 'components/charts/Sparkline.tsx')));
});

test('Activity Summary: one status line (no stacked banners), KPI row, full-viewport flex grid, measured rows', () => {
  // The tab is split: data and shell in ActivitySummary, the cards in ActivityWidgets, rows and edit mode in ActivityGrid.
  const p = ['ActivitySummary', 'ActivityWidgets', 'ActivityGrid', 'ActivityFeed'].map((f) => read(`components/dashboards/${f}.tsx`)).join('\n');
  assert.match(p, /<HomeStatusLine/);
  assert.doesNotMatch(p, /<HomeSummary|<SourceStatusChip|<HomeAICard|<LiveFeedBanner/, 'banners live inside the status line only');
  // Top row takes the free height (the live feed shows more rows); the bottom row is sized to its content (capped by TOP_MAX).
  assert.match(p, /lg:min-h-\[620px\]/);
  assert.match(p, /lg:min-h-\[200px\]/, "the top row keeps a readable height");
  assert.match(p, /lg:flex-1/);
  assert.match(p, /fill: 'lg:flex-1 lg:min-h-\[200px\]'/);
  assert.match(p, /const TOP_MAX = \d+/);
  assert.match(p, /<LatestActivity/);
  assert.match(p, /<Panel\s+fill\s+rule/, 'each top list is its own panel with a rule under the title');
  assert.match(read('components/ui/Kpi.tsx'), /bg-border-strong/, 'KPI dividers use the visible hairline');
  for (const id of ['home-open-reports', 'home-kpi']) assert.ok(p.includes(id), id);
  const sl = read('components/assurance/HomeStatusLine.tsx');
  for (const id of ['home-status-line', 'home-attention-toggle']) assert.ok(sl.includes(id), id);
  assert.ok(read('components/assurance/HomeSummary.tsx').includes('home-assurance-card'));
  assert.ok(read('components/assurance/HomeAICard.tsx').includes('home-ai-card'));
  assert.ok(read('components/health/SourceStatusChip.tsx').includes('home-source-status'));
  assert.ok(read('components/health/LiveFeedBanner.tsx').includes('live-feed-banner'));
});

test('live stream: same endpoint as activity search, 20 s poll (2.0.140 G3), no seconds counter, waterfall, pause on hover, reduced motion', () => {
  const s = read('components/dashboards/LatestActivity.tsx');
  assert.match(s, /\/api\/v1\/guardium\/reports\/execute/);
  assert.match(s, /POLL_MS = 20_000/);
  assert.match(s, /data-testid="activity-live-stream"/);
  assert.match(s, /sort_order: 'desc'/);
  assert.doesNotMatch(s, /stream\.updated|Ago\b/, 'no "updated N s ago"');
  assert.match(s, /prefers-reduced-motion/);
  assert.match(s, /IntersectionObserver/);
  assert.match(s, /document\.hidden/);
  assert.match(s, /onMouseEnter=\{\(\) => setHold\(true\)\}/);
  assert.match(s, /queue\.current\.shift\(\)/, 'staggered reveal');
  assert.match(s, /useBox/, 'rows measured');
  for (const id of ['activity-live-open', 'activity-live-pause', 'activity-live-row', 'activity-live-empty', 'activity-live-error', 'activity-live-skeleton']) assert.ok(s.includes(id), id);
  for (const lang of ['en', 'tr']) assert.match(read(`i18n/dictionaries/homeX.${lang}.ts`), /stream: \{[\s\S]*empty:/);
});

test('shell: header with search / alerts / help / account, side menu open or icon rail, choice remembered', () => {
  const sb = read('components/Sidebar.tsx');
  const hd = read('components/shell/AppHeader.tsx');
  const sh = read('components/AppShell.tsx');
  assert.match(sh, /qubesight-nav-pinned/);
  assert.match(sh, /\[--app-header-h:3rem\]/);
  assert.match(sb, /lg:w-\[56px\]/);
  assert.match(sb, /lg:w-\[248px\]/);
  assert.match(sb, /lg:top-\[var\(--app-header-h\)\]/);
  assert.ok(!/MenuSearch|nav-help|nav-account/.test(sb), 'search, help and account live in the header');
  for (const id of ['app-header', 'header-search', 'header-alerts', 'header-decisions', 'nav-help', 'nav-footer-api', 'nav-footer-docs', 'nav-account-security', 'nav-appearance', 'nav-logout', 'sidebar-pin', 'mobile-nav-toggle']) assert.ok(hd.includes(id), id);
  assert.match(read('../tailwind.config.ts'), /screen: "calc\(100vh - var\(--app-header-h, 0px\)\)"/);
  assert.doesNotMatch(sb, /border-l-\d|backdrop-blur/);
});

test('design check is wired (script, CI, scope and allow files)', () => {
  const root = path.resolve(__dirname, '..');
  assert.match(fs.readFileSync(path.join(root, 'package.json'), 'utf8'), /"check:design": "node scripts\/check-design\.cjs"/);
  assert.ok(fs.existsSync(path.join(__dirname, 'check-design.scope.json')) && fs.existsSync(path.join(__dirname, 'check-design.allow.json')));
  if (monorepo.available) assert.match(fs.readFileSync(path.join(root, '..', '.github/workflows/ci.yml'), 'utf8'), /npm run check:design/);
  else monorepo.skip('design check runs in the monorepo CI workflow');
});

console.log(failed ? `\n${failed} FAIL` : '\nSUMMARY ALL PASS');
process.exit(failed ? 1 : 0);
