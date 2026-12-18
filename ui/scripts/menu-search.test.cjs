#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test of lib/menuSearch.ts: the sidebar menu search finds group/page/tab names (TR and EN) and synonyms; results obey the same
// role/capability gates as the menu. The real code (lib/nav.ts, lib/capabilities.ts, real dictionaries) runs; only the icon package is faked.
// Usage: node scripts/menu-search.test.cjs
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const cache = new Map();
const stubs = { 'lucide-react': new Proxy({}, { get: () => () => null }) };

function resolve(id, from) {
  const base = id.startsWith('@/') ? path.join(src, id.slice(2)) : path.resolve(path.dirname(from), id);
  for (const cand of [base, `${base}.ts`, `${base}.tsx`, path.join(base, 'index.ts'), path.join(base, 'index.tsx')]) {
    if (fs.existsSync(cand) && fs.statSync(cand).isFile()) return cand;
  }
  throw new Error(`çözülemedi: ${id} (${from})`);
}

function load(file) {
  if (cache.has(file)) return cache.get(file).exports;
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, esModuleInterop: true, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.join(__dirname, '..'));
  cache.set(file, m);
  const origRequire = m.require.bind(m);
  m.require = (id) => {
    if (id in stubs) return stubs[id];
    if (id.startsWith('@/') || id.startsWith('.')) return load(resolve(id, file));
    return origRequire(id);
  };
  m._compile(out, file);
  return m.exports;
}

const { buildMenuIndex, searchMenu, normalize } = load(path.join(src, 'lib/menuSearch.ts'));
const nav = load(path.join(src, 'lib/nav.ts'));
const { CAPABILITY_IDS } = load(path.join(src, 'lib/capabilities.ts'));

function ctx(role = 'admin', off = []) {
  return {
    hasCapability: (id) => CAPABILITY_IDS.includes(id) && !off.includes(id),
    hasGuardiumLive: true,
    hasGuardiumArchive: true,
    role,
  };
}
const hrefs = (role, q, off) => searchMenu(buildMenuIndex(ctx(role, off)), q).map((e) => e.href);
const first = (role, q, off) => hrefs(role, q, off)[0];

let pass = 0;
let fail = 0;
function test(name, fn) {
  try {
    fn();
    pass += 1;
    console.log(`PASS ${name}`);
  } catch (err) {
    fail += 1;
    console.log(`FAIL ${name}\n  ${err.message}`);
  }
}

test('Turkish letters and case are ignored', () => {
  assert.equal(normalize('KÜME'), 'kume');
  assert.equal(normalize('İzin'), 'izin');
  assert.equal(normalize('Güncelleme'), 'guncelleme');
});

test('"cluster" and "küme" find System and Cluster › Cluster first', () => {
  for (const q of ['cluster', 'küme', 'kume', 'Küme', 'node', 'düğüm', 'keeper', 'patroni', 'vip']) {
    assert.equal(first('admin', q), '/system?tab=cluster', `${q}`);
  }
});

test('"smtp", "mail", "e-posta", "syslog" and "slack" find Settings › Notifications', () => {
  for (const q of ['smtp', 'mail', 'e-posta', 'slack', 'webhook']) assert.equal(first('admin', q), '/settings?tab=notify', q);
  assert.ok(hrefs('admin', 'syslog').includes('/settings?tab=notify'), 'syslog → Ayarlar › Bildirimler');
  assert.equal(first('admin', 'kuyruk'), '/assurance/alerts?tab=notify');
});

test('threat analysis moved: signals on the security dashboard, rules in the pipeline; assistant in settings', () => {
  const found = hrefs('admin', 'tehdit');
  assert.ok(hrefs('admin', 'asistan').includes('/settings?tab=assistant'), 'asistan → Ayarlar › Asistan');
  for (const h of ['/dashboards?tab=security', '/pipeline?tab=threat-rules']) assert.ok(found.includes(h), `"tehdit" ${h} bulmalı: ${found}`);
  assert.ok(!found.some((h) => h.startsWith('/threats')), 'eski /threats menüde yok');
});

test('model loading synonyms (2.0.141: the user supplies the model) find Settings > Assistant in TR and EN; Gemma no longer does', () => {
  for (const q of ['gguf', 'model yükle', 'upload model', 'load model', 'yerel model', 'local model']) assert.ok(hrefs('admin', q).includes('/settings?tab=assistant'), `"${q}" → Ayarlar › Asistan: ${hrefs('admin', q)}`);
  assert.ok(!hrefs('admin', 'gemma').includes('/settings?tab=assistant'), 'gemma artık anahtar kelime değil');
});

