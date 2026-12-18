// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI tests (browserless contract):
 * Role-aware lock text: a tab/page the role cannot use does NOT say it is an Enterprise feature (it says it is unavailable for the role); the Enterprise text
 * appears only when the edition lacks the capability. Every tab x every built-in role x two edition tables.
 * Usage: node scripts/fix133-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const ts = require('typescript');

const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const src = path.join(root, 'src');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo
const compile = (file) => ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true } }).outputText;
for (const ext of ['.ts', '.tsx']) require.extensions[ext] = (m, file) => m._compile(compile(file), file);
let FAKE_LOCALE = 'tr';
const fakeI18n = path.join(__dirname, '__fake_i18n133__.js');
const fakeTz = path.join(__dirname, '__fake_tz133__.js');
require.cache[fakeI18n] = { id: fakeI18n, filename: fakeI18n, loaded: true, exports: { getStaticLocale: () => FAKE_LOCALE, translate: (k) => (k === 'i18nExtra.lib.perSecond' ? '/s' : k) } };
require.cache[fakeTz] = { id: fakeTz, filename: fakeTz, loaded: true, exports: { formatZoned: () => '', formatZonedDateTime: () => '', parseServerDate: () => null } };
const fakeCaps = path.join(__dirname, '__fake_caps133__.js');
const origResolve = Module._resolveFilename;
Module._resolveFilename = function (req, parent, ...rest) {
  if (req === './capabilities' && parent && /nav\.ts$/.test(parent.filename)) return fakeCaps;
  if (req === '@/i18n') return fakeI18n;
  if (req === '@/lib/timezone') return fakeTz;
  if (req.startsWith('@/')) return origResolve.call(this, path.join(src, req.slice(2)), parent, ...rest);
  return origResolve.call(this, req, parent, ...rest);
};
// Only the rule evaluator is identical to the real code (not a copy of capabilities.ts: it is read from the file and compiled).
const capsSrc = read('src/lib/capabilities.ts');
const ruleList = /export function capabilityRuleList[\s\S]*?\n}\n/.exec(capsSrc)[0];
const ruleAllows = /export function capabilityRuleAllows[\s\S]*?\n}\n/.exec(capsSrc)[0];
require.cache[fakeCaps] = { id: fakeCaps, filename: fakeCaps, loaded: true, exports: new Function(`const exports={};${ts.transpileModule(ruleList + ruleAllows, { compilerOptions: { module: ts.ModuleKind.None, target: ts.ScriptTarget.ES2019 } }).outputText.replace(/export /g, '')};exports.capabilityRuleAllows=capabilityRuleAllows;return exports;`)() };
const nav = require(path.join(src, 'lib/nav.ts'));
const dict = (name, lang) => require(path.join(src, `i18n/dictionaries/${name}.${lang}.ts`)).default;
const flat = (o, p = '', out = {}) => { for (const [k, v] of Object.entries(o)) typeof v === 'string' ? (out[p + k] = v) : flat(v, p + k + '.', out); return out; };
const EN = {}; const TR = {};
for (const f of fs.readdirSync(path.join(src, 'i18n/dictionaries'))) {
  const m = /^(.+)\.(en|tr)\.ts$/.exec(f); if (!m) continue;
  Object.assign(m[2] === 'en' ? EN : TR, flat(dict(m[1], m[2])));
}

const ROLES = ['admin', 'analyst', 'dba', 'auditor', 'access_manager', 'operator', 'viewer'];
const ctxFor = (role, caps) => ({ hasCapability: (id) => caps === 'all' || (caps || []).includes(id), hasGuardiumLive: true, hasGuardiumArchive: true, role: nav.canonicalRole(role) });
const ENTERPRISE_WORD = /enterprise/i;

test('B5. every hub tab x every built-in role x (community: nothing enabled | enterprise: all): reason and lock text', () => {
  let rows = 0;
  for (const hub of Object.keys(nav.HUB_TABS)) {
    for (const tab of nav.HUB_TABS[hub]) {
      for (const role of ROLES) {
        for (const [edition, caps] of [['community', []], ['enterprise', 'all']]) {
          const ctx = ctxFor(role, caps);
          const roleOk = tab.roles ? tab.roles.includes(ctx.role) : ctx.role !== 'access_manager';
          const reason = nav.gateDenial(tab, ctx);
          if (!roleOk) assert.equal(reason, 'role', `${hub}/${tab.id} ${role} ${edition}`);
          else if (reason !== null) assert.equal(reason, 'capability', `${hub}/${tab.id} ${role} ${edition}`);
          if (reason === null) continue;
          rows++;
          const k = nav.lockKeys(reason, edition === 'community');
          for (const [lang, D] of [['en', EN], ['tr', TR]]) {
            const title = D[k.title]; const msg = D[k.message];
            assert.ok(title && msg, `${lang} text missing for ${k.title} / ${k.message}`);
            if (reason === 'role') {
              assert.ok(!ENTERPRISE_WORD.test(title + ' ' + msg), `${hub}/${tab.id} ${role} ${edition} ${lang}: role denial says Enterprise: ${title} / ${msg}`);
              assert.ok(lang === 'en' ? /role/i.test(msg) && /administrator/i.test(msg) : /rol/i.test(msg) && /yönetici/i.test(msg), msg);
            } else if (edition === 'community') {
              assert.ok(ENTERPRISE_WORD.test(title), `${lang}: community capability lock must say Enterprise: ${title}`);
            } else {
              assert.ok(!ENTERPRISE_WORD.test(title), `${lang}: enterprise capability lock must not claim Enterprise: ${title}`);
            }
          }
        }
      }
    }
  }
  assert.ok(rows > 200, `table too small: ${rows}`);
});

