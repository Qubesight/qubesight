// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Pipeline -> system rules: every policy type must be listed in exactly one place (parsing / raw text / critical marking); inert legacy types
 * (SYSTEM_ALERT/INFO/EVENT, DB_RULE) are shown so they can be deleted but cannot be selected for new records. The types Go knows are extracted from the source; a
 * new type that is not added to the list fails the test.
 * The .ts file is loaded with Node's built-in type stripping (Node 22.18+/24+); on an unsupported Node the test is skipped.
 * Usage: node scripts/system-policy-types.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const monorepo = require('./lib/monorepo.cjs');
const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

const root = path.resolve(__dirname, '../..');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

// Constants that appear as policy types in Go and the UI.
function typesFromSource() {
  const read = (rel) => fs.readFileSync(path.join(root, rel), 'utf8');
  const found = new Set();
  const add = (re, text) => { for (const m of text.matchAll(re)) found.add(m[1]); };
  const policies = read('cmd/control-plane/internal/api/policies.go');
  add(/PolicyType\s*[!=]=\s*"([A-Z_]+)"/g, policies);
  add(/policyType\s*[!=]=\s*"([A-Z_]+)"/g, policies);
  const esc = read('cmd/control-plane/internal/api/vector_escape.go');
  const m = esc.match(/regexPolicyTypes\s*=\s*map\[string\]bool\{([^}]*)\}/);
  if (m) add(/"([A-Z_]+)"\s*:/g, m[1]);
  add(/policy_type\s*=\s*'([A-Z_]+)'/g, read('cmd/control-plane/internal/worker/ingestion.go'));
  return [...found];
}

(async () => {
  let mod;
  try {
    mod = await import(pathToFileURL(path.resolve(__dirname, '../src/components/pipeline/systemPolicyTypes.ts')).href);
  } catch (e) {
    console.log(`SKIP .ts yüklenemedi (Node ${process.version}): ${e.message}`);
    return;
  }
  const { policyScope, isKnownPolicyType, isInertPolicyType, SCOPE_TYPES } = mod;

  test('her tür doğru yerde', () => {
    assert.equal(policyScope('PARSER_RULE'), 'parse');
    assert.equal(policyScope('IGNORE'), 'raw');
    assert.equal(policyScope('SYSTEM_EVENT'), 'raw');
    assert.equal(policyScope('SYSTEM_ALERT'), 'raw');
    assert.equal(policyScope('DB_ALERT'), 'alert');
    assert.equal(policyScope('DB_RULE'), 'alert');
  });
  test('etkisiz türler işaretli, etkin türler değil', () => {
    for (const t of ['SYSTEM_ALERT', 'SYSTEM_INFO', 'SYSTEM_EVENT', 'DB_RULE', 'SOMETHING_NEW']) assert.ok(isInertPolicyType(t), t);
    for (const t of ['PARSER_RULE', 'IGNORE', 'DB_ALERT']) assert.ok(!isInertPolicyType(t), t);
  });
  test('yeni kayıtta yalnız etkin türler seçilebilir', () => {
    for (const scope of Object.keys(SCOPE_TYPES)) {
      for (const t of SCOPE_TYPES[scope]) {
        assert.ok(isKnownPolicyType(t) && !isInertPolicyType(t), t);
        assert.equal(policyScope(t), scope, t);
      }
    }
  });
  serverTest('kaynak koddaki her tür biliniyor ve bir yere düşüyor', () => {
    const types = typesFromSource();
    assert.ok(types.includes('DB_ALERT') && types.includes('PARSER_RULE') && types.includes('IGNORE'), `çıkarılan: ${types.join(',')}`);
    for (const t of types) {
      assert.ok(isKnownPolicyType(t), `${t} systemPolicyTypes.ts listesinde yok`);
      assert.ok(['parse', 'raw', 'alert'].includes(policyScope(t)), t);
    }
  });
  test('bilinmeyen tür kaybolmaz', () => {
    assert.equal(isKnownPolicyType('SOMETHING_NEW'), false);
    assert.equal(policyScope('SOMETHING_NEW'), 'raw');
    assert.equal(policyScope('DB_SOMETHING'), 'alert');
    assert.equal(policyScope(''), 'raw');
    assert.equal(policyScope(undefined), 'raw');
    assert.equal(policyScope(' system_event '), 'raw');
  });
  test('her bilinen türün TR/EN adı var', () => {
    for (const lang of ['tr', 'en']) {
      const text = fs.readFileSync(path.resolve(__dirname, `../src/i18n/dictionaries/sysPol.${lang}.ts`), 'utf8');
      for (const t of ['PARSER_RULE', 'IGNORE', 'SYSTEM_ALERT', 'SYSTEM_INFO', 'SYSTEM_EVENT', 'DB_ALERT', 'DB_RULE']) assert.match(text, new RegExp(`\\b${t}\\s*:`), `${lang}: ${t}`);
    }
  });

  console.log(`\n${passed} test geçti${process.exitCode ? ', HATA VAR' : ''}.`);
})();
