// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Regression tests for Identity and Access -> Directory and SSO:
 *  1. access_manager never calls endpoints it cannot read in the shell (license, disaster-recovery status, Guardium archive environments); a 403 on
 *     archive verification does not drop the module info (it must not blank the whole page).
 *  2. In the LDAP/SSO settings dialog, the view refreshed from the server after "Test connection" does not overwrite unsaved input.
 * Pure logic + source contract; no React/DOM needed. .ts files are loaded with Node's built-in type stripping (Node 22.18+/24+);
 * on an unsupported Node the test is skipped, not failed.
 * Usage: node scripts/access-manager-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

const src = path.resolve(__dirname, '../src');
const read = (rel) => fs.readFileSync(path.join(src, rel), 'utf8');
let passed = 0;
async function test(name, fn) {
  try {
    await fn();
    passed++;
    console.log(`PASS ${name}`);
  } catch (e) {
    console.log(`FAIL ${name}\n  ${e && e.message}`);
    process.exitCode = 1;
  }
}

(async () => {
  let roleReads, draft;
  try {
    roleReads = await import(pathToFileURL(path.join(src, 'lib/roleReads.ts')).href);
    draft = await import(pathToFileURL(path.join(src, 'components/assurance/identity/draft.ts')).href);
  } catch (e) {
    if (/Unknown file extension|ERR_UNKNOWN_FILE_EXTENSION|strip/i.test(String(e && (e.code || e.message)))) {
      console.log(`SKIP: bu Node sürümü .ts yükleyemiyor (${process.version})`);
      return;
    }
    throw e;
  }
  const { shellReadAllowed, archiveVerdict, ACCESS_MANAGER_FORBIDDEN_SHELL_READS } = roleReads;
  const { reconcileDraft, draftDirty } = draft;

  // ---- 1. access_manager shell reads ----
  await test('access_manager: lisans, dönüş durumu ve arşiv ortamları okunmaz', () => {
    for (const p of ['/api/v1/license', '/api/v1/assurance/restore/status', '/api/v1/guardium/restore/envs']) {
      assert.equal(shellReadAllowed('access_manager', p), false, p);
      assert.ok(ACCESS_MANAGER_FORBIDDEN_SHELL_READS.includes(p), p);
    }
    assert.equal(shellReadAllowed('access_manager', '/api/v1/system/capabilities'), true);
    assert.equal(shellReadAllowed('access_manager', '/api/v1/assurance/identity/ldap'), true);
  });
  await test('diğer roller kabuk okumalarını yapmaya devam eder', () => {
    for (const role of ['admin', 'analyst', 'dba', 'auditor', 'operator', 'viewer', '', undefined, null]) {
      for (const p of ACCESS_MANAGER_FORBIDDEN_SHELL_READS) assert.equal(shellReadAllowed(role, p), true, `${role} ${p}`);
    }
  });
  await test('arşiv doğrulaması: 403 modül bilgisini düşürmez, geçici hata önceki iyi yanıtı korur', () => {
    assert.equal(archiveVerdict({ ok: true, status: 200, envs: [{}] }, false), 'present');
    assert.equal(archiveVerdict({ ok: true, status: 200, envs: [] }, true), 'absent');
    assert.equal(archiveVerdict({ ok: false, status: 403 }, false), 'absent'); // absent, not a thrown error
    assert.equal(archiveVerdict({ ok: false, status: 401 }, false), 'absent');
    assert.equal(archiveVerdict({ ok: false, status: 503 }, true), 'keep');
    assert.equal(archiveVerdict({ ok: false, status: 0 }, false), 'unverified');
  });
  await test('kaynak sözleşmesi: şeritler ve modül bilgisi rol kapısından geçer', () => {
    const caps = read('lib/capabilities.ts');
    assert.match(caps, /shellReadAllowed\(roleRef\.current, GUARDIUM_RESTORE_ENVS\)/);
    assert.match(caps, /archiveVerdict\(/);
    assert.match(read('components/AppShell.tsx'), /<CapabilitiesProvider role=\{user\?\.role\}>/);
    assert.match(read('components/shell/LicenseBanner.tsx'), /shellReadAllowed\(user\?\.role, '\/api\/v1\/license'\)/);
    assert.match(read('components/shell/LicenseBanner.tsx'), /if \(!canRead\) return;/);
    assert.match(read('components/shell/RestoreBanner.tsx'), /shellReadAllowed\(access\.role, '\/api\/v1\/assurance\/restore\/status'\)/);
    assert.match(read('components/shell/RestoreBanner.tsx'), /if \(!canRead\) return;/);
  });
  await test('kaynak sözleşmesi: yönetici dışı rol deneme girişi uçlarını çağırmaz', () => {
    const dir = read('components/assurance/identity/DirectoryTab.tsx');
    assert.match(dir, /useSso\(ssoOn, canTestLogin\)/);
    assert.match(dir, /\{canTestLogin && <LdapTestLoginModal/);
    assert.match(read('components/assurance/identity/SsoTab.tsx'), /const probeId = active && canProbe \?/);
    assert.match(read('app/assurance/identity/page.tsx'), /canTestLogin=\{isAdmin\}/);
  });

  // ---- 2. Draft is kept after a test ----
  const saved = { url: '', base_dn: '', group_mappings: [] };
  const empty = { draft: null, base: '' };
  await test('ilk yükleme kayıtlı ayarı forma alır', () => {
    const s = reconcileDraft(empty, saved);
    assert.deepEqual(s.draft, saved);
    assert.equal(draftDirty(s), false);
  });
  await test('test sonrası tazeleme kaydedilmemiş girdiyi ezmez (2.0.109 hatası)', () => {
    let s = reconcileDraft(empty, saved);
    s = { ...s, draft: { ...s.draft, url: 'ldaps://dir.example:636', base_dn: 'ou=users,dc=x' } }; // user typed
    assert.equal(draftDirty(s), true);
    const after = reconcileDraft(s, { ...saved }); // POST .../test -> GET (same saved settings)
    assert.equal(after.draft.url, 'ldaps://dir.example:636');
    assert.equal(after.draft.base_dn, 'ou=users,dc=x');
    assert.equal(draftDirty(after), true, 'hâlâ kaydedilmemiş görünmeli');
  });
  await test('JSON dışı taslak bayrağı (SSO sırrı sil) da korunur', () => {
    const s = reconcileDraft(empty, saved);
    const after = reconcileDraft(s, { ...saved, url: 'other' }, { extraDirty: true });
    assert.equal(after.draft, s.draft);
  });
  await test('kayıt ve "Geri al" (force) kayıtlı ayarı forma alır', () => {
    let s = reconcileDraft(empty, saved);
    s = { ...s, draft: { ...s.draft, url: 'ldaps://dir.example:636' } };
    const savedNow = { ...saved, url: 'ldaps://dir.example:636' };
    const afterSave = reconcileDraft(s, savedNow, { force: true });
    assert.deepEqual(afterSave.draft, savedNow);
    assert.equal(draftDirty(afterSave), false);
    const reverted = reconcileDraft(s, saved, { force: true });
    assert.equal(reverted.draft.url, '');
  });
  await test('kayıtlı ayar taslağa eşit hale gelirse "kaydedilmemiş" kalkar', () => {
    let s = reconcileDraft(empty, saved);
    s = { ...s, draft: { ...s.draft, url: 'ldaps://a' } };
    const after = reconcileDraft(s, { ...saved, url: 'ldaps://a' });
    assert.equal(draftDirty(after), false);
  });
  await test('kaynak sözleşmesi: LDAP ve SSO test sonrası formu force ile almaz', () => {
    const ldap = read('components/assurance/identity/LdapTab.tsx');
    assert.match(ldap, /setForm\(\(f\) => reconcileDraft\(f, next, \{ force \}\)\)/);
    assert.match(ldap, /if \(data\) adopt\(data\);/); // refresh: no force
    assert.match(ldap, /if \(data\) adopt\(data, true\);/); // Undo
    assert.doesNotMatch(ldap, /setBase\(/);
    const sso = read('components/assurance/identity/SsoTab.tsx');
    assert.match(sso, /reconcileDraft\(formRef\.current, saved, \{ force, extraDirty: clearRef\.current \}\)/);
    assert.match(sso, /if \(view\) adopt\(view, true\);/);
    assert.doesNotMatch(sso, /setBase\(/);
  });

  console.log(`${passed} passed${process.exitCode ? ', FAILURES' : ''}`);
})();
