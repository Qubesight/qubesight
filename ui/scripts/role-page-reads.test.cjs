// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Role-gated page reads:
 *  - analyst/DBA: Alerts > Rules must not request the notification channel list (the server answers 403).
 *  - analyst/DBA: the session card in Settings > General must not request the password policy (403).
 *  - the public /r/ ticket reply page must not ask /api/v1/auth/me (401).
 * Pure logic plus a source contract; needs no React/DOM. The .ts files load through Node's built-in type stripping; on a Node
 * without it the test is skipped, not failed.
 * Usage: node scripts/role-page-reads.test.cjs */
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
  let roleReads, publicPaths;
  try {
    roleReads = await import(pathToFileURL(path.join(src, 'lib/roleReads.ts')).href);
    publicPaths = await import(pathToFileURL(path.join(src, 'lib/publicPaths.ts')).href);
  } catch (e) {
    if (/Unknown file extension|ERR_UNKNOWN_FILE_EXTENSION|strip/i.test(String(e && (e.code || e.message)))) {
      console.log(`SKIP: bu Node sürümü .ts yükleyemiyor (${process.version})`);
      return;
    }
    throw e;
  }
  const { roleMayRead, NOTIFY_CHANNELS_READ_ROLES, PASSWORD_POLICY_READ_ROLES } = roleReads;
  const { isSessionlessPath } = publicPaths;

  await test('P1: bildirim kanalları yalnız yönetici ve denetçide okunur', () => {
    assert.equal(roleMayRead('admin', NOTIFY_CHANNELS_READ_ROLES), true);
    assert.equal(roleMayRead('auditor', NOTIFY_CHANNELS_READ_ROLES), true);
    for (const r of ['analyst', 'dba', 'access_manager', '', undefined, null]) assert.equal(roleMayRead(r, NOTIFY_CHANNELS_READ_ROLES), false, String(r));
  });
  await test('P2: parola politikası yönetici, hesap yöneticisi ve denetçide okunur', () => {
    for (const r of ['admin', 'access_manager', 'auditor']) assert.equal(roleMayRead(r, PASSWORD_POLICY_READ_ROLES), true, r);
    for (const r of ['analyst', 'dba', '', undefined]) assert.equal(roleMayRead(r, PASSWORD_POLICY_READ_ROLES), false, String(r));
  });
  await test('P1/P2: ekranlar uçları yalnız rol okuyabiliyorsa ister', () => {
    const rules = read('components/assurance/alerts/RulesTab.tsx');
    assert.ok(!/useApi<[^>]*>\('\/api\/v1\/assurance\/notifications\/channels'\)/.test(rules), 'RulesTab kanal listesini koşulsuz istememeli');
    assert.match(rules, /roleMayRead\(canonicalRole\(user\?\.role\), NOTIFY_CHANNELS_READ_ROLES\)/);
    const card = read('components/settings/SessionTimeoutCard.tsx');
    assert.ok(!/useApi<[^>]*>\('\/api\/v1\/assurance\/identity\/password-policy'\)/.test(card), 'oturum kartı politikayı koşulsuz istememeli');
    assert.match(card, /roleMayRead\(canonicalRole\(user\?\.role\), PASSWORD_POLICY_READ_ROLES\)/);
  });
  await test('P3: /r/ oturumsuz, /a/ ve diğer sayfalar oturum sorar', () => {
    assert.equal(isSessionlessPath('/r/abc'), true);
    for (const p of ['/a/abc', '/', '/login', '/reports', '/rr/x', '', null, undefined]) assert.equal(isSessionlessPath(p), false, String(p));
    const auth = read('lib/auth.tsx');
    assert.match(auth, /isSessionlessPath\(pathname\)/);
    assert.match(auth, /if \(sessionless\) \{[\s\S]{0,120}return;/);
  });

  console.log(`${passed} passed`);
})();