test('B5. the named tabs: License, Notifications, Retention, Update, Deliveries, Compliance never say Enterprise to a role that may not use them', () => {
  const find = (hub, id) => nav.HUB_TABS[hub].find((x) => x.id === id);
  const named = [['settings', 'license'], ['settings', 'notify'], ['data', 'retention'], ['system', 'patch'], ['reports', 'deliveries'], ['audit', 'compliance']];
  for (const [hub, id] of named) {
    const tab = find(hub, id);
    assert.ok(tab, `${hub}/${id} exists`);
    for (const role of ROLES) {
      const ctx = ctxFor(role, []);
      const roleOk = tab.roles ? tab.roles.includes(ctx.role) : ctx.role !== 'access_manager';
      const reason = nav.gateDenial(tab, ctx);
      if (!roleOk) {
        assert.equal(reason, 'role', `${hub}/${id} ${role}`);
        const k = nav.lockKeys(reason, true);
        assert.ok(!ENTERPRISE_WORD.test(EN[k.title] + EN[k.message] + TR[k.title] + TR[k.message]), `${hub}/${id} ${role}`);
      }
    }
  }
  // access_manager is denied License/Notifications (identity-only role); auditor is denied Retention and Update.
  assert.equal(nav.gateDenial(find('settings', 'license'), ctxFor('access_manager', 'all')), 'role');
  assert.equal(nav.gateDenial(find('data', 'retention'), ctxFor('auditor', 'all')), 'role');
  assert.equal(nav.gateDenial(find('system', 'patch'), ctxFor('viewer', 'all')), 'role');
  // The admin in Community with a missing capability still gets the Enterprise text.
  const sched = find('reports', 'deliveries');
  assert.equal(nav.gateDenial(sched, ctxFor('admin', [])), 'capability');
  assert.equal(nav.gateDenial(sched, ctxFor('admin', 'all')), null);
});

test('B5. every leaf: role reason first, hub leaf with every tab role-denied reads as role, page-scope keys exist in both languages', () => {
  for (const g of nav.NAV) {
    for (const leaf of g.items) {
      for (const role of ROLES) {
        for (const caps of [[], 'all']) {
          const ctx = ctxFor(role, caps);
          const r = nav.leafDenial(leaf, ctx);
          const visible = nav.leafVisible(leaf, ctx);
          assert.equal(r === null, visible, `${leaf.id} ${role}: leafDenial and leafVisible disagree`);
          if (r) for (const community of [true, false]) {
            const k = nav.lockKeys(r, community, 'page');
            assert.ok(EN[k.title] && EN[k.message] && TR[k.title] && TR[k.message], `${leaf.id} keys`);
            if (r === 'role') assert.ok(!ENTERPRISE_WORD.test(EN[k.title] + EN[k.message] + TR[k.title] + TR[k.message]));
          }
        }
      }
    }
  }
  assert.equal(nav.leafForPath('/assistant').id, 'assistant');
  assert.equal(nav.leafForPath('/assistant/hub').id, 'ai-hub');
});

test('B5. the old ambiguous aside "or it is not available for your role" is gone from the Community lock text', () => {
  assert.ok(!/or it is not available for your role/i.test(EN['hubs.blocked.community']));
  assert.ok(!/ya da rolünüz için kullanılamıyor/i.test(TR['hubs.blocked.community']));
  assert.ok(!/or for your role/i.test(EN['hubs.blocked.message']));
});

