// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI contract tests (browserless):
 * - singular unit keys (reportAlert.win/sched.<unit>One) exist in both languages, no raw key is visible
 * - mapping of texts left in Turkish in the English UI (built-in group names, placeholders, deviation sentences); *_en fields are used
 * - the data sources table is compact (title on truncated values), the status and actions columns stay
 * - masking history detail is never empty
 * - the auto-update card shows the live version and marks the old check
 * - trial/evaluation wording
 * - "Create paused" in the create-alert dialog
 * - Oracle db = schema duplicate
 * - masking: the "Setup required" group; the empty state says its reason
 * - visible edit/pause/delete on scheduled deliveries
 * Usage: node scripts/fix130-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-fix130-'));
function load(rel) {
  const out = path.join(tmp, rel.replace(/[\\/]/g, '_').replace(/\.tsx?$/, '.js'));
  if (!fs.existsSync(out)) {
    const js = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText.replace(/require\(["']\.\/(\w+)["']\)/g, (_m, n) => `require(${JSON.stringify(path.join(tmp, 'src_lib_' + n + '.js'))})`);
    fs.writeFileSync(out, js);
  }
  return require(out);
}
// dependency order: enText first
load('src/lib/enText.ts');
const enText = load('src/lib/enText.ts');
const dbObject = load('src/lib/dbObject.ts');
const maskingView = load('src/lib/maskingView.ts');
const dict = (name, lang) => load(`src/i18n/dictionaries/${name}.${lang}.ts`).default;

test('5. reportAlert singular unit keys exist in both languages (no raw keys)', () => {
  for (const lang of ['en', 'tr']) {
    const ra = dict('reportAlert', lang).reportAlert;
    for (const u of ['minutes', 'hours', 'days']) assert.ok(ra.win[`${u}One`], `${lang} win.${u}One`);
    for (const u of ['minutes', 'hours']) assert.ok(ra.sched[`${u}One`], `${lang} sched.${u}One`);
  }
  const en = dict('reportAlert', 'en').reportAlert;
  assert.equal(en.sched.intervalOne.replace('{unit}', en.sched.hoursOne), 'Every hour');
  assert.equal(en.win.lastOne.replace('{unit}', en.win.hoursOne), 'Last hour');
  const keys = read('scripts/i18n-keys.cjs');
  assert.ok(keys.includes('reportAlert.win.${u}One') && keys.includes('reportAlert.sched.${u}One'), 'check:i18n covers the singular variants');
});

test('6. built-in group names and placeholders map to English; *_en fields win', () => {
  assert.equal(enText.groupNameForLocale('Düzenleme – SOX', undefined, 'en'), 'Regulation – SOX');
  assert.equal(enText.groupNameForLocale('Duzenleme - SOX', undefined, 'en'), 'Regulation – SOX');
  assert.equal(enText.groupNameForLocale('Sinif - Kisisel veri (PII)', undefined, 'en'), 'Class – Personal data (PII)');
  assert.equal(enText.groupNameForLocale('Düzenleme – SOX', undefined, 'tr'), 'Düzenleme – SOX');
  assert.equal(enText.groupNameForLocale('Özel grup', undefined, 'en'), 'Özel grup');
  assert.equal(enText.groupNameForLocale('x', 'My group', 'en'), 'My group');
  assert.equal(enText.maskingPlaceholdersEN('GRANT SELECT ON [<sema>].[<tablo>] TO <maskeleme_kullanicisi>;'), 'GRANT SELECT ON [<schema>].[<table>] TO <masking_user>;');
  assert.equal(enText.pickText('en', 'katalogda maske yok (removed)', ''), 'No mask in the catalog (removed)');
  assert.equal(enText.pickText('en', 'tr', 'en text'), 'en text');
  assert.equal(enText.pickText('tr', 'tr', 'en text'), 'tr');
  const mk = read('src/components/assurance/sensitive/MaskingTab.tsx');
  for (const f of ['lock_en', 'preflight_en', 'catalog_note_en', 'last_error_en', 'error_en', 'detail_en', 'warnings_en', 'grants_en', 'blocked_en']) assert.ok(mk.includes(f), `MaskingTab uses ${f}`);
  assert.ok(read('src/components/assurance/groups/GroupsView.tsx').includes('groupNameForLocale(h.group_name'), 'Groups > History maps group names');
  assert.ok(read('src/components/assurance/alerts/OutboxTab.tsx').includes('title_en'), 'Delivery queue uses title_en');
});

test('7. Data sources table is compact: truncation with title, status and actions columns present', () => {
  const src = read('src/components/assurance/sensitive/DataSourcesTab.tsx');
  assert.ok(!/whitespace-nowrap">\s*\n\s*<span className="font-semibold"/.test(src), 'old one-line wide server cell is gone');
  assert.ok(src.includes('data-testid="source-server-cell"') && src.includes('truncate'), 'server cell truncates');
  assert.match(src, /title=\{x\.last_error\}/, 'long error truncated with tooltip');
  assert.ok(src.includes("key: 'state'") && src.includes('rowActions='), 'status column and a trailing actions cell');
  assert.ok(!/line-clamp-2/.test(src), 'no 2-line wrapping error cell (rows stay compact)');
});

test('13. Masking history detail is never empty for drift events', () => {
  const lab = (k) => ({ removed: 'Mask removed' }[k] || k);
  const ev = (o) => ({ id: 1, target_id: 't', action: 'drift', actor: 'admin', outcome: 'failure', ddl: [], details: {}, at: '', ...o });
  assert.equal(maskingView.eventDetail(ev({ details: { kind: 'removed' } }), 'en', lab, 'none'), 'Mask removed');
  assert.equal(maskingView.eventDetail(ev({ details: { kind: 'weakened', detail: 'partial(12)' } }), 'en', lab, 'none'), 'weakened: partial(12)');
  assert.equal(maskingView.eventDetail(ev({ ddl: ['ALTER x'] }), 'en', lab, 'none'), 'ALTER x');
  assert.equal(maskingView.eventDetail(ev({ details: {} }), 'en', lab, 'none'), 'none');
  for (const lang of ['en', 'tr']) assert.ok(dict('masking', lang).masking.history.noDetail, `${lang} noDetail`);
});

test('14. Automatic updates card shows the live installed version and marks the stale check', () => {
  const src = read('src/components/settings/AutoUpdatePanel.tsx');
  assert.ok(src.includes('installedVersion || st.installed'), 'live version wins');
  assert.ok(src.includes('channel-check-stale') && src.includes('channel-stale'));
  assert.ok(read('src/components/settings/PatchManagementView.tsx').includes('installedVersion={st?.installed_version}'));
  for (const lang of ['en', 'tr']) { const c = dict('patch', lang).patch.channel.status; assert.ok(c.checkedBefore && c.staleHint.includes('{version}')); }
});

test('15. no "trial"/"evaluation" wording for test sign-in and source health', () => {
  const as = dict('assurance', 'en').assurance, at = dict('assurance', 'tr').assurance;
  assert.equal(as.identity.ldapTestLogin, 'Test sign-in');
  assert.equal(at.identity.ldapTestLogin, 'Sınama girişi');
  assert.ok(!/trial/i.test(JSON.stringify(dict('sso', 'en'))), 'SSO EN has no "trial"');
  assert.ok(!/deneme girişi/i.test(JSON.stringify(dict('sso', 'tr'))), 'SSO TR has no "deneme girişi"');
  // The reference line is a label/value pair now: the mode's label still says "Status", next to "Reference".
  assert.ok(/^Status /.test(as.sources.modeTitle), 'source health mode label says Status');
  assert.equal(as.sources.referenceLabel, 'Reference');
});

test('17. report alert dialog: "Create paused" sends enabled:false on create only', () => {
  const src = read('src/components/reports/ReportAlertDialog.tsx');
  assert.ok(src.includes('report-alert-create-paused') && src.includes('enabled: !e.target.checked') && src.includes('{!d.id && !tryOnly && ('));
  for (const lang of ['en', 'tr']) assert.ok(dict('reportAlert', lang).reportAlert.dialog.createPaused);
});

test('18. Oracle db = schema duplicates collapse', () => {
  assert.equal(dbObject.dbObject('QS129_OWN', 'QS129_OWN.MUSTERI'), 'QS129_OWN.MUSTERI');
  assert.equal(dbObject.dbObject('crm', 'dbo.MUSTERI'), 'crm.dbo.MUSTERI');
  assert.equal(dbObject.dbObject('', 'hr.salary'), 'hr.salary');
  assert.equal(dbObject.maskColumnName({ db: 'QS129_OWN', schema: 'QS129_OWN', table: 'MUSTERI', column: 'KART_NO' }), 'QS129_OWN.MUSTERI.KART_NO');
  assert.equal(dbObject.maskColumnName({ db: 'FREEPDB1', schema: 'QS129_OWN', table: 'MUSTERI', column: 'KART_NO' }), 'FREEPDB1:QS129_OWN.MUSTERI.KART_NO');
  assert.equal(dbObject.maskColumnName({ db: 'QS129_OWN', schema: 'QS129_OWN', table: 'QS129_OWN.MUSTERI', column: 'KART_NO' }), 'QS129_OWN.MUSTERI.KART_NO');
  assert.equal(dbObject.maskColumnName({ db: 'qs129_mask', schema: 'dbo', table: 'musteri', column: 'iban' }), 'qs129_mask:dbo.musteri.iban');
});

test('3. Masking "Needs setup" group lists capable-but-failing sources; none-state stays hidden', () => {
  const caps = [
    { target_id: 'a', state: 'ready', available: true },
    { target_id: 'b', state: 'not_created', available: false },
    { target_id: 'c', state: 'none', available: false },
    { target_id: 'd', state: 'unknown', available: false },
  ];
  assert.deepEqual(maskingView.needsSetupCaps(caps).map((c) => c.target_id), ['b', 'd']);
  const mk = read('src/components/assurance/sensitive/MaskingTab.tsx');
  assert.ok(mk.includes('data-testid="masking-needs-setup"') && mk.includes('masking-needs-setup-cred') && mk.includes('c.reason_en') && mk.includes('c.fix_en'));
  assert.ok(mk.includes('masking.noSuggestionsNeedsSetup'), 'empty state says why (12)');
  assert.ok(mk.includes('data-testid="masking-cred-missing"'), 'credential dialog shows the missing rights');
  for (const lang of ['en', 'tr']) { const m = dict('masking', lang).masking; assert.ok(m.needsSetup.title && m.needsSetup.info && m.noSuggestionsNeedsSetup.includes('{list}')); }
  assert.equal(dict('masking', 'tr').masking.needsSetup.title, 'Kurulum gerekli');
});

test('new. scheduled deliveries rows have visible edit, pause/resume and delete', () => {
  const src = read('src/components/reports/ReportDeliveries.tsx');
  // Pause/resume is the row's switch; edit and delete are labelled items of the row's overflow menu (RowActions draws it in a portal,
  // so no scroll container clips it).
  assert.ok(src.includes("testId: 'delivery-toggle'"), 'delivery-toggle');
  for (const id of ['delivery-edit', 'delivery-delete', 'delivery-send', 'delivery-send-me', 'delivery-history', 'delivery-open-report']) assert.ok(src.includes(`id: '${id}'`), id);
  assert.match(src, /<RowActions/);
  assert.ok(!/absolute right-0 top-9/.test(src), 'no clipped absolute menu');
});

test('9/10. compliance short status labels exist (covered in compliance-ui.test.cjs)', () => {
  for (const lang of ['en', 'tr']) assert.ok(Object.keys(dict('compliance', lang).compliance.statusShort).length === 5);
});

fs.rmSync(tmp, { recursive: true, force: true });
console.log(`SUMMARY ${passed} passed`);
