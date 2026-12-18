// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Reports -> "Create with AI" (source contract, no browser needed).
 *  - first-class tab (nav) + page link; save/schedule carries source:"ai"; AI badge + filter in the catalog
 *  - steps come from real response fields (columns, where_text, unsupported, rule_based); an honest note when there is no model; six examples in the dictionary
 *  - in the report viewer, the person-ticket trigger is tied only to the ai_tickets capability (integration)
 * Usage: node scripts/ai-builder-119.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const page = read('src/app/reports/page.tsx');
const builder = read('src/components/reports/AIReportBuilder.tsx');
const nav = read('src/lib/nav.ts');

test('1. "AI ile oluştur" is a first-class Reports tab, between catalog and deliveries', () => {
  assert.ok(/id: 'catalog'[\s\S]{0,300}id: 'create', labelKey: 'aiBuilder\.tab', capability: 'reports'[\s\S]{0,100}id: 'deliveries'/.test(nav), 'create tab order in nav.ts');
  assert.match(page, /import AIReportBuilder, \{ type BuilderMode \} from '@\/components\/reports\/AIReportBuilder';/);
  assert.match(page, /active === 'create'[\s\S]{0,200}<AIReportBuilder onOpen=\{openFromBuilder\} \/>/);
  assert.match(page, /sp\.get\('tab'\) === 'ai'\) router\.replace\('\/assistant'\)/, 'old ?tab=ai redirect stays');
});

test('2. open / save / schedule reuse the existing viewer + create path; save and schedule mark source "ai"', () => {
  assert.match(page, /\.\.\.\(mode === 'open' \? \{\} : \{ create: question, source: 'ai' as const, schedule: mode === 'schedule', alert: mode === 'alert' \}\)/); // alert mode
  assert.match(page, /newDef\.source = 'ai';[\s\S]{0,80}newDef\.source_prompt = ai\.prompt\.slice\(0, 500\);/);
  assert.match(page, /pending\.source === 'ai' \? \{ prompt: pending\.hint \} : undefined/);
  assert.match(page, /if \(pending\.schedule && onSchedule\)/);
  assert.match(page, /create: question \|\| '', source: 'ai' \}\)/, 'the old dialog marks its reports too');
});

test('3. catalog shows an AI chip, the sentence in the report header, and an AI filter', () => {
  const catalog = read('src/components/reports/ReportCatalog.tsx');
  assert.match(page, /data-testid="report-ai-chip"/, 'list pane item');
  assert.match(catalog, /testId="report-ai-chip"/, 'catalogue row');
  assert.match(page, /testId="report-ai-badge"/, 'report header badge');
  assert.match(page, /aiBuilder\.sourceLine/, 'the source sentence stays reachable (header info hint)');
  assert.match(page, /data-testid="report-filter-ai"/, 'list pane filter');
  assert.match(catalog, /testId: 'report-filter-ai'/, 'catalogue source filter');
  assert.match(page, /aiOnly \? guardiumReports\.filter\(r => r\.source === 'ai'\)/);
  assert.match(page, /source\?: string;\s*source_prompt\?: string;/);
});

test('4. builder steps come from the real response; no model → rule_fallback + visible note; unsupported concepts are flagged', () => {
  assert.match(builder, /rule_fallback: true/);
  assert.match(builder, /res\.rule_based && \(/);
  assert.match(builder, /data-testid="aib-unsupported"/);
  for (const f of ['rep.columns', 'res.where_text', 'res.unsupported', 'res.llm_plan', 'res.total', 'res.took_ms', 'res\\.llm\\.source']) assert.match(builder, new RegExp(f), f);
  assert.match(builder, /data-testid="aib-error"[\s\S]{0,900}aiBuilder\.cannotTitle[\s\S]{0,400}examples/, 'error state keeps the example chips and what the assistant can do');
  assert.match(builder, /data-testid="aib-schedule-ee"/, 'schedule is explained, not silently hidden, without scheduled_reports');
});

test('5. six examples exist in EN and TR; the viewer opens the person-ticket dialog only with capability ai_tickets', () => {
  for (const l of ['en', 'tr']) {
    const d = read(`src/i18n/dictionaries/aiBuilder.${l}.ts`);
    const blk = d.slice(d.indexOf('examples: {'), d.indexOf('},', d.indexOf('examples: {')));
    assert.equal((blk.match(/^\s+\w+: '/gm) || []).length, 6, `${l}: six examples`);
  }
  assert.match(page, /import PersonTicketPlanDialog from/, 'the viewer imports the person-ticket dialog');
  assert.match(page, /ticketsOn = useCapabilities\(\)\.hasCapability\('ai_tickets'\)/, 'gated by ai_tickets');
  assert.match(page, /id: 'report-open-tickets', label: t\('reportsPage\.bar\.openTickets'\), icon: Ticket, onSelect: openTicketsFromRows, hidden: !\(ticketsOn && guardiumResults\.length > 0\)/, 'menu item only with the capability and rows');
});

test('6. (WP-E2) concept filters: hints shown, the six examples use the richer sentences, report chips get readable labels', () => {
  assert.match(builder, /BUILDER_EXAMPLES = \['ddl', 'failed', 'sens', 'rows', 'dormant', 'login'\]/);
  assert.match(builder, /data-testid="aib-hint"/);
  assert.match(builder, /hints\?: \{ key: string; text: Loc \}\[\]/);
  assert.match(page, /param\.key\.startsWith\('qs_'\) \? t\(`aiBuilder\.qs\.\$\{param\.key\}`\)/);
  for (const l of ['en', 'tr']) {
    const d = read(`src/i18n/dictionaries/aiBuilder.${l}.ts`);
    for (const k of ['qs_off_hours', 'qs_sensitive', 'qs_rows', 'qs_accounts', 'qs_dormant', 'qs_login_seq']) assert.ok(d.includes(`${k}:`), `${l}: label for ${k}`);
    for (const k of ['sens', 'rows', 'dormant', 'login']) assert.match(d, new RegExp(`^\\s+${k}: '`, 'm'), `${l}: example ${k}`);
  }
});

console.log(`${passed} passed`);
