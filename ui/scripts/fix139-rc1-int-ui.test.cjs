// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.139 rc1 integration: the UI reads the English fields the server added and sends what the server now accepts.
 * - rule-mail channel name: channel_en in the delivery queue and the alert's deliveries;
 * - Guardium restore scan errors: error_en/detail_en; Guardium group member notices: message (localized by fetchWithRetry);
 * - assurance overview: a fact with `at` is formatted (fmtTime), never shown raw;
 * - report export: column_labels sent with the export; Create with AI lists translated column names;
 * - sensitive-group review: admin only in the UI (the auditor stays read-only, no 403 call).
 * Browserless source contract. Usage: node scripts/fix139-rc1-int-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n')[0]); }
}

test('#5: delivery queue and alert deliveries prefer channel_en', () => {
  const outbox = read('src/components/assurance/alerts/OutboxTab.tsx');
  assert.ok(outbox.includes('channel_en?: string;'));
  assert.ok(outbox.includes('<div className="truncate">{pickText(locale, i.channel, i.channel_en)}</div>'));
  const alerts = read('src/components/assurance/alerts/AlertsTab.tsx');
  assert.ok(alerts.includes("render: (d) => loc({ tr: d.channel, en: d.channel_en || '' })"));
});

test('restore scan errors use error_en/detail_en (sync answer and background result)', () => {
  const src = read('src/components/guardium/ArchiveView.tsx');
  assert.ok(src.includes('apiErrorText(res.error) || data.error'));
  assert.ok(src.includes("(locale === 'en' && (data.error_en || data.detail_en)) || restoreErrorText(data.error, locale)"));
  assert.ok(src.includes("(locale === 'en' && (data.result?.error_en || data.result?.detail_en))"));
  const ws = read('src/components/guardium/GuardiumWorkspace.tsx');
  assert.equal((ws.match(/apiErrorText\(scanRes\.error\)/g) || []).length, 2);
});

test('Guardium group members: the server notice is shown (message_en via fetchWithRetry)', () => {
  const src = read('src/components/guardium/GroupsView.tsx');
  assert.equal((src.match(/notifyOk\(result\.data\?\.message \|\| ''\)/g) || []).length, 2);
});

test('#31: overview facts with `at` go through fmtTime', () => {
  const src = read('src/app/assurance/page.tsx');
  assert.ok(src.includes('at?: string;'));
  assert.ok(src.includes('value: f.at ? fmtTime(f.at) : loc({ tr: f.value, en: f.value_en || f.value })'));
});

test('#22: export sends column_labels; Create with AI maps columns through the labels', () => {
  const page = read('src/app/reports/page.tsx');
  assert.ok(page.includes('const { label: columnLabel } = useColumnLabel();'));
  assert.ok(page.includes('format, columns, column_labels, filename, lang: locale'));
  const ai = read('src/components/reports/AIReportBuilder.tsx');
  assert.ok(ai.includes('{columnLabel(c)}</span>'));
});

test('sensitive-group review is admin only in the UI', () => {
  const src = read('src/app/assurance/groups/page.tsx');
  assert.ok(src.includes("canReview={role === 'admin'}"));
  assert.ok(!/canReview=\{[^}]*auditor/.test(src));
});

console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
