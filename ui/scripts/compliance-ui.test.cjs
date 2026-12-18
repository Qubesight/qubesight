// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Audit -> Compliance report UI. Browserless contract tests:
 *  1. The evidence report link matches the report screen's deep link (open/from/to/rp/rv).
 *  2. Every endpoint the UI calls exists in the OpenAPI fragment (45-compliance.yaml).
 *  3. Tab gates: only audit_export + admin/auditor; no tab outside Enterprise.
 *  4. TR/EN dictionary: every t('compliance....') key exists in both languages; the legal note is a visible line.
 *  5. Page model SVG: all three operation types are drawn.
 * Usage: node scripts/compliance-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo
function load(rel) {
  const out = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  return m.exports;
}

const types = load('src/components/assurance/audit/compliance/types.ts');
const sources = ['ComplianceTab.tsx', 'compliance/History.tsx', 'compliance/Results.tsx', 'compliance/Preview.tsx', 'compliance/Customize.tsx', 'compliance/NoteModal.tsx', 'compliance/BundleButton.tsx'].map((f) => read(`src/components/assurance/audit/${f}`)).join('\n');

test('1. report link round-trips through the reports page deep link', () => {
  const href = types.reportHref('Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)', [{ k: 'request_type', v: '~^(DB_SQL|DB_ACCESS)$' }, { k: 'command_class', v: '=DDL' }], '2026-10-30T00:00:00Z', '2026-11-29T00:00:00Z');
  assert.ok(href.startsWith('/reports?'));
  const sp = new URL(href, 'https://x.test').searchParams;
  assert.equal(sp.get('open'), 'Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)');
  assert.equal(sp.get('from'), '2026-10-30T00:00:00Z');
  assert.equal(sp.get('to'), '2026-11-29T00:00:00Z');
  assert.deepEqual(sp.getAll('rp'), ['request_type', 'command_class']);
  assert.deepEqual(sp.getAll('rv'), ['~^(DB_SQL|DB_ACCESS)$', '=DDL']);
  const page = read('src/app/reports/page.tsx');
  for (const k of ["sp.get('open')", "sp.get('from')", "sp.get('to')", "sp.getAll('rp')", "sp.getAll('rv')"]) assert.ok(page.includes(k), `reports page must read ${k}`);
});

serverTest('2. every endpoint the screen calls is documented', () => {
  const spec = read('../cmd/control-plane/internal/apidocs/openapi/45-compliance.yaml');
  const documented = new Set([...spec.matchAll(/^  (\/api\/v1\/assurance\/compliance[^\s:]*):/gm)].map((m) => m[1]));
  const used = new Set();
  for (const m of sources.matchAll(/\$\{BASE\}(\/[a-z/]*)(\$\{[^}]+\}(\/[a-z-]+)?)?/g)) {
    let p = '/api/v1/assurance/compliance' + m[1];
    if (m[2]) p = p.replace(/\/$/, '') + '/{id}' + (m[3] || '');
    used.add(p.replace(/\/$/, ''));
  }
  used.add('/api/v1/assurance/compliance/runs');
  assert.ok(used.size >= 6, `found ${[...used]}`);
  for (const u of used) assert.ok(documented.has(u), `${u} is not in 45-compliance.yaml (documented: ${[...documented]})`);
});

test('3. tab gate: audit_export, admin and auditor only', () => {
  const nav = read('src/lib/nav.ts');
  assert.match(nav, /id: 'compliance', labelKey: 'compliance\.tab', capability: 'audit_export', roles: AUDIT_ROLES/);
  assert.match(nav, /const AUDIT_ROLES[^\n]*'admin'[^\n]*'auditor'|AUDIT_ROLES[^\n]*=/);
});

