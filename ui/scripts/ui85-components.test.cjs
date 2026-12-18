// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI 85 shared components (docs/ux/UI_85_STANDARD.md section 2): contract test without a browser.
 * The components are compiled with TypeScript on the fly and rendered to static HTML with react-dom/server, then the markup is checked:
 * roles and ARIA (keyboard/screen-reader contract), the one state->tone table, clickable vs static variants, grouped rows, both languages.
 * Keyboard handlers are checked in source (no DOM events without a browser).
 * Usage: node scripts/ui85-components.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const SRC = path.join(root, 'src');
let passed = 0;
function test(name, fn) {
  try {
    fn();
    passed++;
    console.log(`PASS ${name}`);
  } catch (e) {
    console.log(`FAIL ${name}\n  ${e && e.message}`);
    process.exitCode = 1;
  }
}

// ---- TypeScript require hook with the "@/..." alias; next/link is replaced by a plain anchor for static rendering ----
const origResolve = Module._resolveFilename;
Module._resolveFilename = function resolve(request, parent, ...rest) {
  if (request === 'next/link') return path.join(__dirname, '__ui85_link_stub__');
  if (request === '@/i18n') return path.join(__dirname, '__ui85_i18n_stub__');
  if (request.startsWith('@/')) {
    const base = path.join(SRC, request.slice(2));
    for (const ext of ['.tsx', '.ts', '/index.tsx', '/index.ts']) if (fs.existsSync(base + ext)) return base + ext;
  }
  return origResolve.call(this, request, parent, ...rest);
};
require.cache[path.join(__dirname, '__ui85_link_stub__')] = {
  id: 'next/link',
  filename: 'next/link',
  loaded: true,
  exports: {
    __esModule: true,
    default: function Link(props) {
      const React = require('react');
// Layout effects never run in static rendering; alias them to silence React's server warning.
React.useLayoutEffect = React.useEffect;
      const { href, children, prefetch: _p, ...rest } = props;
      return React.createElement('a', { href, ...rest }, children);
    },
  },
};
// useI18n with a locale chosen per render (the real provider starts in Turkish and switches only in the browser).
let LOCALE = 'tr';
require.cache[path.join(__dirname, '__ui85_i18n_stub__')] = {
  id: '@/i18n',
  filename: '@/i18n',
  loaded: true,
  get exports() {
    const real = require(path.join(SRC, 'i18n/index.tsx'));
    return { ...real, useI18n: () => ({ locale: LOCALE, setLocale: () => {}, t: (k, p) => real.translateIn(LOCALE, k, p) }) };
  },
};
for (const ext of ['.ts', '.tsx']) {
  require.extensions[ext] = function compile(mod, filename) {
    const out = ts.transpileModule(fs.readFileSync(filename, 'utf8'), {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, jsx: ts.JsxEmit.ReactJSX, esModuleInterop: true },
      fileName: filename,
    });
    mod._compile(out.outputText, filename);
  };
}

const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const h = React.createElement;
function html(el, locale = 'tr') {
  LOCALE = locale;
  return renderToStaticMarkup(el);
}
const read = (p) => fs.readFileSync(path.join(SRC, p), 'utf8');

const StatusBadge = require(path.join(SRC, 'components/ui/StatusBadge.tsx'));
const { Kpi, KpiRow } = require(path.join(SRC, 'components/ui/Kpi.tsx'));
const { Card } = require(path.join(SRC, 'components/ui/Card.tsx'));
const Toolbar = require(path.join(SRC, 'components/ui/Toolbar.tsx')).default;
const RowActions = require(path.join(SRC, 'components/ui/RowActions.tsx')).default;
const Switch = require(path.join(SRC, 'components/ui/Switch.tsx')).default;
const MetaList = require(path.join(SRC, 'components/ui/MetaList.tsx')).default;
const SegmentedFilter = require(path.join(SRC, 'components/ui/SegmentedFilter.tsx')).default;
const Button = require(path.join(SRC, 'components/ui/Button.tsx')).default;
const DataTable = require(path.join(SRC, 'components/ui/DataTable.tsx')).default;
const Notice = require(path.join(SRC, 'components/ui/Notice.tsx'));

