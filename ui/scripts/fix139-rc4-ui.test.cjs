// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.139 rc4 (full pre-sign test, tracks B and C): source contracts for the UI side of the fixes.
 * - FB7: a delivery created from Scheduled deliveries -> New carries the picked report's saved filters and search;
 *        the report's own filters cannot be removed in the editor.
 * - FB3 / FC1: the alerts list pages on the server, shows the server total and the shared pager; "Resolved (24 h)" filters on the server.
 * - FB1: the "Successful logins" tile opens the logins_ok list (the tile's filter), not all login attempts.
 * - FB2: the Sessions list labels its "(bilinmeyen)" row like the other lists.
 * - FB8: the session timeline echoes prev_disc_at / next_conn_at of its key when it pages and exports.
 * - FB4/FB5: the screen export names its filters in the UI language; the TR session_id label is translated.
 * - FB6: the alarm detail sample headers use the report table's column labels (UI language).
 * - FC3: Identity names roles by their labels (no "admin/access manager", no "Admin accounts").
 * - FB9: mind map session nodes are keyed by the session life (key) and read their events within it (scripts/mindmap-tree.test.cjs builds the tree).
 * - FA1: the DataTable scroll box is the containing block of its sr-only header labels (no sideways page scroll at phone width).
 * - FA2: System -> Update shows the loading skeleton until the updater status arrives.
 * Usage: node scripts/fix139-rc4-ui.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n').join('\n      ')); }
}

test('FB7: picking a report in the delivery editor carries its saved filters', () => {
  const s = read('src/components/reports/ReportDeliveries.tsx');
  assert.match(s, /type ReportOption = ReportTextFields & \{ builtin\?: boolean; saved_params\?: ParamItem\[\] \}/);
  assert.match(s, /export function reportFloor\(saved: ParamItem\[\] \| undefined\)/);
  const i = s.indexOf('const floor = reportFloor(reports.find((r) => r.report_name === v)?.saved_params);');
  assert.ok(i > 0, 'onChange resolves the picked report');
  const block = s.slice(i, i + 700);
  assert.match(block, /: floor\.params,/);
  assert.match(block, /: floor\.search,/);
  assert.doesNotMatch(block, /COMPLIANCE_DELIVERY \? \[\{ key: 'lang', value: 'tr' \}\] : \[\]/, 'no empty params for a catalogue report');
});