test('4. dictionary: every key in both languages, legal note on screen', () => {
  const tr = load('src/i18n/dictionaries/compliance.tr.ts').default.compliance;
  const en = load('src/i18n/dictionaries/compliance.en.ts').default.compliance;
  const get = (o, k) => k.split('.').reduce((a, p) => (a && typeof a === 'object' ? a[p] : undefined), o);
  const keys = new Set([...sources.matchAll(/\bt\('compliance\.([\w.]+)'/g)].map((m) => m[1]));
  for (const k of keys) {
    assert.equal(typeof get(en, k), 'string', `EN ${k}`);
    assert.equal(typeof get(tr, k), 'string', `TR ${k}`);
  }
  for (const s of ['evidenced', 'no_events', 'review', 'not_evidenced', 'excluded']) for (const o of [en, tr]) assert.equal(typeof o.status[s], 'string');
  for (const s of ['running', 'done', 'failed', 'cancelled']) for (const o of [en, tr]) assert.equal(typeof o.run[s], 'string');
  for (const s of ['sources', 'evidence', 'bundle', 'summary', 'pdf', 'save']) for (const o of [en, tr]) assert.equal(typeof o.step[s], 'string');
  assert.match(en.legal.note, /not legal advice/);
  assert.match(tr.legal.note, /hukuki danışmanlık/);
  assert.ok(sources.includes("t('compliance.legal.note')"), 'the legal note must be a visible line, not a hint');
  assert.doesNotMatch(read('src/i18n/dictionaries/compliance.en.ts'), /[çğıöşüÇĞİÖŞÜ]/, 'no Turkish letters in the EN dictionary');
});

test('5. preview draws text, rectangle and line operations', () => {
  const src = read('src/components/assurance/audit/compliance/Preview.tsx');
  for (const k of ["o.t === 'r'", "o.t === 'l'", 'textAnchor', 'viewBox']) assert.ok(src.includes(k), k);
});

test('6. one filled primary button: prepare yields to download once a result is shown', () => {
  assert.match(sources, /const prepareVariant = showResult \? 'secondary' : 'primary'/);
  assert.match(sources, /variant="primary" href=\{`\$\{BASE\}\/runs\/\$\{shown\.id\}\/pdf`\}/);
});

test('7. summary text gets thousands separators like the tables (TR ".", EN ",")', () => {
  assert.equal(types.formatNumbers('Dönemde 535806 olay, 23189 istisna.', 'tr'), 'Dönemde 535.806 olay, 23.189 istisna.');
  assert.equal(types.formatNumbers('535806 events', 'en'), '535,806 events');
  assert.equal(types.formatNumbers('1,390 and 535.806 stay', 'en'), '1,390 and 535.806 stay');
  assert.equal(types.formatNumbers('2026-11-23 and 192.0.2.12 and ISO/IEC 27001:2022 and 4.0', 'en'), '2026-11-23 and 192.0.2.12 and ISO/IEC 27001:2022 and 4.0');
  assert.match(read('src/components/assurance/audit/compliance/Results.tsx'), /formatComplianceText\(s\.text/);
});


test('6. evidence bundle and review explanation are on screen', () => {
  const tab = read('src/components/assurance/audit/ComplianceTab.tsx');
  const res = read('src/components/assurance/audit/compliance/Results.tsx');
  const btn = read('src/components/assurance/audit/compliance/BundleButton.tsx');
  assert.ok(tab.includes("t('compliance.reviewHint')") && tab.includes("t('compliance.reviewInfo')"), 'one visible line + InfoHint for what "Review" means');
  assert.ok(tab.includes('<BundleButton'), 'bundle button next to the PDF');
  assert.match(btn, /\$\{BASE\}\/runs\/\$\{run\.id\}\/bundle/, 'bundle download link');
  assert.ok(btn.includes('manifest_sha256') && btn.includes('b.live'), 'size, manifest digest and the live label');
  assert.match(res, /bundleFileHref/, 'exception count links to the bundle CSV');
  assert.ok(types.bundleFileHref(7, 'controls/kvkk/Md.12_1-a/exceptions.csv').includes('path=controls%2Fkvkk'), 'file link is URL-encoded');
  assert.ok(res.includes('compliance-sub-'), 'controls sharing an id show their sub-label');
});

test('7. customize is an admin-only action, reset and copy exist, notes are open to auditors', () => {
  const res = read('src/components/assurance/audit/compliance/Results.tsx');
  assert.match(res, /act\.isAdmin &&[\s\S]{0,400}onCustomize/, 'the customize button is rendered for admins only');
  const c = read('src/components/assurance/audit/compliance/Customize.tsx');
  for (const k of ['PUT', 'DELETE', '/overrides/copy', 'exclude_reason', 'status_note']) assert.ok(c.includes(k), `Customize must use ${k}`);
  assert.ok(c.includes('needReason') && c.includes('needNote'), 'reason and note are mandatory before saving');
  assert.ok(read('src/components/assurance/audit/compliance/NoteModal.tsx').includes('/notes'), 'run notes endpoint');
});

test('8. language and framework selection (2.0.129): the form is the one source; a rerun never uses the old run\'s language or frameworks', () => {
  const tab = read('src/components/assurance/audit/ComplianceTab.tsx');
  assert.doesNotMatch(tab, /rerunBody|const again =/, 'no separate rerun body: Prepare again uses the form');
  assert.match(tab, /const body = \{ frameworks: chosen, \.\.\.periodBody\(\), servers, lang: reportLang,/);
  assert.match(tab, /const reportLang = langSel \?\? uiLang/, 'language = explicit pick, else the interface language');
  assert.match(tab, /syncForm\(r\.params\)/, 'opening a report loads its frameworks, period and scope into the form chips');
  assert.match(tab, /setSel\(p\.frameworks\)/);
  assert.doesNotMatch(tab, /syncForm[\s\S]{0,400}setLangSel/, 'the language is not taken from the old run');
  assert.ok(tab.includes('data-testid="compliance-lang-note"'), 'a report in another language than the UI says so');
  // period round trip
  assert.deepEqual(types.periodFromParams({ from: '2026-11-01T10:07:00Z', to: '2026-12-01T10:07:00Z' }), { preset: '30', from: '', to: '' });
  assert.deepEqual(types.periodFromParams({ from: '2026-11-01T00:00:00Z', to: '2026-11-16T00:00:00Z' }), { preset: 'custom', from: '2026-11-01', to: '2026-11-15' });
});

test('9. status model: "recorded, no events" is its own state, the reason is always on screen, evidence links', () => {
  const res = read('src/components/assurance/audit/compliance/Results.tsx');
  assert.match(res, /no_events: 'info'/);
  assert.ok(res.includes('compliance-why-'), 'the reason is shown under every control that has one, not only for not-evidenced');
  assert.match(res, /c\.status === 'review' \? \(\s*<Notice tone="warn"/, 'review reasons stand out (warning notice, not coloured text)');
  assert.match(res, /platformHref\(c, from, to\)/, 'platform evidence links to QubeSight\'s own page');
  // the linked page filters the EXACT run window (UTC instants, end exclusive), not "local day end 23:59", which would run one day past the run.
  assert.equal(types.platformHref({ platform: 'admin_audit', link: '/assurance/audit?tab=events&sub=records&category=access,export', link_dated: true }, '2026-11-01T00:00:00Z', '2026-12-01T00:00:00Z'),
    '/assurance/audit?tab=events&sub=records&category=access,export&from=2026-11-01T00%3A00%3A00Z&to=2026-12-01T00%3A00%3A00Z');
  // alerts: same categories and "raised in the period", every status (the count includes resolved alerts; the page default only showed open ones)
  const al = types.platformHref({ platform: 'alerts_activity', link: '/assurance/alerts?tab=alerts' }, '2026-11-01T00:00:00Z', '2026-12-01T00:00:00Z');
  assert.ok(al.includes('category=policy,data_activity,authentication') && al.includes('status=all') && al.includes('raised_from=2026-11-01T00%3A00%3A00Z') && al.includes('raised_to=2026-12-01T00%3A00%3A00Z'), al);
  assert.equal(types.platformHref({ platform: 'masking_rules', link: '/assurance/sensitive?tab=masking', link_dated: false }, '2026-11-01T00:00:00Z', '2026-12-01T00:00:00Z'), '/assurance/sensitive?tab=masking');
  // integrity: the records the chain check verified are all audit records of the window
  assert.equal(types.platformHref({ platform: 'audit_integrity', link: '/assurance/audit?tab=events&sub=integrity', link_dated: false }, '2026-11-01T00:00:00Z', '2026-12-01T00:00:00Z'),
    '/assurance/audit?tab=events&sub=records&from=2026-11-01T00%3A00%3A00Z&to=2026-12-01T00%3A00%3A00Z');
  // the displayed period end is the last included day
  assert.equal(types.periodLastDay({ from: '2026-09-01T00:00:00Z', to: '2026-10-04T00:00:00Z' }), '2026-10-03');
  assert.equal(types.periodLastDay({ from: '2026-11-01T11:39:00Z', to: '2026-12-01T11:39:00Z' }), '2026-12-01');
  assert.equal(types.eventsHref(7), '/api/v1/assurance/compliance/runs/7/events');
  assert.equal(types.eventsHref(7, 'gdpr', 'Art.30'), '/api/v1/assurance/compliance/runs/7/events?framework=gdpr&control=Art.30');
  const ev = read('src/components/assurance/audit/EventsTab.tsx');
  assert.ok(ev.includes("sp.get('category')") && ev.includes("sp.get('from')") && ev.includes("sp.get('to')"), 'the audit log opens with the deep-link filters');
  const tr = load('src/i18n/dictionaries/compliance.tr.ts').default.compliance;
  const en = load('src/i18n/dictionaries/compliance.en.ts').default.compliance;
  assert.equal(tr.status.no_events, 'Kayıt altında, bu dönemde olay yok');
  assert.equal(en.status.no_events, 'Recorded, no events in this period');
  for (const o of [tr, en]) assert.match(o.reviewInfo, /no_events|olay yok|no events/i);
  assert.ok(tr.reviewHint.startsWith('İncelenecek') && en.reviewHint.startsWith('Review'), 'one visible line says when a control is "review"');
});

test('10. 2.0.130: status pill is short (full text in the tooltip); plural and number format fixed in the UI', () => {
  const res = read('src/components/assurance/audit/compliance/Results.tsx');
  assert.ok(res.includes('compliance.statusShort.${status}') && res.includes('title={t(`compliance.status.${status}`)}'), 'short label in the pill, full text as title');
  const tr = load('src/i18n/dictionaries/compliance.tr.ts').default.compliance;
  const en = load('src/i18n/dictionaries/compliance.en.ts').default.compliance;
  for (const k of Object.keys(en.status)) {
    assert.ok(tr.statusShort[k] && en.statusShort[k], `statusShort.${k} in both languages`);
    assert.ok(en.statusShort[k].length <= 14 && tr.statusShort[k].length <= 14, `statusShort.${k} must fit the narrow Status column`);
  }
  assert.equal(types.formatComplianceText('1 frameworks · 12 controls', 'en'), '1 framework · 12 controls');
  assert.equal(types.formatComplianceText('1 exceptions in total', 'en'), '1 exception in total');
  assert.equal(types.formatComplianceText('A person must decide: 63825 exception(s).', 'en'), 'A person must decide: 63,825 exceptions.');
  assert.equal(types.formatComplianceText('1 exception(s)', 'en'), '1 exception');
  assert.equal(types.formatComplianceText('63825 istisna(s)', 'tr'), '63.825 istisna');
});

console.log(`SUMMARY ${passed} passed`);