test('directory, certificate, update, retention, allowlist and map synonyms land on their tabs', () => {
  for (const q of ['ldap', 'sso', 'oidc']) assert.equal(first('admin', q), '/assurance/identity?tab=directory', q);
  for (const q of ['sertifika', 'certificate', 'https', 'tls']) assert.equal(first('admin', q), '/settings?tab=tls', q);
  for (const q of ['patch', 'yama', 'güncelleme', 'update']) assert.equal(first('admin', q), '/system?tab=patch', q);
  for (const q of ['retention', 'saklama']) assert.equal(first('admin', q), '/data?tab=retention', q);
  for (const q of ['allowlist', 'izin']) assert.equal(first('admin', q), '/stream-sources?tab=access', q);
  for (const q of ['topoloji', 'harita']) assert.equal(first('admin', q), '/system?tab=map', q);
  assert.equal(first('admin', 'lisans'), '/settings?tab=license');
  assert.equal(first('admin', 'filebeat'), '/stream-sources?tab=filebeat');
  assert.equal(first('admin', 'kinesis'), '/stream-sources?tab=kinesis');
  assert.equal(first('admin', 'event hub'), '/stream-sources?tab=eventhub');
  assert.ok(hrefs('admin', 'snmp').includes('/guardium?tab=live'));
  assert.ok(hrefs('admin', 'snmp').includes('/stream-sources?tab=guardium'));
  assert.ok(hrefs('admin', 'kafka').includes('/stream-sources?tab=eventhub'));
  assert.equal(first('admin', 'log'), '/system?tab=logs');
});

test('backup / yedek / restore / dr lead to Data and Backup', () => {
  for (const q of ['backup', 'yedek', 'restore']) assert.ok(first('admin', q).startsWith('/data'), `${q}: ${first('admin', q)}`);
  assert.equal(first('admin', 'dr'), '/data?tab=dr');
});

test('page and tab labels match in both languages', () => {
  assert.equal(first('admin', 'Veri ve Yedekleme'), '/data');
  assert.equal(first('admin', 'Data and Backup'), '/data');
  assert.equal(first('admin', 'servis günlükleri'), '/system?tab=logs');
  assert.equal(first('admin', 'service logs'), '/system?tab=logs');
  assert.equal(first('admin', 'Kaynak Sağlığı'), '/sources/health');
  // A group name brings the pages in that group.
  assert.ok(hrefs('admin', 'platform').includes('/settings'));
  assert.deepEqual(hrefs('admin', 'zzzz-yok'), []);
  assert.deepEqual(hrefs('admin', '   '), []);
});

test('results follow the sidebar gates: admin-only pages and tabs are hidden for an analyst', () => {
  const index = buildMenuIndex(ctx('analyst'));
  for (const e of index) {
    const leaf = nav.NAV.flatMap((g) => g.items).find((l) => l.id === e.leafId);
    assert.ok(leaf && nav.leafVisible(leaf, ctx('analyst')), `${e.href}: analist bu sayfayı göremez`);
    if (e.tabId) assert.ok(nav.hubTabVisible(leaf.hub, e.tabId, ctx('analyst')), `${e.href}: analist bu sekmeyi göremez`);
  }
  for (const q of ['patch', 'güncelleme', 'benchmark', 'kapasite', 'retention', 'saklama', 'sertifika', 'allowlist', 'izin', 'cluster', 'küme', 'backup']) {
    const found = hrefs('analyst', q);
    for (const h of ['/system?tab=patch', '/system?tab=capacity', '/data?tab=retention', '/settings?tab=tls', '/stream-sources?tab=access', '/system?tab=cluster', '/data?tab=backup', '/data']) {
      assert.ok(!found.includes(h), `analist "${q}" ile ${h} bulmamalı`);
    }
  }
  // Places an analyst can open are found.
  assert.equal(first('analyst', 'harita'), '/system?tab=map');
  assert.equal(first('analyst', 'smtp'), '/settings?tab=notify');
});

test('capability gates apply too: no HA cluster licence, no Cluster result', () => {
  assert.ok(!hrefs('admin', 'cluster', ['ha_cluster']).includes('/system?tab=cluster'));
  // LDAP is in Community (identity); no result if the identity capability is off.
  assert.ok(!hrefs('auditor', 'ldap', ['identity']).length);
  // The auditor sees the cluster (read-only), does not see the update.
  assert.equal(first('auditor', 'küme'), '/system?tab=cluster');
  assert.ok(!hrefs('auditor', 'yama').includes('/system?tab=patch'));
  // The account manager finds only identity, audit and Guardium accounts.
  for (const e of buildMenuIndex(ctx('access_manager'))) {
    assert.ok(/^\/(assurance\/(identity|audit)|guardium)/.test(e.href), `${e.href}: hesap yöneticisi görmemeli`);
  }
});

console.log(`SUMMARY PASS=${pass} FAIL=${fail}`);
if (fail) process.exit(1);