test('FB7: the report\'s own filters have no remove button in the editor', () => {
  const s = read('src/components/reports/ReportDeliveries.tsx');
  assert.match(s, /const floorKeys = useMemo\(/);
  assert.match(s, /\{!floorKeys\.has\(p\.key\) && \(\s*<button/);
});

test('FB3/FC1: alerts list pages on the server with the total and the shared pager', () => {
  const s = read('src/components/assurance/alerts/AlertsTab.tsx');
  assert.match(s, /const PAGE = 50;/);
  assert.match(s, /resolved_hours: resolved24 \? 24 : '', limit: PAGE, offset: page \* PAGE/);
  assert.doesNotMatch(s, /limit: resolved24 \? 500 : 200/, 'no fixed 200-row cap');
  assert.doesNotMatch(s, /inLastDay/, 'no client-side 24 h filter over one page');
  assert.match(s, /countN', \{ n: fmtNum\(total\) \}/, 'count is the server total, not the page length');
  assert.match(s, /<Pager page=\{page\} size=\{PAGE\} total=\{total\} onPage=\{setPage\} testId="alerts-pager" \/>/);
  assert.match(s, /paging\.key === filterKey \? paging\.page : 0/, 'a filter change starts at page 1');
});

test('FB1: Successful logins tile opens the logins_ok list', () => {
  const s = read('src/components/dashboards/AuditWidgets.tsx');
  assert.match(s, /onClick=\{\(\) => a\.setListKind\('logins_ok'\)\} testId="audit-stat-logins"/);
  assert.match(s, /logins_ok: t\('dashAudit\.loginOkTile'\)/);
  assert.match(read('src/components/dashboards/InventoryActions.tsx'), /'logins' \| 'logins_ok' \| 'failed_logins'/);
  assert.match(read('../cmd/control-plane/internal/api/analytics_dash_list.go'), /"logins_ok": \{[^\n]*\n\s*return rg\.fw\(\) \+ " AND " \+ dashLoginTypes \+ " AND NOT " \+ dashLoginFailed/);
});

test('FB2: Sessions list rows are labelled (Unknown in EN)', () => {
  assert.match(read('src/components/dashboards/AuditWidgets.tsx'), /const labelled = new Set<InvKind>\(\[[^\]]*'sessions'[^\]]*\]\)/);
});

test('FB8: timeline key carries the reused-id boundary rows when paging and exporting', () => {
  const s = read('src/components/sessionTimeline/SessionTimelinePanel.tsx');
  assert.match(s, /prev_disc_at\?: string; next_conn_at\?: string \}/);
  assert.match(s, /if \(k\.prev_disc_at\) p\.set\('prev_disc_at', k\.prev_disc_at\);/);
  assert.match(s, /if \(k\.next_conn_at\) p\.set\('next_conn_at', k\.next_conn_at\);/);
});

test('FB9: mind map uses the life key for identity and the life bounds for events', () => {
  assert.match(read('src/components/dashboards/mindmap/types.ts'), /export function sessionEventParams\(s: MmSession\)/);
  const tree = read('src/components/dashboards/mindmap/tree.ts');
  assert.match(tree, /nodeIds\.session\(s\.key\)/);
  assert.match(tree, /nodeIds\.op\(s\.key, op\.verb\)/);
  const um = read('src/components/dashboards/mindmap/UserMindmap.tsx');
  assert.match(um, /\.\.\.sessionEventParams\(p\.s\), verb: p\.op\.verb/);
  assert.doesNotMatch(um, /session: p\.s\.id/);
  const dp = read('src/components/dashboards/mindmap/DetailPanel.tsx');
  assert.doesNotMatch(dp, /session: (s|payload\.s)\.id, (kind|verb)/);
  assert.match(dp, /at: s\.events_from \|\| s\.opened_at, session: s\.id, server: s\.events_server \|\| s\.server_ip/);
  assert.match(read('src/components/dashboards/mindmap/SessionTimeline.tsx'), /onClick=\{\(\) => onSelect\(s\.key\)\}/);
});

test('FB4/FB5: export sends filter labels; TR session_id label is Turkish', () => {
  const s = read('src/app/reports/page.tsx');
  assert.match(s, /for \(const k of Object\.keys\(\(base\.parameters as Record<string, unknown> \| undefined\) \|\| \{\}\)\) \{\s*const l = columnLabel\(k\);/);
  assert.match(read('src/i18n/dictionaries/reportsUi.tr.ts'), /session_id: \{ label: 'Oturum kimliği'/);
  assert.match(read('../cmd/control-plane/internal/api/guardium_report_export.go'), /tx\.filterSummary\(d, job\.labels\)/);
});

test('FB6: alarm detail sample headers are translated column labels', () => {
  const s = read('src/components/assurance/alerts/ReportAlertExtras.tsx');
  assert.match(s, /const \{ label: columnLabel \} = useColumnLabel\(\);/);
  assert.match(s, /\{columnLabel\(c\)\}<\/th>/);
});

test('FC3: Identity role words are role labels', () => {
  assert.match(read('src/i18n/dictionaries/mfa.en.ts'), /privilegedShort: 'Administrator accounts'/);
  assert.doesNotMatch(read('src/i18n/dictionaries/assurance.en.ts'), /admin\/access manager/);
  assert.doesNotMatch(read('src/i18n/dictionaries/assurance.tr.ts'), /admin\/erişim yöneticisi/);
  assert.doesNotMatch(read('../cmd/control-plane/internal/api/assurance_identity.go'), /grant admin\/access manager/);
});

test('FA1: DataTable scroll box is relative so sr-only header labels stay inside it', () => {
  const s = read('src/components/ui/DataTable.tsx');
  assert.match(s, /<div className="relative overflow-x-auto custom-scrollbar">/);
  // every sr-only header label sits inside that box (after it in the source, before the table ends)
  const box = s.indexOf('relative overflow-x-auto custom-scrollbar');
  const end = s.indexOf('</table>', box);
  for (const m of s.matchAll(/<span className="sr-only">\{t\('miscUi\.dataTable\.(actions|group)'\)\}<\/span>/g)) {
    assert.ok(m.index > box && m.index < end, `${m[1]} label inside the scroll box`);
  }
});

test('FA2: Update -> Installed version shows the loading skeleton until the status arrives', () => {
  const s = read('src/components/settings/PatchManagementView.tsx');
  assert.match(s, /import \{ SkeletonText \} from '@\/components\/ui\/Skeleton';/);
  const i = s.indexOf("{sub === 'update' && !st && !updaterDown && !reconnecting && (");
  assert.ok(i > 0, 'loading card while st is null');
  const block = s.slice(i, i + 400);
  assert.match(block, /testId="patch-current-loading"/);
  assert.match(block, /<CardHeader title=\{t\('patch\.current\.title'\)\} \/>/);
  assert.match(block, /<SkeletonText lines=\{4\} \/>/);
  assert.ok(s.indexOf("{sub === 'update' && st && (") > i, 'the real card follows');
});

console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