test('Updater: every message the updater/patch packages can emit (generated Go fixture) has a Turkish text, not the generic fallback', () => {
  const upd = require(path.join(src, 'lib/updaterText.ts'));
  const msgs = JSON.parse(read('scripts/fixtures/updater-messages.json'));
  assert.ok(msgs.length > 150, `fixture too small: ${msgs.length}`);
  const missing = msgs.filter((m) => !upd.updaterTextTR(m));
  assert.deepEqual(missing, [], `${missing.length} updater messages without a Turkish text`);
  // The Turkish text of a known message contains no English update-service sentence leftovers.
  for (const m of msgs.slice(0, 40)) {
    const tr = upd.updaterTextTR(m);
    assert.ok(!/\b(?:is not|could not|failed to|must be|already running)\b/i.test(tr), `${m} -> ${tr}`);
  }
});

test('Password policy violations: the English UI picks message_en per item (Users tab)', () => {
  const s = read('src/components/assurance/identity/UsersTab.tsx');
  assert.equal((s.match(/locale === 'en' && v\.message_en \? v\.message_en : v\.message/g) || []).length, 2);
});

test('Number formatting follows the UI language everywhere the shared helpers are used (Retention: bytes and percent)', () => {
  const f = require(path.join(src, 'lib/format.ts'));
  const gb = 42.5 * 1024 ** 3;
  FAKE_LOCALE = 'tr';
  assert.equal(f.fmtBytes(gb), '42,50 GB');
  assert.equal(f.fmtFixed(1.5, 1), '1,5');
  assert.equal(f.fmtPct(81.4, 1), '%81,4');
  assert.equal(f.fmtBytes(1536), '1,5 KB');
  FAKE_LOCALE = 'en';
  assert.equal(f.fmtBytes(gb), '42.50 GB');
  assert.equal(f.fmtFixed(1.5, 1), '1.5');
  assert.equal(f.fmtPct(81.4, 1), '81.4%');
  FAKE_LOCALE = 'tr';
});