// ---- StatusBadge ----
test('StatusBadge: six tones, legacy names map, unknown state is neutral', () => {
  const { statusTone, STATE_TONES } = StatusBadge;
  for (const tone of ['ok', 'warn', 'danger', 'info', 'neutral', 'running']) {
    assert.match(html(h(StatusBadge.default, { tone, label: 'x' })), new RegExp(`data-tone="${tone}"`));
  }
  assert.match(html(h(StatusBadge.default, { tone: 'success', label: 'x' })), /data-tone="ok"/);
  assert.match(html(h(StatusBadge.default, { tone: 'warning', label: 'x' })), /data-tone="warn"/);
  assert.equal(statusTone('running'), 'running');
  assert.equal(statusTone('FAILED'), 'danger');
  assert.equal(statusTone('done'), 'ok');
  assert.equal(statusTone('something-new'), 'neutral');
  assert.ok(Object.values(STATE_TONES).every((t) => ['ok', 'warn', 'danger', 'info', 'neutral', 'running'].includes(t)));
});
test('StatusBadge: is a filled pill (tinted background + border), dot hidden from screen readers', () => {
  const out = html(h(StatusBadge.default, { status: 'failed', label: 'Failed' }));
  assert.match(out, /rounded-full/);
  assert.match(out, /bg-danger\/10/);
  assert.match(out, /border-danger/);
  assert.match(out, /aria-hidden="true"/);
  assert.match(out, />Failed</);
});

// ---- Kpi ----
test('Kpi: static tile has no arrow; href/onClick tiles are links/buttons with an arrow', () => {
  const st = html(h(KpiRow, null, h(Kpi, { label: 'Runs', value: 3 })));
  assert.match(st, /data-kpi="static"/);
  assert.doesNotMatch(st, /lucide-chevron-right/);
  const link = html(h(Kpi, { label: 'Waiting', value: 5, href: '/x' }));
  assert.match(link, /<a [^>]*href="\/x"[^>]*data-kpi="clickable"/);
  assert.match(link, /lucide-chevron-right/);
  const btn = html(h(Kpi, { label: 'Waiting', value: 5, onClick: () => {}, active: true }));
  assert.match(btn, /<button[^>]*aria-pressed="true"[^>]*data-kpi="clickable"/);
});
test('Kpi: hint renders an info button; tone info exists', () => {
  const out = html(h(Kpi, { label: 'Tokens', value: '1K', hint: 'Model tokens today', tone: 'info' }));
  assert.match(out, /text-info/);
  assert.match(out, /aria-expanded|aria-describedby|aria-label/);
});

// ---- Card ----
test('Card: three variants are visibly different', () => {
  const s = html(h(Card, null, 'a'));
  const c = html(h(Card, { href: '/x' }, 'a'));
  const set = html(h(Card, { variant: 'setting', heading: 'SMTP', footer: h('button', null, 'Save') }, 'a'));
  assert.match(s, /data-card="static"/);
  assert.doesNotMatch(s, /hover:/);
  assert.match(c, /<a [^>]*data-card="clickable"/);
  assert.match(c, /hover:bg-surface-2/);
  assert.match(c, /lucide-chevron-right/);
  assert.match(set, /<section[^>]*data-card="setting"/);
  assert.match(set, /SMTP/);
  assert.match(set, /border-t/);
  const b = html(h(Card, { onClick: () => {} }, 'a'));
  assert.match(b, /<button type="button"[^>]*data-card="clickable"/);
});

// ---- Toolbar ----
test('Toolbar: one row from 1024 px (lg:flex-nowrap), search has an accessible name in both languages', () => {
  const tr = html(h(Toolbar, { search: { value: '', onChange: () => {} }, actions: h('button', null, 'New') }), 'tr');
  const en = html(h(Toolbar, { search: { value: '', onChange: () => {} } }), 'en');
  assert.match(tr, /role="toolbar"/);
  assert.match(tr, /lg:flex-nowrap/);
  assert.match(tr, /aria-label="Ara"/);
  assert.match(en, /aria-label="Search"/);
  assert.match(tr, /ml-auto/);
});

