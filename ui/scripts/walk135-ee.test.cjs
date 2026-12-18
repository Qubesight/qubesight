// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// 2.0.135 Enterprise walk: source-level guards for the fixes found on the licensed stack (cloud cards, regulations in English, Guardium lines, tables at Text size Large).
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const rd = (p) => fs.readFileSync(path.join(__dirname, '../src', p), 'utf8');

// Event Hub / Kinesis / CloudWatch cards share one full-width column (they were three different centred widths).
for (const f of ['streams/EventHubView.tsx', 'streams/KinesisView.tsx', 'streams/CloudWatchLogsView.tsx']) {
  const s = rd('components/' + f);
  assert.ok(!/space-y-3 max-w-[0-9a-z]+ mx-auto/.test(s), f + ': card list must use the page width');
  assert.ok(s.includes('space-y-3 w-full min-w-0'), f + ': full-width card list');
}
const cwl = rd('components/streams/CloudWatchLogsView.tsx');
assert.ok(/<span className="truncate">\{g\.last_error\}<\/span>/.test(cwl), 'CloudWatch last error truncates with an ellipsis inside a flex cell');
assert.ok(/whitespace-nowrap \$\{g\.lag_seconds > 600/.test(cwl), 'lag value never wraps ("4,569 / s")');

// Turkish regulation names are shown in English on English screens everywhere they are listed.
const fnd = rd('components/assurance/sensitive/FindingsTab.tsx');
assert.ok(!/f\.regulations\.join/.test(fnd), 'findings regulations go through regulationsText');
assert.ok(rd('components/assurance/alerts/RulesTab.tsx').includes('regulationsText(r.regulations, locale'), 'alert rule regulations localised');

// Guardium: CM line wraps between items, never inside "not_configured"; raw status keys are translated; listener address never splits "5140".
// The CM / archive facts are table columns now (GuardiumSourcesPanel), so nothing wraps inside a value; the address cells keep their test ids.
const ws = rd('components/guardium/GuardiumSourcesPanel.tsx');
assert.ok(ws.includes('data-testid="guardium-cm-line"') && ws.includes('data-testid="guardium-archive-line"'), 'CM/archive addresses are their own columns');
assert.ok(!/<span aria-hidden>\u2022<\/span>/.test(ws) && !ws.includes('\u2022'), 'no bullet chain in the Guardium source rows');
for (const l of ['en', 'tr']) assert.ok(/not_configured:/.test(rd(`i18n/dictionaries/values.${l}.ts`)), 'values.status.not_configured in ' + l);
assert.ok(rd('components/guardium/LiveIngestView.tsx').includes('data-testid="snmp-listen-addr"'), 'listener address keeps host:port together');
assert.ok(!rd('i18n/dictionaries/policiesUi.tr.ts').includes('(Add Rule)'), 'no English suffix in the Turkish "new rule" title');

// Policy editor: flat sections (hairline), no bordered accordion boxes, neutral +/- buttons.
const pv = rd('components/guardium/PoliciesView.tsx');
assert.ok(!pv.includes('bg-surface-2/50 hover:bg-surface-2/80'), 'accordion header band removed');
assert.ok(!pv.includes('border border-border rounded-lg overflow-hidden bg-surface/80'), 'accordion box removed');
assert.ok(!rd('components/guardium/CriteriaBuilder.tsx').includes('rounded-full bg-info'), 'criteria +/- buttons are neutral');

// Sensitive > Data sources: last-scan date never cut; Audit events date range has room; donut centre number fits the ring.
assert.ok(rd('components/assurance/sensitive/DataSourcesTab.tsx').includes("title={t('assurance.sensitive.scan.nextScan'"), 'last scan column keeps its date');
assert.ok((rd('components/assurance/audit/EventsTab.tsx').match(/w-\[188px\]"><TextInput type="datetime-local"/g) || []).length === 2, 'audit date range: both inputs keep a fixed width that fits a full date and time');
assert.ok(rd('components/charts/Donut.tsx').includes('centerFontPx'), 'donut centre number scales to the ring');

// Security > detection categories: a table with the name in its own column (cut with a tooltip) and the basis as a badge column.
const sd = rd('components/dashboards/SecWidgets.tsx');
assert.ok(sd.includes('testId="sec-cat-basis"') && sd.includes('title={c.label}') && sd.includes('rowTestId="sec-cat-row"'), 'category names are not cut by a fixed basis column');
// Performance heat grid: rows at least 12 px so the day labels never overlap at Text size Large.
const sh = rd('components/dashboards/shared.tsx');
assert.ok(sh.includes('minmax(12px,1fr)') && sh.includes('min-h-[12px]'), 'heat grid row minimum');
assert.ok(rd('components/dashboards/OptWidgets.tsx').includes('<XAxis dataKey="label" {...xAxisProps} interval={0} />'), 'response-time bucket axis shows every bucket label');
console.log('walk135-ee: ok');