test('No user-visible number goes through toFixed outside canvas/svg/css code (it ignores the UI language)', () => {
  const allowed = new Set(['src/components/auth/LoginShowcase.tsx', 'src/components/auth/LoginCube.tsx', 'src/components/settings/BenchmarkView.tsx', 'src/components/health/GuardiumHealthOverview.tsx', 'src/components/health/GuardiumSNMPMonitor.tsx', 'src/components/pipeline/OperationsView.tsx', 'src/components/assistant/AiChat.tsx']);
  const bad = [];
  const walk = (d) => { for (const e of fs.readdirSync(path.join(root, d), { withFileTypes: true })) { const p = `${d}/${e.name}`; if (e.isDirectory()) walk(p); else if (/\.(ts|tsx)$/.test(e.name) && p !== 'src/lib/format.ts' && /\.toFixed\(/.test(read(p)) && !allowed.has(p)) bad.push(p); } };
  walk('src');
  assert.deepEqual(bad, []);
});

// ---- Community stack: no gated endpoint is called without its capability/role ----
test('Source-health endpoints are only called when the Source health page is reachable (no 501 on Community)', () => {
  for (const f of ['src/components/pipeline/PipelineFlowView.tsx', 'src/components/streams/RemovedStreams.tsx']) {
    const src = read(f);
    assert.match(src, /navLeaf\('sources-health'\)/, f);
    assert.match(src, /leafVisible\(/, f);
  }
  assert.match(read('src/components/pipeline/PipelineFlowView.tsx'), /srcAllowed \? '\/api\/v1\/assurance\/sources\/health\?mode=auto' : null/);
  assert.match(read('src/components/streams/RemovedStreams.tsx'), /if \(!allowed\) return;/);
});

test('Licence screen never shows a raw JSON error body (message in the UI language)', () => {
  const src = read('src/components/settings/LicenseView.tsx');
  assert.doesNotMatch(src, /throw new Error\(result\.error \|\|/);
  assert.equal((src.match(/licenseErrText\(result\.error\)/g) || []).length, 4);
  assert.match(src, /apiMessageText\(parsed\)/);
});

test('Guardium page: a role-denied tab shows the role lock, not "No Guardium integration yet"', () => {
  const src = read('src/app/guardium/page.tsx');
  assert.match(src, /none && !\(hub\.blocked && hub\.reason === 'role'\)/);
});

test('Updater: a sentinel error with a detail ("payload digest does not match ...: <image> loaded as ...") is translated, not the generic fallback', () => {
  const upd = require(path.join(src, 'lib/updaterText.ts'));
  const raw = 'patch: payload digest does not match the signed manifest: qubesight/control-plane:9.9.9 loaded as 0cefaabd882e but the signed manifest says c54a696c6801';
  const tr = upd.updaterTextTR(raw);
  assert.equal(tr, 'Yük özeti imzalı bildirimle eşleşmiyor: qubesight/control-plane:9.9.9 0cefaabd882e olarak yüklendi ama imzalı bildirim c54a696c6801 diyor.');
  assert.ok(!/payload digest|signed manifest/.test(tr));
  const tr2 = upd.updaterTextTR('patch: unsupported or malformed package: entry "x" appears twice');
  assert.match(tr2, /^Desteklenmeyen ya da bozuk paket: .*iki kez geçiyor\.$/);
  assert.equal(upd.updaterTextTR('patch: payload digest does not match the signed manifest'), 'Yük özeti imzalı bildirimle eşleşmiyor.');
});

test('Cluster tab on a single node: map and egress endpoints are only called when a cluster definition exists (no 404, no red "no cluster definition")', () => {
  const nodes = read('src/components/assurance/continuity/ClusterNodesPanel.tsx');
  assert.match(nodes, /data\?\.spec \? '\/api\/v1\/assurance\/cluster\/map' : null/);
  const egress = read('src/components/assurance/continuity/ClusterEgressPanel.tsx');
  assert.match(egress, /defined \? '\/api\/v1\/assurance\/cluster\/egress' : null/);
  assert.match(egress, /if \(!defined\) return null;/);
  const cmap = read('src/components/assurance/continuity/ClusterMap.tsx');
  assert.match(cmap, /nj && !nj\.spec/);
  assert.match(read('src/components/settings/PatchManagementView.tsx'), /def\.data\?\.spec \? '\/api\/v1\/assurance\/cluster\/map' : null/);
});

test('Updater: every "not applicable to the installed release" detail the patch package can produce is translated', () => {
  const upd = require(path.join(src, 'lib/updaterText.ts'));
  const head = 'patch: not applicable to the installed release: ';
  const details = [
    'installed release "x.y" is not a semantic version',
    'installed 2.0.133 is older than the minimum 9.0.0 this patch supports',
    'installed 2.0.133 is newer than the maximum 2.0.100 this patch supports',
    'patch version 2.0.100 is not newer than installed 2.0.133 (downgrades are refused)',
    'patch version 2.0.133 is the same as the installed 2.0.133 (not newer; downgrades are refused). A rebuilt patch must carry a new version number: bump the version and build it again, or roll back first to re-apply the same version',
    'patch is built for arm64 but this host is amd64',
  ];
  for (const d of details) {
    const tr = upd.updaterTextTR(head + d);
    assert.ok(tr && tr.startsWith('Yama kurulu sürüme uygulanamıyor:'), d);
    assert.ok(!/installed|downgrades|minimum|maximum|built for/.test(tr), `${d} -> ${tr}`);
  }
});

serverTest('Sensitive findings: every server rule id has a rule text in both languages, and Turkish scanner phrases in "matched" are translated in the English UI', () => {
  const fs2 = require('fs');
  const goDir = path.join(root, '..', 'cmd', 'control-plane', 'internal', 'sensitive');
  const ids = new Set();
  for (const f of fs2.readdirSync(goDir)) {
    if (!f.endsWith('.go') || f.endsWith('_test.go')) continue;
    const src2 = fs2.readFileSync(path.join(goDir, f), 'utf8');
    for (const m of src2.matchAll(/\bID:\s*"([a-z_0-9]+)"|RuleID:\s*"([a-z_0-9]+)"|\bmk\("([a-z_0-9]+)"/g)) ids.add(m[1] || m[2] || m[3]);
  }
  for (const lang of ['en', 'tr']) {
    const dict = lang === 'en' ? EN : TR;
    const missing = [...ids].filter((id) => !['patients', 'inputevents', 'labevents', 'd_icd_diagnoses'].includes(id) && !(`assurance.sensitive.ruleText.${id}.name` in dict));
    assert.deepEqual(missing, [], `${lang}: rule ids without a rule text`);
  }
  for (const k of ['unverified', 'personCity', 'imageSignature', 'inText', 'hipaaMrn']) {
    assert.ok(EN[`assurance.sensitive.matchedText.${k}`] && TR[`assurance.sensitive.matchedText.${k}`], k);
    assert.ok(!/[çğıöşüÇĞİÖŞÜ]/.test(EN[`assurance.sensitive.matchedText.${k}`]));
  }
  // The Turkish phrase of each key is exactly what the scanner writes (Go constants).
  const sc = fs2.readFileSync(path.join(goDir, 'scan_consistency.go'), 'utf8');
  assert.ok(sc.includes(TR['assurance.sensitive.matchedText.unverified']));
});

test('Roles: Service logs tab is closed for the auditor by role (the server refuses the stream), and the GUI port panel is only drawn for editors', () => {
  const nav = require(path.join(src, 'lib/nav.ts'));
  const logs = nav.HUB_TABS.system.find((x) => x.id === 'logs');
  assert.deepEqual([...logs.roles], ['admin', 'analyst', 'dba']);
  assert.match(read('src/components/assurance/continuity/ClusterTab.tsx'), /\{canEdit && <GuiPortPanel canEdit=\{canEdit\} \/>\}/);
});


console.log(`${passed} passed`);