// ---- Switch + RowActions ----
test('Switch: role=switch with aria-checked and a name', () => {
  const out = html(h(Switch, { checked: true, onChange: () => {}, label: 'Enabled' }));
  assert.match(out, /role="switch"/);
  assert.match(out, /aria-checked="true"/);
  assert.match(out, /aria-label="Enabled"/);
});
test('RowActions: switch + menu button (aria-haspopup=menu, collapsed), hidden items do not count', () => {
  const out = html(
    h(RowActions, {
      toggle: { checked: false, onChange: () => {}, label: 'Enable' },
      items: [{ id: 'edit', label: 'Edit', onSelect: () => {} }, { id: 'x', label: 'X', hidden: true }],
    }),
    'en',
  );
  assert.match(out, /role="switch"/);
  assert.match(out, /aria-haspopup="menu"/);
  assert.match(out, /aria-expanded="false"/);
  assert.match(out, /aria-label="More actions"/);
  const none = html(h(RowActions, { items: [{ id: 'x', label: 'X', hidden: true }] }));
  assert.doesNotMatch(none, /aria-haspopup/);
});
test('RowActions: keyboard contract in source (arrows, Home/End, Escape returns focus, portal)', () => {
  const s = read('components/ui/RowActions.tsx');
  for (const k of ['ArrowDown', 'ArrowUp', 'Home', 'End', 'Escape', 'Tab']) assert.ok(s.includes(`'${k}'`), k);
  assert.match(s, /role="menuitem"/);
  assert.match(s, /createPortal/);
  assert.match(s, /btn\.current\?\.focus\(\)/);
  assert.match(s, /stopPropagation/);
});

// ---- MetaList ----
test('MetaList: label/value pairs in a <dl>, empty values show a dash, no dot separators', () => {
  const out = html(h(MetaList, { items: [{ label: 'Trigger', value: 'Daily 07:00' }, { label: 'Mode', value: '' }, { label: 'Hidden', value: 'x', hidden: true }] }));
  assert.match(out, /<dl/);
  assert.equal((out.match(/<dt/g) || []).length, 2);
  assert.match(out, />—</);
  assert.doesNotMatch(out, / · /);
  const grid = html(h(MetaList, { layout: 'grid', items: [{ label: 'a', value: 'b' }] }));
  assert.match(grid, /grid-cols-/);
});

// ---- Notice ----
test('Notice: line = tone icon + foreground text; strip = tinted box; worst tone wins; legacy tones map', () => {
  const line = html(h(Notice.default, { tone: 'danger', role: 'alert' }, 'Mail not sent'));
  assert.match(line, /data-notice="line"/);
  assert.match(line, /role="alert"/);
  assert.match(line, /text-danger/);
  assert.match(line, /text-foreground/);
  assert.match(line, /aria-hidden="true"/);
  const strip = html(h(Notice.default, { tone: 'warning', variant: 'strip' }, h(Notice.default, { tone: 'ok' }, 'x')));
  assert.match(strip, /data-notice="strip"/);
  assert.match(strip, /bg-warning\/5/);
  assert.equal(Notice.worstTone(['ok', 'warning', null, 'info']), 'warn');
  assert.equal(Notice.worstTone(['ok', 'danger']), 'danger');
  assert.equal(Notice.worstTone([]), 'neutral');
});

// ---- SegmentedFilter ----
test('SegmentedFilter: radiogroup with one checked radio, roving tabindex, counts', () => {
  const out = html(h(SegmentedFilter, { label: 'Show', value: 'off', onChange: () => {}, options: [{ id: 'on', label: 'On', count: 2 }, { id: 'off', label: 'Off', count: 1 }, { id: 'all', label: 'All', count: 3 }] }));
  assert.match(out, /role="radiogroup"[^>]*aria-label="Show"|aria-label="Show"[^>]*role="radiogroup"/);
  assert.equal((out.match(/role="radio"/g) || []).length, 3);
  assert.equal((out.match(/aria-checked="true"/g) || []).length, 1);
  assert.equal((out.match(/tabindex="0"/g) || []).length, 1);
  assert.doesNotMatch(out, /role="tablist"/);
  const s = read('components/ui/SegmentedFilter.tsx');
  for (const k of ['ArrowRight', 'ArrowLeft', 'Home', 'End']) assert.ok(s.includes(`'${k}'`), k);
});

// ---- DataTable ----
const rows = [
  { id: 1, name: 'rule-a', at: '3' },
  { id: 2, name: 'agent-x', at: '2' },
  { id: 3, name: 'rule-a', at: '1' },
  { id: 4, name: 'rule-a', at: '0' },
];
const cols = [{ key: 'name', header: 'Name' }, { key: 'at', header: 'At' }];
test('DataTable: grouped rows collapse by key with a count and an expand button', () => {
  const out = html(h(DataTable, { columns: cols, rows, rowKey: (r) => r.id, groupBy: { key: (r) => r.name }, rowTestId: 'r' }), 'en');
  assert.equal((out.match(/data-testid="r"/g) || []).length, 2, 'collapsed: one row per group');
  assert.match(out, /aria-expanded="false"/);
  assert.match(out, /×3/);
  assert.match(out, /aria-label="Show 2 more"/);
  const open = html(h(DataTable, { columns: cols, rows, rowKey: (r) => r.id, groupBy: { key: (r) => r.name, defaultOpen: true }, rowTestId: 'r' }));
  assert.equal((open.match(/data-testid="r"/g) || []).length, 4);
  assert.match(open, /data-group-member="1"/);
});
test('DataTable: a group summary row stands for the group and expanding shows every member; no group column without groups', () => {
  const summary = (rs) => ({ id: 0, name: `${rs[0].name} (sum)`, at: String(rs.length) });
  const cols2 = [{ key: 'name', header: 'Name', render: (r, ctx) => `${r.name}|${ctx.group || 'single'}` }, { key: 'at', header: 'At' }];
  const out = html(h(DataTable, { columns: cols2, rows, rowKey: (r) => r.id, groupBy: { key: (r) => r.name, summary }, onRowClick: () => {}, rowActions: () => h('span', null, 'ACT'), rowTestId: 'r' }), 'en');
  assert.match(out, /rule-a \(sum\)\|summary/);
  assert.match(out, /agent-x\|single/);
  assert.match(out, /aria-label="Show 3 more"/);
  assert.equal((out.match(/>ACT</g) || []).length, 1, 'no row actions on the synthetic row');
  const open = html(h(DataTable, { columns: cols2, rows, rowKey: (r) => r.id, groupBy: { key: (r) => r.name, summary, defaultOpen: true }, rowTestId: 'r' }));
  assert.equal((open.match(/\|member/g) || []).length, 3, 'all three members under the summary');
  const flat = html(h(DataTable, { columns: cols, rows: rows.slice(0, 2), rowKey: (r) => r.id, groupBy: { key: (r) => r.name } }), 'en');
  assert.doesNotMatch(flat, /sr-only">Group</, 'no group column when nothing collapses');
});
test('DataTable: clickable rows get focus, a trailing chevron and a label; row actions cell', () => {
  const out = html(h(DataTable, { columns: cols, rows: rows.slice(0, 1), rowKey: (r) => r.id, onRowClick: () => {}, rowLabel: (r) => r.name, rowActions: () => h('span', null, 'ACT') }));
  assert.match(out, /<tr[^>]*tabindex="0"/);
  assert.match(out, /aria-label="rule-a"/);
  assert.match(out, /lucide-chevron-right/);
  assert.match(out, />ACT</);
  const plain = html(h(DataTable, { columns: cols, rows: rows.slice(0, 1), rowKey: (r) => r.id }));
  assert.doesNotMatch(plain, /tabindex/);
  assert.doesNotMatch(plain, /lucide-chevron-right/);
});
test('DataTable: empty state is marked for the audit', () => {
  const out = html(h(DataTable, { columns: cols, rows: [], rowKey: (r) => r.id }));
  assert.match(out, /data-empty-state/);
});

test('Button: icon sizes are square (w-control-* exists in the theme) and render an icon given as children', () => {
  const tw = fs.readFileSync(path.join(root, 'tailwind.config.ts'), 'utf8');
  for (const k of ['xs', 'sm', 'md', 'lg']) assert.match(tw, new RegExp(`width: \\{[\\s\\S]*'control-${k}'`), k);
  assert.match(html(h(Button, { size: 'icon-sm', 'aria-label': 'x' }, h('svg', { 'data-i': '1' }))), /data-i="1"/);
  assert.match(html(h(Button, { size: 'icon-sm', 'aria-label': 'x', icon: h('svg', { 'data-i': '2' }) })), /data-i="2"/);
});

// ---- Dictionaries ----
test('new UI texts exist in both languages', () => {
  const tr = require(path.join(SRC, 'i18n/dictionaries/miscUi.tr.ts')).default.miscUi;
  const en = require(path.join(SRC, 'i18n/dictionaries/miscUi.en.ts')).default.miscUi;
  for (const k of ['expandGroup', 'collapseGroup', 'groupCount', 'group', 'actions']) {
    assert.ok(tr.dataTable[k] && en.dataTable[k], k);
  }
  assert.ok(tr.rowActions.more && en.rowActions.more);
  assert.ok(tr.toolbar.search && en.toolbar.search);
  assert.notEqual(tr.rowActions.more, en.rowActions.more);
});

console.log(`${passed} passed`);
